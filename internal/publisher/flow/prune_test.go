package flow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestPruneClearsAFinishedRecordsFilesAndNothingElse(t *testing.T) {
	t.Parallel()
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "keep")
	write(outside)
	// KW-12's first task, and fix rounds 1 and 12 of its pull request, #7.
	for _, id := range []string{"kw-12", "kodalitywasm-pr7-r1", "kodalitywasm-pr7-r12"} {
		write(filepath.Join(d.Outputs.State, id, "out", "result.json"))
		write(filepath.Join(d.Outputs.State, id, "git", "HEAD"))
		write(filepath.Join(d.Own, "published", id+".json"))
	}
	write(filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.json"))
	write(filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.attempts.json"))
	write(filepath.Join(d.Own, "prs", "kodalitywasm-7.json"))
	write(filepath.Join(d.Outputs.State, "plans", "kw-12-hydrate.steps.log"))
	write(filepath.Join(d.Outputs.State, "plans", "kw-12-triage.steps.log"))
	write(filepath.Join(d.Outputs.State, "plans", "kw-12.progress.json"))
	// Another pull request's round, another ticket's plan log, a name no round has, and a link out.
	keep := []string{filepath.Join(d.Outputs.State, "kodalitywasm-pr8-r1", "out", "result.json"),
		filepath.Join(d.Outputs.State, "kodalitywasm-pr7-rx", "out", "result.json"), filepath.Join(d.Own, "prs", "kodalitywasm-8.json"),
		filepath.Join(d.Outputs.State, "plans", "kw-13-triage.steps.log")}
	for _, p := range keep {
		write(p)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(d.Outputs.State, "kodalitywasm-pr7-r3")); err != nil {
		t.Fatal(err)
	}
	// Its kept runs name round 12 alone: the rest are found by name.
	rec := PruneTarget{RecordID: "KW-12", PR: 7, TaskID: "kodalitywasm-pr7-r12", Repo: "kodalitywasm",
		RunIDs: []string{"kodalitywasm-pr7-r12"}}
	cleared, err := d.Prune(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"kw-12", "kodalitywasm-pr7-r1", "kodalitywasm-pr7-r12"} {
		for _, p := range []string{filepath.Join(d.Outputs.State, id), filepath.Join(d.Own, "published", id+".json")} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s is still there", p)
			}
		}
	}
	for _, p := range []string{filepath.Join(d.Own, "tasks", "kodalitywasm-pr7-r12.attempts.json"), filepath.Join(d.Own, "prs", "kodalitywasm-7.json"),
		filepath.Join(d.Outputs.State, "plans", "kw-12-hydrate.steps.log"),
		filepath.Join(d.Outputs.State, "plans", "kw-12-triage.steps.log"), filepath.Join(d.Outputs.State, "plans", "kw-12.progress.json")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range append(keep, outside) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was cleared: %v", p, err)
		}
	}
	// The link went, as a link, and what it pointed at stays.
	if _, err := os.Lstat(filepath.Join(d.Outputs.State, "kodalitywasm-pr7-r3")); !os.IsNotExist(err) {
		t.Error("the link is still there")
	}
	// What it says it cleared is under the two roots alone.
	if len(cleared) == 0 {
		t.Error("cleared nothing")
	}
	for _, p := range cleared {
		if !strings.HasPrefix(p, d.Own+string(filepath.Separator)) && !strings.HasPrefix(p, d.Outputs.State+string(filepath.Separator)) {
			t.Errorf("cleared %s, outside the roots", p)
		}
	}
	// Again, there is nothing left to clear.
	if again, err := d.Prune(rec); err != nil || len(again) != 0 {
		t.Errorf("Prune() again = %v, %v", again, err)
	}
}

func TestPruneScopedPRCheckpointsByOrigin(t *testing.T) {
	t.Parallel()
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	ghePath := d.prScoped("demo", "https://ghe.example.com", "acme", "svc", 7)
	ghPath := d.prScoped("demo", "https://github.com", "acme", "svc", 7)
	legacyPath := d.pr("demo", 7)
	for _, p := range []string{ghePath, ghPath, legacyPath} {
		if err := writePRRecord(p, prRecord{HeadSHA: "abc"}); err != nil {
			t.Fatal(err)
		}
	}
	writeArtifact := func(id string) []string {
		t.Helper()
		paths := []string{
			filepath.Join(d.Outputs.State, id, "out", "result.json"),
			filepath.Join(d.Own, "tasks", id+".json"),
			filepath.Join(d.Own, "tasks", id+".attempts.json"),
			filepath.Join(d.Own, "published", id+".json"),
		}
		for _, p := range paths {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return paths
	}
	gheRoundID := task.RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 7, 1)
	ghRoundID := task.RoundTaskID("demo", "https://github.com", "acme", "svc", 7, 1)
	legacyRoundID := "demo-pr7-r1"
	gheArtifacts := writeArtifact(gheRoundID)
	ghArtifacts := writeArtifact(ghRoundID)
	legacyArtifacts := writeArtifact(legacyRoundID)

	// Pruning the enterprise PR removes only the enterprise scoped checkpoint and round artifacts,
	// leaving github.com scoped and legacy artifacts intact.
	cleared, err := d.Prune(PruneTarget{
		RecordID: "ent-demo-7",
		Repo:     "demo",
		PR:       7,
		PRURL:    "https://ghe.example.com/acme/svc/pull/7",
	})
	if err != nil {
		t.Fatalf("Prune(ghe) = %v", err)
	}
	for _, gone := range append([]string{ghePath}, gheArtifacts...) {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("enterprise artifact %s still exists after Prune (cleared=%v)", gone, cleared)
		}
	}
	for _, keep := range append(append([]string{ghPath, legacyPath}, ghArtifacts...), legacyArtifacts...) {
		if _, err := os.Lstat(keep); err != nil {
			t.Fatalf("unrelated artifact %s removed by enterprise Prune: %v", keep, err)
		}
	}
	// Pruning the github.com PR removes both the github.com scoped checkpoint/rounds and matching legacy ones.
	ghTarget := PruneTarget{
		RecordID: "gh-demo-7",
		Repo:     "demo",
		PR:       7,
		PRURL:    "https://github.com/acme/svc/pull/7",
	}
	if _, err := d.Prune(ghTarget); err != nil {
		t.Fatalf("Prune(github.com) = %v", err)
	}
	for _, gone := range append(append([]string{ghPath, legacyPath}, ghArtifacts...), legacyArtifacts...) {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("artifact %s still exists after github.com Prune", gone)
		}
	}
}

func TestPruneLongAliasesPreserveDistinctLegacyAndScopedRounds(t *testing.T) {
	t.Parallel()
	writeArtifact := func(t *testing.T, d Dirs, id string) []string {
		t.Helper()
		paths := []string{
			filepath.Join(d.Outputs.State, id, "out", "result.json"),
			filepath.Join(d.Own, "tasks", id+".json"),
			filepath.Join(d.Own, "tasks", id+".attempts.json"),
			filepath.Join(d.Own, "published", id+".json"),
		}
		for _, p := range paths {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return paths
	}

	alias53 := strings.Repeat("a", 53)
	alias52 := strings.Repeat("a", 52)
	for _, tc := range []struct {
		name  string
		prURL string
	}{
		{name: "github PRURL", prURL: "https://github.com/acme/svc/pull/7"},
		{name: "empty PRURL fallback", prURL: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
			ownLegacy := writeArtifact(t, d, alias53+"-pr7-r1")
			ownBounded := writeArtifact(t, d, task.RoundTaskID(alias53, "", "", "", 7, 2))
			otherLegacy := writeArtifact(t, d, alias52+"-pr7-r1")
			var ownScoped []string
			if tc.prURL != "" {
				ownScoped = writeArtifact(t, d, task.RoundTaskID(alias53, "https://github.com", "acme", "svc", 7, 3))
			}

			target := PruneTarget{
				RecordID: "LONG-7",
				Repo:     alias53,
				PR:       7,
				PRURL:    tc.prURL,
			}
			if _, err := d.Prune(target); err != nil {
				t.Fatalf("Prune() = %v", err)
			}
			for _, gone := range append(append(ownLegacy, ownBounded...), ownScoped...) {
				if _, err := os.Lstat(gone); !os.IsNotExist(err) {
					t.Errorf("target artifact %s still exists after Prune", gone)
				}
			}
			for _, keep := range otherLegacy {
				if _, err := os.Lstat(keep); err != nil {
					t.Errorf("distinct 52-char alias artifact %s was removed by Prune: %v", keep, err)
				}
			}
		})
	}

	t.Run("distinct 40-char aliases sharing 39-char prefix", func(t *testing.T) {
		t.Parallel()
		d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
		aliasX := strings.Repeat("a", 39) + "x"
		aliasY := strings.Repeat("a", 39) + "y"
		prURL := "https://ghe.example.com/acme/svc/pull/7"
		xArtifacts := writeArtifact(t, d, task.RoundTaskID(aliasX, "https://ghe.example.com", "acme", "svc", 7, 1))
		yArtifacts := writeArtifact(t, d, task.RoundTaskID(aliasY, "https://ghe.example.com", "acme", "svc", 7, 1))

		target := PruneTarget{
			RecordID: "LONG-X-7",
			Repo:     aliasX,
			PR:       7,
			PRURL:    prURL,
		}
		if _, err := d.Prune(target); err != nil {
			t.Fatalf("Prune(aliasX) = %v", err)
		}
		for _, gone := range xArtifacts {
			if _, err := os.Lstat(gone); !os.IsNotExist(err) {
				t.Errorf("aliasX artifact %s still exists after Prune", gone)
			}
		}
		for _, keep := range yArtifacts {
			if _, err := os.Lstat(keep); err != nil {
				t.Errorf("aliasY artifact %s was removed by Prune(aliasX): %v", keep, err)
			}
		}
	})
}

func TestPruneIgnoresSymlinkedPlansDir(t *testing.T) {
	t.Parallel()
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	outsidePlans := t.TempDir()
	keepFiles := []string{
		filepath.Join(outsidePlans, "kw-12.progress.json"),
		filepath.Join(outsidePlans, "kw-12-triage.steps.log"),
	}
	for _, p := range keepFiles {
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outsidePlans, filepath.Join(d.Outputs.State, "plans")); err != nil {
		t.Fatal(err)
	}
	rec := PruneTarget{RecordID: "KW-12"}
	if cleared, err := d.Prune(rec); err != nil || len(cleared) != 0 {
		t.Fatalf("Prune(symlinked plans) = (%v, %v), want empty nil", cleared, err)
	}
	for _, p := range keepFiles {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s outside symlinked plans dir was removed: %v", p, err)
		}
	}
}

func TestPruneTouchesOnlyNamesATaskCanHave(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	d := Dirs{Outputs: layout.Layout{State: filepath.Join(parent, "outputs")}, Own: filepath.Join(parent, "own")}
	// Beside the outputs root, which a run's ID of "../outside" would reach.
	beside := filepath.Join(parent, "outside")
	if err := os.MkdirAll(beside, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := PruneTarget{RecordID: "KW-12", TaskID: "../outside", RunIDs: []string{"../outside", "/etc"}}
	if _, err := d.Prune(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(beside); err != nil {
		t.Fatalf("a folder beside the outputs root went: %v", err)
	}
}

func TestPruneTakesOnlyAbsoluteRoots(t *testing.T) {
	t.Parallel()
	for _, d := range []Dirs{{Own: t.TempDir()}, {Outputs: layout.Layout{State: t.TempDir()}}, {Own: "own", Outputs: layout.Layout{State: "out"}}} {
		if _, err := d.Prune(PruneTarget{RecordID: "KW-12"}); err == nil {
			t.Errorf("Prune() with roots %q and %q = nil", d.Own, d.Outputs.State)
		}
	}
}

func TestPruneReturnsUnexpectedPlansDirErrors(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses chmod 0000")
	}
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	plansDir := filepath.Join(d.Outputs.State, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plansDir, "kw-12.progress.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(plansDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(plansDir, 0o700) })

	if _, err := d.Prune(PruneTarget{RecordID: "KW-12"}); err == nil {
		t.Fatal("Prune(unreadable plans) = nil, want error")
	}
}

func TestPruneDeletesPRStateRecord(t *testing.T) {
	t.Parallel()
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	prPath := d.pr("kw", 7)
	err := writePRRecord(prPath, prRecord{
		HeadSHA:      "abc",
		CountedHeads: []string{"abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	target := PruneTarget{
		RecordID: "KW-12",
		TaskID:   "kw-12",
		Repo:     "kw",
		PR:       7,
	}
	if _, err := d.Prune(target); err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if _, err := os.Stat(prPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted by Prune", prPath)
	}
}

func TestClearResetRemovesOutputsAttemptsAndPlansSafely(t *testing.T) {
	t.Parallel()
	if err := (Dirs{Outputs: layout.Layout{State: "relative"}, Own: t.TempDir()}).ClearReset(PruneTarget{RecordID: "KW-12"}); err == nil {
		t.Fatal("ClearReset accepted relative outputs root")
	}
	d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	write := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(d.Outputs.State, "kw-12", "out", "change.patch"))
	write(filepath.Join(d.Outputs.State, "kw-12", "attempts", "0001", "result.json"))
	write(filepath.Join(d.Outputs.State, "kw-12-old", "out", "result.json"))
	write(filepath.Join(d.Outputs.State, "plans", "kw-12-plan.steps.log"))
	keep := filepath.Join(d.Outputs.State, "kw-99", "attempts", "0001", "result.json")
	write(keep)

	rec := PruneTarget{
		RecordID: "KW-12",
		TaskID:   "KW-12",
		RunIDs:   []string{"KW-12", "KW-12-old", "KW-12-missing"},
	}
	if err := d.ClearReset(rec); err != nil {
		t.Fatalf("ClearReset() = %v", err)
	}
	for _, gone := range []string{
		filepath.Join(d.Outputs.State, "kw-12"),
		filepath.Join(d.Outputs.State, "kw-12-old"),
		filepath.Join(d.Outputs.State, "plans", "kw-12-plan.steps.log"),
	} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still exists after ClearReset", gone)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("other record's archive removed: %v", err)
	}

	// Non-existent Outputs.State and already-removed active directories succeed cleanly.
	dMissing := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: filepath.Join(t.TempDir(), "absent")}, Own: t.TempDir()}
	if err := dMissing.ClearReset(rec); err != nil {
		t.Fatalf("ClearReset(absent state root) = %v", err)
	}
	if err := d.ClearReset(rec); err != nil {
		t.Fatalf("ClearReset(already absent active dir) = %v", err)
	}

	// Non-directory Outputs.State returns an error from os.OpenRoot.
	stateFile := filepath.Join(t.TempDir(), "not-a-dir")
	write(stateFile)
	dFile := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: stateFile}, Own: t.TempDir()}
	if err := dFile.ClearReset(PruneTarget{TaskID: "KW-12"}); err == nil {
		t.Fatal("ClearReset(non-dir state root) = nil, want error")
	}

	// If plan-log cleanup fails, ClearReset returns the error without removing the active checkpoint or archives.
	dFail := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	checkpoint := filepath.Join(dFail.Outputs.State, "kw-13", "out", "change.patch")
	archive := filepath.Join(dFail.Outputs.State, "kw-13", "attempts", "0001", "result.json")
	write(checkpoint)
	write(archive)
	plansDir := filepath.Join(dFail.Outputs.State, "plans")
	write(filepath.Join(plansDir, "kw-13.progress.json"))
	if err := os.Chmod(plansDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(plansDir, 0o700) })
	recFail := PruneTarget{
		RecordID: "KW-13",
		TaskID:   "KW-13",
		RunIDs:   []string{"KW-13"},
	}
	if err := dFail.ClearReset(recFail); err == nil {
		t.Fatal("ClearReset(unreadable plans) = nil, want error")
	}
	if _, err := os.Stat(checkpoint); err != nil {
		t.Errorf("active checkpoint removed despite plan-log cleanup failure: %v", err)
	}
	if _, err := os.Stat(archive); err != nil {
		t.Errorf("archived pass removed despite plan-log cleanup failure: %v", err)
	}

	// If removing a non-active task directory fails, ClearReset returns the error before deleting the active task's checkpoint.
	dOtherFail := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
	activeCP := filepath.Join(dOtherFail.Outputs.State, "kw-14", "out", "change.patch")
	otherLocked := filepath.Join(dOtherFail.Outputs.State, "kw-14-old")
	write(activeCP)
	write(filepath.Join(otherLocked, "out", "result.json"))
	if err := os.Chmod(otherLocked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(otherLocked, 0o700) })
	recOtherFail := PruneTarget{
		RecordID: "KW-14",
		TaskID:   "KW-14",
		RunIDs:   []string{"KW-14-old", "KW-14"},
	}
	if err := dOtherFail.ClearReset(recOtherFail); err == nil {
		t.Fatal("ClearReset(locked non-active dir) = nil, want error")
	}
	if _, err := os.Stat(activeCP); err != nil {
		t.Errorf("active checkpoint removed despite non-active task cleanup failure: %v", err)
	}
}

func TestPruneAndClearResetPreserveSiblingPrefixPlanLogs(t *testing.T) {
	t.Parallel()
	ownFiles := []string{
		"kw-12-app.progress.json",
		"kw-12-app-hydrate.steps.log",
		"kw-12-app-route.steps.log",
		"kw-12-app-triage.steps.log",
		"kw-12-app-plan.steps.log",
	}
	siblingFiles := []string{
		"kw-12-app-ui.progress.json",
		"kw-12-app-ui-hydrate.steps.log",
		"kw-12-app-ui-route.steps.log",
		"kw-12-app-ui-triage.steps.log",
		"kw-12-app-ui-plan.steps.log",
		"kw-12-app-other.steps.log",
	}
	rec := PruneTarget{
		RecordID: "KW-12-app",
		TaskID:   "KW-12-app",
	}
	setup := func(t *testing.T) (Dirs, string) {
		t.Helper()
		d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
		plansDir := filepath.Join(d.Outputs.State, "plans")
		if err := os.MkdirAll(plansDir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range append(append([]string(nil), ownFiles...), siblingFiles...) {
			if err := os.WriteFile(filepath.Join(plansDir, name), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return d, plansDir
	}

	t.Run("ClearReset", func(t *testing.T) {
		d, plansDir := setup(t)
		if err := d.ClearReset(rec); err != nil {
			t.Fatalf("ClearReset() = %v", err)
		}
		for _, name := range ownFiles {
			p := filepath.Join(plansDir, name)
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s still exists after ClearReset", p)
			}
		}
		for _, name := range siblingFiles {
			p := filepath.Join(plansDir, name)
			if _, err := os.Stat(p); err != nil {
				t.Errorf("sibling plan file %s was removed by ClearReset: %v", p, err)
			}
		}
	})

	t.Run("Prune", func(t *testing.T) {
		d, plansDir := setup(t)
		cleared, err := d.Prune(rec)
		if err != nil {
			t.Fatalf("Prune() = %v", err)
		}
		if len(cleared) != len(ownFiles) {
			t.Errorf("Prune() cleared %d files (%v), want %d", len(cleared), cleared, len(ownFiles))
		}
		for _, name := range ownFiles {
			p := filepath.Join(plansDir, name)
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Errorf("%s still exists after Prune", p)
			}
		}
		for _, name := range siblingFiles {
			p := filepath.Join(plansDir, name)
			if _, err := os.Stat(p); err != nil {
				t.Errorf("sibling plan file %s was removed by Prune: %v", p, err)
			}
		}
	})
}

func TestPruneAndClearResetRemoveContextCache(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"Prune", "ClearReset"} {
		t.Run(mode, func(t *testing.T) {
			d := Dirs{Outputs: layout.Layout{Work: t.TempDir(), State: t.TempDir()}, Own: t.TempDir()}
			ctxFile := filepath.Join(d.Own, "context", "kw-12", "bundle.json")
			ctxAtt := filepath.Join(d.Own, "context", "kw-12", "attachments", "0123456789ab-mcp-doc.md")
			otherFile := filepath.Join(d.Own, "context", "kw-99", "bundle.json")
			for _, p := range []string{ctxFile, ctxAtt, otherFile} {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			target := PruneTarget{RecordID: "KW-12", TaskID: "KW-12"}
			if mode == "Prune" {
				cleared, err := d.Prune(target)
				if err != nil {
					t.Fatalf("Prune() = %v", err)
				}
				if len(cleared) != 1 || cleared[0] != filepath.Join(d.Own, "context", "kw-12") {
					t.Fatalf("Prune() cleared = %v", cleared)
				}
			} else if err := d.ClearReset(target); err != nil {
				t.Fatalf("ClearReset() = %v", err)
			}
			if _, err := os.Lstat(filepath.Join(d.Own, "context", "kw-12")); !os.IsNotExist(err) {
				t.Fatalf("context/kw-12 still exists after %s", mode)
			}
			if _, err := os.Stat(otherFile); err != nil {
				t.Fatalf("sibling context removed by %s: %v", mode, err)
			}
		})
	}
}
