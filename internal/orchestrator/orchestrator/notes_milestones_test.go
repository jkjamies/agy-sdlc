package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

type ghIssueAPI struct {
	comments []string
	err      error
}

func (g *ghIssueAPI) Do(_ context.Context, method, path string, body, _ any) error {
	if method == "GET" && strings.HasPrefix(path, "/repos/o/r/issues?") {
		return nil
	}
	if method == "POST" && path == "/repos/o/r/issues/12/comments" {
		if g.err != nil {
			return g.err
		}
		m, _ := body.(map[string]any)
		text, _ := m["body"].(string)
		g.comments = append(g.comments, text)
		return nil
	}
	return fmt.Errorf("unexpected GitHub call %s %s", method, path)
}

type adfPosted struct {
	Body struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Type  string `json:"type"`
				Text  string `json:"text"`
				Marks []struct {
					Type  string            `json:"type"`
					Attrs map[string]string `json:"attrs"`
				} `json:"marks"`
			} `json:"content"`
		} `json:"content"`
	} `json:"body"`
}

func TestPullRequestMergedAndClosedMilestones(t *testing.T) {
	t.Parallel()
	const (
		prURL      = "https://github.com/o/r/pull/7"
		mergedNote = "The agent's pull request https://github.com/o/r/pull/7 merged.\n\n"
		closedNote = "The agent's pull request https://github.com/o/r/pull/7 c\u200blosed without merging.\n\n"
	)

	// 1. Merging or closing a Published or Waiting PR posts the closing milestone on Jira
	//    with a clickable ADF "link" mark on the PR URL (and U+200B defusal on "closed").
	var mu sync.Mutex
	var jiraBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var raw json.RawMessage
		_ = json.NewDecoder(req.Body).Decode(&raw)
		if req.Method == http.MethodPost && req.URL.Path == "/rest/api/3/issue/KW-12/comment" {
			mu.Lock()
			jiraBodies = append(jiraBodies, string(raw))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":"2026-10-13T12:00:00Z"}`))
	}))
	defer srv.Close()

	transitions := []struct {
		from       store.State
		prState    flow.PRState
		wantState  store.State
		wantSuffix string
		wantNote   string
	}{
		{store.Published, flow.PRMerged, store.Merged, " merged.", mergedNote},
		{store.Waiting, flow.PRMerged, store.Merged, " merged.", mergedNote},
		{store.Published, flow.PRClosed, store.Closed, " c\u200blosed without merging.", closedNote},
		{store.Waiting, flow.PRClosed, store.Closed, " c\u200blosed without merging.", closedNote},
	}

	for _, tc := range transitions {
		mu.Lock()
		jiraBodies = nil
		mu.Unlock()

		ej := newEnv(t)
		jiraSrc := &tickets.Jira{BaseURL: srv.URL, Auth: "Basic dGVzdA==", HTTP: srv.Client()}
		ej.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{jiraSrc}, nil }
		ej.gh.state = tc.prState
		seedJira := store.Record{
			ID: "KW-12", Source: "jira", State: tc.from, PR: 7, PRURL: prURL, Linked: true,
			Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"},
		}
		if err := ej.table.Put(seedJira); err != nil {
			t.Fatal(err)
		}
		ej.tick(t)
		gotRec := ej.want(t, tc.wantState)
		if !idle(gotRec) {
			t.Fatalf("Jira %s->%s: idle = false, notes=%v", tc.from, tc.wantState, gotRec.Notes)
		}
		// A second pass on a finished, drained record posts nothing further.
		ej.tick(t)

		mu.Lock()
		bodies := append([]string(nil), jiraBodies...)
		mu.Unlock()
		if len(bodies) != 1 {
			t.Fatalf("Jira %s->%s: posted %d comments, want 1: %v", tc.from, tc.wantState, len(bodies), bodies)
		}
		var doc adfPosted
		if err := json.Unmarshal([]byte(bodies[0]), &doc); err != nil {
			t.Fatalf("Jira %s->%s: decode ADF: %v", tc.from, tc.wantState, err)
		}
		if len(doc.Body.Content) == 0 || len(doc.Body.Content[0].Content) != 3 {
			t.Fatalf("Jira %s->%s: ADF content = %+v", tc.from, tc.wantState, doc.Body.Content)
		}
		runs := doc.Body.Content[0].Content
		badPrefix := runs[0].Text != "The agent's pull request " || len(runs[0].Marks) != 0
		badLink := runs[1].Text != prURL || len(runs[1].Marks) != 1 || runs[1].Marks[0].Type != "link" || runs[1].Marks[0].Attrs["href"] != prURL
		badSuffix := runs[2].Text != tc.wantSuffix || len(runs[2].Marks) != 0
		if badPrefix || badLink || badSuffix {
			t.Fatalf("Jira %s->%s: ADF runs = %+v", tc.from, tc.wantState, runs)
		}
	}

	// 2. Merging or closing a Published or Waiting PR posts the identical closing milestone on GitHub Issues.
	ghTk := tickets.Ticket{Source: "github", Key: "o/r#12", URL: "https://github.com/o/r/issues/12", Repo: "kodalitywasm"}
	ghRecID := RecordID(ghTk)
	for _, tc := range transitions {
		egh := newEnv(t)
		egh.src.tickets = nil
		api := &ghIssueAPI{}
		ghSrc := tickets.GitHub{API: api, Owner: "o", Repository: "r", RepoConfig: "kodalitywasm", Assignee: "owner", Label: "AGY"}
		egh.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{ghSrc}, nil }
		egh.gh.state = tc.prState
		seedGH := store.Record{ID: ghRecID, Source: "github:kodalitywasm", State: tc.from, PR: 7, PRURL: prURL, Linked: true, Ticket: ghTk}
		if err := egh.table.Put(seedGH); err != nil {
			t.Fatal(err)
		}
		egh.tick(t)
		gotRec, ok, err := egh.table.Get(ghRecID)
		if err != nil || !ok || gotRec.State != tc.wantState || !idle(gotRec) {
			t.Fatalf("GitHub %s->%s: rec = %+v, ok=%v, err=%v", tc.from, tc.wantState, gotRec, ok, err)
		}
		egh.tick(t)
		if len(api.comments) != 1 || api.comments[0] != tc.wantNote {
			t.Fatalf("GitHub %s->%s: comments = %q, want [%q]", tc.from, tc.wantState, api.comments, tc.wantNote)
		}
	}

	// 3. Fallback leads when PRURL is missing or not a valid github.com pull request URL.
	for _, badURL := range []string{"", "https://example.com/o/r/pull/7"} {
		ef := newEnv(t)
		recFallback := store.Record{ID: "KW-12", Source: "jira", PR: 7, PRURL: badURL, Ticket: tickets.Ticket{Source: "jira", Key: "KW-12"}}
		ef.o.notePRMerged(&recFallback)
		ef.o.notePRClosed(&recFallback)
		wantMerged := "The agent's pull request merged.\n\n"
		wantClosed := "The agent's pull request c\u200blosed without merging.\n\n"
		if len(recFallback.Notes) != 2 || recFallback.Notes[0] != wantMerged || recFallback.Notes[1] != wantClosed {
			t.Fatalf("PRURL=%q fallbacks = %q", badURL, recFallback.Notes)
		}
	}

	// 4. Transient Comment failure on the merge/close pass keeps !idle(rec) true across
	//    subsequent passes even though rec.State is final, blocks pruning, and gives up
	//    with a Remark after postAttempts tries without clobbering rec.Reason.
	er := newEnv(t)
	er.o.PruneAfter = 24 * time.Hour
	var pruned []string
	er.o.Prune = func(r store.Record) error { pruned = append(pruned, r.ID); return nil }
	toPublished(t, er) // posts open comment #1
	er.src.commentErr = errors.New("jira 503")
	er.gh.state = flow.PRMerged
	if err := er.o.Tick(ctx); err == nil {
		t.Fatal("expected merge comment failure to surface")
	}
	mergedRec := er.want(t, store.Merged)
	if !mergedRec.State.Final() || idle(mergedRec) || len(mergedRec.Notes) != 1 || mergedRec.NoteAttempts != 1 || len(er.src.comments) != 1 {
		t.Fatalf("after failed merge note: idle=%v attempts=%d notes=%v comments=%v", idle(mergedRec), mergedRec.NoteAttempts, mergedRec.Notes, er.src.comments)
	}
	er.jump(48 * time.Hour)
	if err := er.o.Tick(ctx); err == nil {
		t.Fatal("expected second merge comment retry failure to surface")
	}
	mergedRec = er.want(t, store.Merged)
	if idle(mergedRec) || mergedRec.NoteAttempts != 2 || len(pruned) != 0 {
		t.Fatalf("after retry #2: idle=%v attempts=%d pruned=%v", idle(mergedRec), mergedRec.NoteAttempts, pruned)
	}
	er.src.commentErr = nil
	er.tick(t)
	mergedRec = er.want(t, store.Merged)
	if !idle(mergedRec) || len(mergedRec.Notes) != 0 || mergedRec.NoteAttempts != 0 {
		t.Fatalf("after recovery: idle=%v attempts=%d notes=%v", idle(mergedRec), mergedRec.NoteAttempts, mergedRec.Notes)
	}
	wantRecovery := "KW-12: " + mergedNote
	if len(er.src.comments) != 2 || er.src.comments[1] != wantRecovery {
		t.Fatalf("after recovery comments = %q", er.src.comments)
	}

	// Give-up after postAttempts tries on a closed GitHub Issue PR.
	eg := newEnv(t)
	eg.src.tickets = nil
	failAPI := &ghIssueAPI{err: errors.New("github 502")}
	ghFailSrc := tickets.GitHub{API: failAPI, Owner: "o", Repository: "r", RepoConfig: "kodalitywasm", Assignee: "owner", Label: "AGY"}
	eg.o.Sources = func(context.Context) ([]tickets.Source, error) { return []tickets.Source{ghFailSrc}, nil }
	eg.gh.state = flow.PRClosed
	seedFail := store.Record{ID: ghRecID, Source: "github:kodalitywasm", State: store.Waiting, PR: 7, PRURL: prURL, Linked: true, Ticket: ghTk}
	if err := eg.table.Put(seedFail); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= postAttempts; attempt++ {
		if err := eg.o.Tick(ctx); err == nil {
			t.Fatalf("attempt %d: expected GitHub comment error", attempt)
		}
		closedRec, _, _ := eg.table.Get(ghRecID)
		if attempt < postAttempts && (idle(closedRec) || closedRec.NoteAttempts != attempt) {
			t.Fatalf("attempt %d: idle=%v attempts=%d", attempt, idle(closedRec), closedRec.NoteAttempts)
		}
	}
	closedRec, _, _ := eg.table.Get(ghRecID)
	lastWhy := closedRec.History[len(closedRec.History)-1].Why
	if closedRec.State != store.Closed || !idle(closedRec) || closedRec.Reason != "the pull request closed without merging" || !strings.Contains(lastWhy, "gave up posting a message after 5 tries: github 502") {
		t.Fatalf("after give-up: state=%s idle=%v reason=%q lastWhy=%q", closedRec.State, idle(closedRec), closedRec.Reason, lastWhy)
	}

	// Full pending note queue (maxPendingNotes entries) when the pre-step post fails
	// preserves all existing pending notes, transitions immediately, and delivers the
	// closing milestone in order once older notes drain, for both PRMerged and PRClosed.
	fullCases := []struct {
		from      store.State
		prState   flow.PRState
		wantState store.State
		wantNote  string
	}{
		{store.Published, flow.PRMerged, store.Merged, mergedNote},
		{store.Waiting, flow.PRClosed, store.Closed, closedNote},
	}
	for _, tc := range fullCases {
		efull := newEnv(t)
		var pending []string
		for i := range maxPendingNotes {
			n := publish.TicketNote(fmt.Sprintf("The agent stopped: prior %d.", i), "")
			pending = append(pending, n)
		}
		seedFull := store.Record{
			ID: "KW-12", Source: "jira", State: tc.from, PR: 7, PRURL: prURL, Linked: true,
			Notes: append([]string(nil), pending...), NoteAttempts: 1,
			Ticket: tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "kodalitywasm"},
		}
		if err := efull.table.Put(seedFull); err != nil {
			t.Fatal(err)
		}
		efull.src.commentErr = errors.New("jira 503")
		efull.gh.state = tc.prState
		if err := efull.o.Tick(ctx); err == nil {
			t.Fatalf("%s->%s: expected pre-step comment failure", tc.from, tc.wantState)
		}
		fullRec := efull.want(t, tc.wantState)
		if len(fullRec.Notes) != maxClosingNotes || fullRec.NoteAttempts != 2 || idle(fullRec) {
			t.Fatalf("%s->%s: len(Notes)=%d (want %d), attempts=%d, idle=%v", tc.from, tc.wantState, len(fullRec.Notes), maxClosingNotes, fullRec.NoteAttempts, idle(fullRec))
		}
		efull.src.commentErr = nil
		efull.tick(t)
		drainedRec := efull.want(t, tc.wantState)
		if !idle(drainedRec) || len(drainedRec.Notes) != 0 || len(efull.src.comments) != maxClosingNotes {
			t.Fatalf("%s->%s after drain: idle=%v notes=%v comments=%d", tc.from, tc.wantState, idle(drainedRec), drainedRec.Notes, len(efull.src.comments))
		}
		for i, wantPending := range pending {
			wantEntry := "KW-12: " + wantPending
			if got := efull.src.comments[i]; got != wantEntry {
				t.Fatalf("%s->%s comment[%d] = %q, want %q", tc.from, tc.wantState, i, got, wantEntry)
			}
		}
		wantClosing := "KW-12: " + tc.wantNote
		if gotLast := efull.src.comments[maxPendingNotes]; gotLast != wantClosing {
			t.Fatalf("%s->%s closing comment = %q, want %q", tc.from, tc.wantState, gotLast, wantClosing)
		}
	}

	// 5. Dropped records, schedule:* records, and standalone adopted github-pr:* records post no ticket notes on merge/close.
	for _, endState := range []flow.PRState{flow.PRMerged, flow.PRClosed} {
		// Dropped Jira record stays silent.
		edrop := newEnv(t)
		toPublished(t, edrop)
		edrop.src.comments = nil
		if _, err := edrop.o.Drop(ctx, "KW-12"); err != nil {
			t.Fatalf("Drop: %v", err)
		}
		edrop.gh.state = endState
		edrop.tick(t)
		if len(edrop.src.comments) != 0 {
			t.Fatalf("dropped Jira PR (%s) posted comments: %v", endState, edrop.src.comments)
		}

		// Scheduled prompt PR record stays silent.
		esched := newEnv(t)
		esched.src.tickets = nil
		esched.gh.state = endState
		seedSched := store.Record{
			ID: "SCHED-weekly-20261014", Source: "schedule:weekly", State: store.Published, PR: 7, PRURL: prURL, Linked: true,
			Ticket: tickets.Ticket{Source: "schedule", Key: "weekly", Repo: "kodalitywasm"},
		}
		if err := esched.table.Put(seedSched); err != nil {
			t.Fatal(err)
		}
		esched.tick(t)
		schedRec, _, _ := esched.table.Get("SCHED-weekly-20261014")
		if !schedRec.State.Final() || len(schedRec.Notes) != 0 || len(esched.src.comments) != 0 {
			t.Fatalf("schedule PR (%s): rec=%+v comments=%v", endState, schedRec, esched.src.comments)
		}

		// Standalone adopted github-pr:* record stays silent from both Published and Waiting.
		for _, startFrom := range []store.State{store.Published, store.Waiting} {
			eadopt := newEnv(t)
			eadopt.src.tickets = nil
			if _, err := eadopt.o.Adopt(ctx, "o/r#7"); err != nil {
				t.Fatalf("Adopt: %v", err)
			}
			recs, _ := eadopt.table.List()
			adopted := recs[0]
			if startFrom == store.Waiting {
				adopted.Move(store.Waiting, "waiting on owner", eadopt.o.Now())
				_ = eadopt.table.Put(adopted)
			}
			eadopt.gh.state = endState
			eadopt.tick(t)
			adoptedAfter, _, _ := eadopt.table.Get(adopted.ID)
			if !adoptedAfter.State.Final() || len(adoptedAfter.Notes) != 0 || len(eadopt.src.comments) != 0 {
				t.Fatalf("adopted PR (%s->%s): rec=%+v comments=%v", startFrom, endState, adoptedAfter, eadopt.src.comments)
			}
		}
	}

	// 6. isAgentTicketLead, isIgnoredComment, and ticketResponse recognize both new leads
	//    (raw and zero-width-space defused) without matching owner replies.
	for _, lead := range []string{
		"The agent's pull request merged.",
		"The agent's pull request https://github.com/o/r/pull/7 merged.",
		"The agent's pull request closed without merging.",
		"The agent's pull request c\u200blosed without merging.",
		"The agent's pull request https://github.com/o/r/pull/7 closed without merging.",
		"The agent's pull request https://github.com/o/r/pull/7 c\u200blosed without merging.",
	} {
		if !isAgentTicketLead(lead) || !isIgnoredComment(lead) {
			t.Fatalf("lead %q not recognized as agent ticket note", lead)
		}
	}
	for _, reply := range []string{
		"The agent's pull request should not be merged.",
		"The agent's pull request was closed without merging.",
		"The agent's pull request https://evil.example/o/r/pull/7 merged.",
		"The agent's pull request https://evil.example/o/r/pull/7 closed without merging.",
	} {
		if isAgentTicketLead(reply) || isIgnoredComment(reply) {
			t.Fatalf("owner reply %q falsely matched as agent ticket note", reply)
		}
	}

	// A sibling multi-repo record waiting on open questions ignores closing milestone comments posted on the shared ticket.
	epoll := newEnv(t)
	asked := time.Date(2026, 10, 13, 18, 0, 0, 0, time.UTC)
	epoll.src.postedAt = asked
	epoll.say(1, mergedNote)
	epoll.say(2, closedNote)
	sibling := store.Record{
		ID:        "KW-12-other",
		Source:    "jira",
		State:     store.Approval,
		AskedAt:   asked,
		Questions: []string{"Should we migrate the legacy endpoint too?"},
		Ticket:    tickets.Ticket{Source: "jira", Key: "KW-12", Repo: "other"},
	}
	approved, answer, err := epoll.o.ticketResponse(ctx, &sibling, []tickets.Source{epoll.src})
	if err != nil || approved || answer != "" {
		t.Fatalf("ticketResponse on closing milestones = (%v, %q, %v), want (false, \"\", nil)", approved, answer, err)
	}
}
