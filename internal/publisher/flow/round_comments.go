package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// teammates are the repo config's reviewers who are people, not teams,
// other than the owner: a thread one of them starts counts once the owner
// or CodeRabbit backs it.
func teammates(cfg repoconfig.Config, owner string) []string {
	var out []string
	for _, r := range cfg.ReviewersBut(owner) {
		if !strings.Contains(r, "/") {
			out = append(out, r)
		}
	}
	return out
}

// roleOf is the role an asker has on the pull request, which the agent
// weighs their word by.
func roleOf(c resolve.Comment, owner string, bots, mates []string) string {
	login := strings.TrimSuffix(c.Author, "[bot]")
	has := func(list []string) bool {
		for _, l := range list {
			if strings.EqualFold(strings.TrimSuffix(l, "[bot]"), login) {
				return true
			}
		}
		return false
	}
	// A person can't pass for a bot, nor a bot for a person, whatever the
	// login says.
	bot := c.AuthorType == "Bot"
	switch {
	case !bot && strings.EqualFold(login, owner):
		return task.RoleOwner
	case bot && has(bots):
		return task.RoleReviewBot
	case !bot && has(mates):
		return task.RoleTeammate
	}
	return task.RoleOther
}

func resolveRoundIdentity(ac app.Config, cfg repoconfig.Config, pr resolve.PR) (origin, owner, repo string) {
	if o, r, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web); err == nil {
		return normalizeWebOrigin(ac.Web), o, r
	}
	if orig, o, r, ok := parsePRURLIdentity(pr.URL); ok {
		return orig, o, r
	}
	return "", "", ""
}

// resolveTask turns a decision into a task for the worker. The task is
// scoped by the pull request's origin/repository identity and numbered by the
// round's place in the pull request's life, so distinct PR identities and later
// rounds never reuse another round's task files, attempts, or outputs. Threads
// get short IDs the agent can answer by.
func resolveTask(ac app.Config, cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	title := pr.Title
	if title == "" && pr.Body == "" {
		title = fmt.Sprintf("PR #%d", pr.Number)
	}
	origin, owner, repo := resolveRoundIdentity(ac, cfg, pr)
	t := task.Task{
		ID:      task.RoundTaskID(cfg.Name, origin, owner, repo, pr.Number, d.Seq),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: task.SourceGitHubPR, Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: title, Body: pr.Body},
		Budget: cfg.Budget,
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, BaseSHA: d.BaseSHA, Round: d.Seq},
	}
	if cfg := cfg.WithDefaults(); cfg.Validate() == nil {
		t.RepoConfig = cfg
	}
	t.ApplyDefaults()
	mates := teammates(cfg, ac.Owner)
	for i, th := range d.Threads {
		root := th.Root()
		tt := task.Thread{ID: fmt.Sprintf("T%d", i+1), NodeID: th.ID, CommentID: root.DatabaseID, Path: th.Path, Line: th.Line,
			ByBot: root.AuthorType == "Bot", ByCodeRabbit: isCodeRabbitComment(root, ac.ReviewBots), Endorsed: th.Endorsed}
		for _, c := range th.Pending {
			tt.Asks = append(tt.Asks, task.Ask{Author: c.Author, Role: roleOf(c, ac.Owner, ac.ReviewBots, mates), Body: c.Body})
		}
		t.PR.Threads = append(t.PR.Threads, tt)
	}
	for i, c := range d.Checks {
		t.PR.Checks = append(t.PR.Checks, task.Check{ID: fmt.Sprintf("C%d", i+1), Name: c.Name, Summary: cutRunes(c.Summary, maxCheckSummary)})
	}
	for i, c := range d.Comments {
		t.PR.Comments = append(t.PR.Comments, task.PRComment{
			ID:        fmt.Sprintf("P%d", i+1),
			CommentID: c.DatabaseID,
			Author:    c.Author,
			Body:      c.Body,
		})
	}
	fitPRComments(&t)
	fitCheckText(&t, d.Checks)
	return t
}

const (
	// maxCheckSummary bounds what a failing check says of itself, in its task.
	maxCheckSummary = 4000
	// maxCheckText bounds one check run's standard detail text in its task.
	maxCheckText = 64 << 10
	// maxContextBody bounds the pull request body when trimming oversized comment batches.
	maxContextBody = 24 << 10
)

// queuedItemSampleTimestamp uses the widest RFC3339Nano form so fitCheckText
// budgets against the full indented queue.Item written by queue.Push and Claim.
var queuedItemSampleTimestamp = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("UTC-7", -7*3600))

func encodedQueueItemSize(t task.Task) (int, error) {
	if t.Issued.IsZero() {
		t.Issued = queuedItemSampleTimestamp
	}
	b, err := queue.EncodeItem(queue.Item{
		Task:     t,
		Enqueued: queuedItemSampleTimestamp,
		Claims:   3,
	})
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

func fitsQueueItem(t task.Task) bool {
	sz, err := encodedQueueItemSize(t)
	return err == nil && sz <= queue.MaxItem
}

// fitPRComments trims a round's owner-comment batch when the full queue item
// would exceed queue.MaxItem. Standalone-oversized comments are dropped first
// (recording SkippedCommentID so an unanswered oversized comment never blocks
// later normal comments or advances the contiguous watermark past it); normal
// comments then drop highest-CommentID first so omitted trailing comments run
// next round; and a lone remaining oversized comment is marked Truncated so
// publication escalates to the owner without marking it answered.
func fitPRComments(t *task.Task) {
	if t.PR == nil || len(t.PR.Comments) == 0 {
		return
	}
	size, err := encodedQueueItemSize(*t)
	if err != nil || size <= queue.MaxItem {
		return
	}
	if trimTicketBody(t, maxContextBody) {
		return
	}
	minKeep := 0
	if len(t.PR.Threads) == 0 && len(t.PR.Checks) == 0 {
		minKeep = 1
	}
	if dropOversizedComments(t, minKeep) {
		reconcileSkippedCommentID(t.PR)
		return
	}
	if dropHighestIDComments(t, minKeep) {
		reconcileSkippedCommentID(t.PR)
		return
	}
	if len(t.PR.Comments) == 1 {
		truncateLoneComment(t)
	}
	reconcileSkippedCommentID(t.PR)
}

func trimTicketBody(t *task.Task, limit int) bool {
	if len([]rune(t.Ticket.Body)) <= limit {
		return false
	}
	t.Ticket.Body = cutRunes(t.Ticket.Body, limit)
	if t.Ticket.Title == "" && t.Ticket.Body == "" {
		t.Ticket.Body = "…"
	}
	return fitsQueueItem(*t)
}

func dropOversizedComments(t *task.Task, minKeep int) bool {
	for len(t.PR.Comments) > minKeep {
		oversizedIdx := -1
		for i, c := range t.PR.Comments {
			if standaloneCommentOversized(*t, c) {
				oversizedIdx = i
				break
			}
		}
		if oversizedIdx < 0 {
			return false
		}
		cid := t.PR.Comments[oversizedIdx].CommentID
		if cid > 0 && (t.PR.SkippedCommentID == 0 || cid < t.PR.SkippedCommentID) {
			t.PR.SkippedCommentID = cid
		}
		t.PR.Comments = slices.Delete(t.PR.Comments, oversizedIdx, oversizedIdx+1)
		renumberPRComments(t.PR.Comments)
		if fitsQueueItem(*t) {
			return true
		}
	}
	return false
}

func dropHighestIDComments(t *task.Task, minKeep int) bool {
	for len(t.PR.Comments) > minKeep {
		drop := len(t.PR.Comments) - 1
		for i := len(t.PR.Comments) - 2; i >= 0; i-- {
			if t.PR.Comments[i].CommentID > t.PR.Comments[drop].CommentID {
				drop = i
			}
		}
		t.PR.Comments = slices.Delete(t.PR.Comments, drop, drop+1)
		renumberPRComments(t.PR.Comments)
		if fitsQueueItem(*t) {
			return true
		}
	}
	return false
}

func truncateLoneComment(t *task.Task) {
	if trimTicketBody(t, maxCheckSummary) {
		return
	}
	body := strings.TrimSpace(t.PR.Comments[0].Body)
	t.PR.Comments[0].Truncated = true
	t.PR.Comments[0].Body = ""
	emptySize, err := encodedQueueItemSize(*t)
	if err != nil || emptySize >= queue.MaxItem {
		return
	}
	avail := queue.MaxItem - emptySize + 2
	fitted := fitJSONString(body, avail, len([]rune(body)))
	if strings.TrimSpace(fitted) == "" && avail >= 5 {
		fitted = "…"
	}
	t.PR.Comments[0].Body = fitted
}

func renumberPRComments(comments []task.PRComment) {
	for i := range comments {
		comments[i].ID = fmt.Sprintf("P%d", i+1)
	}
}

func reconcileSkippedCommentID(pr *task.PullRequest) {
	if pr.SkippedCommentID <= 0 {
		return
	}
	var maxKept int64
	for _, c := range pr.Comments {
		if c.CommentID > maxKept {
			maxKept = c.CommentID
		}
	}
	if maxKept < pr.SkippedCommentID {
		pr.SkippedCommentID = 0
	}
}

func standaloneCommentOversized(t task.Task, c task.PRComment) bool {
	pr := *t.PR
	pr.Comments = []task.PRComment{{ID: "P1", CommentID: c.CommentID, Author: c.Author, Body: c.Body}}
	pr.SkippedCommentID = c.CommentID
	t.PR = &pr
	if len([]rune(t.Ticket.Body)) > maxCheckSummary {
		t.Ticket.Body = cutRunes(t.Ticket.Body, maxCheckSummary)
	}
	sz, err := encodedQueueItemSize(t)
	return err == nil && sz > queue.MaxItem
}

// FitResolveTask re-fits a resolve task's PR comments, body, and check detail
// text to queue.MaxItem after dispatch-time fields (such as mirror metadata)
// are populated, reporting whether the final queue item fits within MaxItem.
func FitResolveTask(t *task.Task) bool {
	if fitsQueueItem(*t) {
		return true
	}
	if t.PR == nil {
		return false
	}
	checkTexts := make([]string, len(t.PR.Checks))
	hasCheckText := false
	for i := range t.PR.Checks {
		if t.PR.Checks[i].Text != "" {
			checkTexts[i] = t.PR.Checks[i].Text
			t.PR.Checks[i].Text = ""
			hasCheckText = true
		}
	}
	fitPRComments(t)
	if !fitsQueueItem(*t) {
		_ = trimTicketBody(t, maxContextBody)
	}
	if !fitsQueueItem(*t) {
		_ = trimTicketBody(t, maxCheckSummary)
	}
	if hasCheckText {
		fitCheckTextStrings(t, checkTexts)
	}
	return fitsQueueItem(*t)
}

func fitCheckText(t *task.Task, checks []resolve.Check) {
	texts := make([]string, len(checks))
	for i, c := range checks {
		texts[i] = c.Text
	}
	fitCheckTextStrings(t, texts)
}

func fitCheckTextStrings(t *task.Task, texts []string) {
	var order []int
	for i, txt := range texts {
		if txt != "" {
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		return
	}
	baseSize, err := encodedQueueItemSize(*t)
	if err != nil || baseSize >= queue.MaxItem {
		return
	}
	avail := queue.MaxItem - baseSize
	slices.SortFunc(order, func(a, b int) int {
		return len(texts[a]) - len(texts[b])
	})
	const fieldOverhead = len(",\n          \"text\": ")
	for pos, idx := range order {
		rem := len(order) - pos
		share := min(maxCheckText, avail/rem-fieldOverhead)
		if share <= 0 {
			break
		}
		txt := fitJSONStringTail(texts[idx], share, maxCheckText)
		if txt == "" {
			continue
		}
		t.PR.Checks[idx].Text = txt
		nextSize, err := encodedQueueItemSize(*t)
		if err != nil || nextSize > queue.MaxItem {
			t.PR.Checks[idx].Text = ""
			continue
		}
		avail = queue.MaxItem - nextSize
		if avail <= 0 {
			break
		}
	}
}

func fitJSONStringTail(s string, maxJSONBytes, maxRunes int) string {
	if maxJSONBytes <= 2 || maxRunes <= 0 {
		return ""
	}
	cur := tailRunes(s, maxRunes)
	for cur != "" {
		q, err := json.Marshal(cur)
		if err != nil {
			return ""
		}
		if len(q) <= maxJSONBytes {
			return cur
		}
		runes := []rune(cur)
		next := len(runes) * max(maxJSONBytes-2, 1) / len(q)
		if next >= len(runes) {
			next = len(runes) - 1
		}
		if next <= 0 {
			return ""
		}
		candidate := tailRunes(s, next)
		if len([]rune(candidate)) >= len(runes) {
			candidate = string(runes[len(runes)-next:])
		}
		cur = candidate
	}
	return ""
}

func tailRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	start := len(runes) - limit
	tail := string(runes[start:])
	if runes[start-1] != '\n' {
		if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl+1 < len(tail) {
			return tail[nl+1:]
		}
	}
	return tail
}

func fitJSONString(s string, maxJSONBytes, maxRunes int) string {
	if maxJSONBytes <= 2 || maxRunes <= 0 {
		return ""
	}
	cur := cutRunes(s, maxRunes)
	for cur != "" {
		q, err := json.Marshal(cur)
		if err != nil {
			return ""
		}
		if len(q) <= maxJSONBytes {
			return cur
		}
		runes := []rune(cur)
		next := len(runes) * max(maxJSONBytes-2, 1) / len(q)
		if next >= len(runes) {
			next = len(runes) - 1
		}
		if next <= 0 {
			return ""
		}
		candidate := cutRunes(s, next)
		if len([]rune(candidate)) >= len(runes) {
			candidate = string(runes[:next])
		}
		cur = candidate
	}
	return ""
}
