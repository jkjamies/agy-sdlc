package flow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func TestUIUnverifiableOpensAsHeldDraftAndRefusesFailedOrNoPR(t *testing.T) {
	t.Parallel()

	webUIVerify := func(mode string) *repoconfig.UIVerifyConfig {
		return &repoconfig.UIVerifyConfig{
			Provider: uiverify.ProviderPlaywright,
			Platform: uiverify.PlatformWeb,
			URL:      "http://127.0.0.1:3000",
			Mode:     mode,
		}
	}

	t.Run("kind_new_unverifiable_in_gate_mode_opens_held_draft", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "KW-UI1", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Source: "jira", Key: "KW-UI1", Title: "Fix login layout"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
			AgentSummary: "updated layout", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{
				Status:  uiverify.StatusUnverifiable,
				Summary: "Browser received HTTP 401 from /api/session",
			},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-UI1", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish() = %v", err)
		}
		if p.PR != 7 || !p.Draft || !p.Labeled || !p.HandedOff || p.ReviewRequested || !strings.Contains(p.UIUnverified, "HTTP 401") {
			t.Fatalf("Publish() = %+v; want held draft with UIUnverified reason", p)
		}
		if held, err := dirs.heldFor("kw", 7, "", "o", "r"); err != nil || !held {
			t.Fatalf("heldFor = %v, %v; want true", held, err)
		}
		if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(strings.Join(strings.Fields(notes[0]), " "), "stays a draft until they review it and make it ready") || !strings.Contains(notes[0], "HTTP 401") {
			t.Fatalf("handoff comments = %q", notes)
		}
		if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
			t.Fatalf("re-publish = %v, want ErrAlreadyPublished", err)
		}
	})

	t.Run("kind_new_unverifiable_in_advisory_mode_not_held", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeAdvisory)
		tk := task.Task{
			ID: "KW-UI2", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Source: "jira", Key: "KW-UI2", Title: "Fix advisory"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{
				Status:  uiverify.StatusUnverifiable,
				Summary: "Dev server unreachable",
			},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-UI2", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish() = %v", err)
		}
		if p.HandedOff || p.UIUnverified != "" {
			t.Fatalf("advisory mode must not hold draft: %+v", p)
		}
	})

	t.Run("kind_new_ui_failed_in_gate_mode_refused", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "KW-UI3", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Source: "jira", Key: "KW-UI3", Title: "Failed UI"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{
				Status:  uiverify.StatusFailed,
				Summary: "Button missing",
			},
		})
		if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "failed UI verification") {
			t.Fatalf("Publish(StatusFailed in gate mode) = %v, want refusal", err)
		}
	})

	t.Run("no_pr_unverifiable_in_gate_mode_refused", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "KW-UI4", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			NoPR: true, ScheduleBranch: "agy/sched-nightly",
			Ticket: task.Ticket{Source: "schedule", Key: "SCHED-1", Title: "Nightly"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{
				Status:  uiverify.StatusUnverifiable,
				Summary: "Target unreachable",
			},
		})
		if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), "cannot push without a pull request") {
			t.Fatalf("Publish(NoPR + unverifiable) = %v, want branch-only refusal", err)
		}
	})

	t.Run("kind_resolve_unverifiable_in_gate_mode_holds_and_escalates", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "kw-pr7-r1-ui", Kind: task.KindResolve, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Key: "7", Title: "PR #7"},
			PR:     &task.PullRequest{Number: 7, HeadRef: "agy/KW-7", HeadSHA: sha, Round: 1},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "fixed thread",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{
				Status:  uiverify.StatusUnverifiable,
				Summary: "Server crashed with EADDRINUSE",
			},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-7", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish(KindResolve unverifiable) = %v", err)
		}
		if !p.HandedOff || !strings.Contains(p.UIUnverified, "EADDRINUSE") {
			t.Fatalf("Publish(KindResolve unverifiable) = %+v; want HandedOff + UIUnverified", p)
		}
		if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "EADDRINUSE") {
			t.Fatalf("KindResolve handoff comments = %q", notes)
		}
		if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
			t.Fatalf("re-publish KindResolve = %v, want ErrAlreadyPublished", err)
		}
	})

	t.Run("kind_new_combined_unreviewed_and_ui_unverifiable_no_drafts", func(t *testing.T) {
		f := &fakeGitHub{t: t, noDrafts: true}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "KW-UI5", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Source: "jira", Key: "KW-UI5", Title: "Combined hold"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.Unreviewed, Reason: "review skipped",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{Status: uiverify.StatusUnverifiable},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-UI5", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish() = %v", err)
		}
		if !p.HandedOff || p.Unreviewed == "" || p.UIUnverified == "" {
			t.Fatalf("expected combined hold on noDrafts repo: %+v", p)
		}
		if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "Local UI verification was unverifiable") {
			t.Fatalf("combined hold comment = %q", notes)
		}
	})

	t.Run("gate_mode_refuses_unknown_status_and_strict_deviation", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status string
			strict bool
			want   string
		}{
			{"empty_status", "", false, "unknown UI verification status"},
			{"bogus_status", "FAILED", false, "unknown UI verification status"},
			{"strict_deviation", uiverify.StatusPassedWithDeviation, true, "strict_deviations"},
		} {
			f := &fakeGitHub{t: t}
			ac, cfg, dirs := appOn(t, f)
			cfg.UIVerify = webUIVerify(uiverify.ModeGate)
			cfg.UIVerify.StrictDeviations = tc.strict
			tk := task.Task{
				ID: "KW-" + tc.name, Kind: task.KindNew, Repo: "kw", BaseRef: "main",
				Ticket: task.Ticket{Source: "jira", Key: "KW-9", Title: "Gate check"},
				Issued: issued,
			}
			writeResult(t, dirs.out(tk.ID), task.Result{
				TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
				AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
				UIVerification: &uiverify.Result{Status: tc.status, Summary: "details"},
			})
			if _, err := Publish(context.Background(), ac, tk, cfg, dirs); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: Publish() = %v, want error containing %q", tc.name, err, tc.want)
			}
		}
	})

	t.Run("crash_resume_preserves_recorded_ui_unverified_hold_after_mode_switch", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeAdvisory)
		tk := task.Task{
			ID: "KW-UI6", Kind: task.KindNew, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Source: "jira", Key: "KW-UI6", Title: "Resume hold"},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.ReadyForPR, Reason: "every check passed",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{Status: uiverify.StatusUnverifiable, Summary: "HTTP 401"},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		// Simulate crash after PR opened with persisted UIUnverified hold before escalateNewPRHold ran.
		resumed := Published{
			Commit: sha, Branch: "agy/KW-UI6", Issued: issued, PR: 7, Draft: true, Labeled: true,
			UIUnverified: "HTTP 401",
		}
		if err := writeJSON(dirs.record(tk.ID), resumed); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish(resume) = %v", err)
		}
		if !p.HandedOff || p.UIUnverified != "HTTP 401" {
			t.Fatalf("resumed publish must complete UIUnverified hold: %+v", p)
		}
		if _, err := Publish(context.Background(), ac, tk, cfg, dirs); !errors.Is(err, ErrAlreadyPublished) {
			t.Fatalf("second resume = %v, want ErrAlreadyPublished", err)
		}
	})

	t.Run("kind_resolve_combined_unreviewed_and_ui_unverifiable_includes_ui_reason", func(t *testing.T) {
		f := &fakeGitHub{t: t}
		ac, cfg, dirs := appOn(t, f)
		cfg.UIVerify = webUIVerify(uiverify.ModeGate)
		tk := task.Task{
			ID: "kw-pr7-r2-combo", Kind: task.KindResolve, Repo: "kw", BaseRef: "main",
			Ticket: task.Ticket{Key: "7", Title: "PR #7"},
			PR:     &task.PullRequest{Number: 7, HeadRef: "agy/KW-7", HeadSHA: sha, Round: 2},
			Issued: issued,
		}
		writeResult(t, dirs.out(tk.ID), task.Result{
			TaskID: tk.ID, Outcome: task.Unreviewed, Reason: "review off",
			AgentSummary: "updated", BaseSHA: sha, Patch: "change.patch",
			UIVerification: &uiverify.Result{Status: uiverify.StatusUnverifiable, Summary: "HTTP 403 auth wall"},
		})
		if err := os.MkdirAll(filepath.Dir(dirs.record(tk.ID)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(dirs.record(tk.ID), Published{Commit: sha, Branch: "agy/KW-7", Issued: issued}); err != nil {
			t.Fatal(err)
		}
		p, err := Publish(context.Background(), ac, tk, cfg, dirs)
		if err != nil {
			t.Fatalf("Publish(KindResolve combo) = %v", err)
		}
		if !p.HandedOff || p.Unreviewed == "" || !strings.Contains(p.UIUnverified, "HTTP 403") {
			t.Fatalf("Publish(KindResolve combo) = %+v", p)
		}
		if notes := f.commentBodies(); len(notes) != 1 || !strings.Contains(notes[0], "Local UI verification was unverifiable:") || !strings.Contains(notes[0], "HTTP 403 auth wall") {
			t.Fatalf("KindResolve combo handoff comments = %q", notes)
		}
	})
}
