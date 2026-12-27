package flow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

type roundReplyTarget struct {
	ac    app.Config
	owner string
	repo  string
	t     task.Task
	res   task.Result
}

type roundReplyState struct {
	checkAnswers   []publish.CheckAnswer
	checkNames     []string
	commentAnswers []publish.CommentAnswer
	commentIDs     []int64
	needs          []publish.Open
	wantChecks     bool
	wantComments   bool
	held           bool
	unreviewed     bool
	bypassed       bool
	protectedHeld  bool
	uiUnverified   bool
}

func (s *roundReplyState) includedAnswers() ([]publish.CheckAnswer, []publish.CommentAnswer) {
	var inclChecks []publish.CheckAnswer
	if s.wantChecks {
		inclChecks = s.checkAnswers
	}
	var inclComments []publish.CommentAnswer
	if s.wantComments {
		inclComments = s.commentAnswers
	}
	return inclChecks, inclComments
}

// answerThreads answers each of a fix round's threads by the agent's
// verdict: a fix with the fixing commit, resolving the thread when a bot
// started it; a mistaken thread with the agent's reason; and one that needs
// a person with its question, after which the pull request goes to the
// owner for those. An unreviewed fix, which no CodeRabbit review covers,
// sends it to the owner too, and held keeps a draft one. Thread and comment
// IDs come from the task, never from the worker's result, and a thread the
// result doesn't answer needs a person. It marks the record answered once
// every step has succeeded.
func answerThreads(ctx context.Context, client githubapp.Client, ac app.Config, owner, repo string, t task.Task, res task.Result, held bool, prPath string, p *Published) {
	failures := len(p.Problems)
	defer func() { p.Answered = len(p.Problems) == failures }()

	needs, disps := answerReviewThreads(ctx, client, owner, repo, t, res, p)
	tallyThreadDispositions(prPath, p, disps)

	checkAnswers, checkNames, checkNeeds := collectCheckAnswers(owner, repo, t, res, p)
	commentAnswers, commentIDs, hasTruncated, commentNeeds := collectCommentAnswers(owner, repo, t, res, p)
	needs = append(needs, checkNeeds...)
	needs = append(needs, commentNeeds...)

	unreviewed := res.Outcome == task.Unreviewed
	bypassed := !unreviewed && res.HasBypassedBlocking()
	protectedHeld := res.HasProtectedFiles()
	uiUnverified := p.UIUnverified != ""
	needHandoff := len(needs) > 0 || unreviewed || bypassed || protectedHeld || uiUnverified

	onlyTruncatedComments := len(commentIDs) == 0 && hasTruncated
	if onlyTruncatedComments {
		p.CommentsAnswered = true
	}
	st := roundReplyState{
		checkAnswers:   checkAnswers,
		checkNames:     checkNames,
		commentAnswers: commentAnswers,
		commentIDs:     commentIDs,
		needs:          needs,
		wantChecks:     len(checkAnswers) > 0 && !p.ChecksAnswered,
		wantComments:   len(commentAnswers) > 0 && !onlyTruncatedComments && !p.CommentsAnswered,
		held:           held,
		unreviewed:     unreviewed,
		bypassed:       bypassed,
		protectedHeld:  protectedHeld,
		uiUnverified:   uiUnverified,
	}
	target := roundReplyTarget{ac: ac, owner: owner, repo: repo, t: t, res: res}
	if needHandoff {
		postRoundHandoff(ctx, client, target, &st, p)
	} else if st.wantChecks || st.wantComments {
		postRoundReply(ctx, client, target, &st, p)
	}
	reconcileRoundRecords(prPath, t, checkNames, commentIDs, p)
}

func answerReviewThreads(ctx context.Context, client githubapp.Client, owner, repo string, t task.Task, res task.Result, p *Published) ([]publish.Open, []ReviewDisposition) {
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.Threads {
		outcomes[o.ID] = o
	}
	replied, resolved := set(p.Replied), set(p.Resolved)
	var needs []publish.Open
	var disps []ReviewDisposition
	for _, th := range t.PR.Threads {
		o, ok := outcomes[th.ID]
		verdict := o.Answer()
		switch {
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this thread"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this thread, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openThread(t, th, o.Note, owner, repo))
		}
		if !replied[th.ID] {
			body := threadReplyBody(verdict, p.Commit, o.Note)
			if err := publish.Reply(ctx, client, owner, repo, t.PR.Number, th.CommentID, body); err != nil {
				p.Problems = append(p.Problems, fmt.Sprintf("reply on %s: %v", th.ID, err))
				continue
			}
			p.Replied = append(p.Replied, th.ID)
		}
		if th.ByCodeRabbit {
			disps = append(disps, ReviewDisposition{Key: dispositionKey(t, th), Verdict: verdict})
		}
		if verdict == task.VerdictFixed && th.ByBot && !resolved[th.ID] {
			if err := publish.ResolveThread(ctx, client, th.NodeID); err != nil {
				p.Problems = append(p.Problems, fmt.Sprintf("resolve %s: %v", th.ID, err))
				continue
			}
			p.Resolved = append(p.Resolved, th.ID)
		}
	}
	return needs, disps
}

func threadReplyBody(verdict, commit, note string) string {
	switch verdict {
	case task.VerdictFixed:
		return publish.FixedReply(commit, note)
	case task.VerdictInvalid:
		return publish.DeclinedReply(note)
	default:
		return publish.QuestionReply(note)
	}
}

func postRoundHandoff(ctx context.Context, client githubapp.Client, target roundReplyTarget, st *roundReplyState, p *Published) {
	if p.HandedOff {
		return
	}
	if !reconcilePostedRoundReply(ctx, client, target.ac, target.owner, target.repo, target.t, st.commentIDs, st.checkNames, &st.wantComments, &st.wantChecks, p) {
		return
	}
	inclChecks, inclComments := st.includedAnswers()
	why := roundHandoffWhy(target.t, target.res, p, st.needs, st.unreviewed, st.bypassed, st.protectedHeld, st.uiUnverified)
	body := publish.RoundHandoff(why, target.t.PR.HeadSHA, p.Commit, inclChecks, inclComments, st.needs)
	if err := publish.CheckOutgoing(body); err != nil {
		p.Problems = append(p.Problems, "hand off: "+err.Error())
		return
	}
	var escErr error
	if st.protectedHeld && p.Commit != "" {
		escErr = publish.EscalateDraft(ctx, client, target.owner, target.repo, target.t.PR.Number, target.ac.CapLabel, target.ac.Owner, body)
	} else {
		escErr = publish.Escalate(ctx, client, target.owner, target.repo, target.t.PR.Number, target.ac.CapLabel, target.ac.Owner, body, st.held || st.bypassed || st.protectedHeld || st.uiUnverified)
	}
	if escErr != nil {
		p.Problems = append(p.Problems, "hand off: "+escErr.Error())
		return
	}
	p.HandedOff = true
	if len(st.checkAnswers) > 0 {
		p.ChecksAnswered = true
	}
	if len(st.commentAnswers) > 0 {
		p.CommentsAnswered = true
	}
}

func postRoundReply(ctx context.Context, client githubapp.Client, target roundReplyTarget, st *roundReplyState, p *Published) {
	if !reconcilePostedRoundReply(ctx, client, target.ac, target.owner, target.repo, target.t, st.commentIDs, st.checkNames, &st.wantComments, &st.wantChecks, p) {
		return
	}
	if !st.wantChecks && !st.wantComments {
		return
	}
	inclChecks, inclComments := st.includedAnswers()
	body := publish.RoundReply(target.t.PR.HeadSHA, p.Commit, inclChecks, inclComments)
	if err := publish.CheckOutgoing(body); err != nil {
		p.Problems = append(p.Problems, "answer the round: "+err.Error())
		return
	}
	if err := publish.Comment(ctx, client, target.owner, target.repo, target.t.PR.Number, body); err != nil {
		p.Problems = append(p.Problems, "answer the round: "+err.Error())
		return
	}
	if st.wantChecks {
		p.ChecksAnswered = true
	}
	if st.wantComments {
		p.CommentsAnswered = true
	}
}

func roundHandoffWhy(t task.Task, res task.Result, p *Published, needs []publish.Open, unreviewed, bypassed, protectedHeld, uiUnverified bool) string {
	// What the round answered: its threads, its failing checks, its top-level PR comments, or a pure base sync.
	pureSync := len(t.PR.Threads) == 0 && len(t.PR.Checks) == 0 && len(t.PR.Comments) == 0
	every := roundItemsLabel(t.PR)
	var why string
	switch {
	case pureSync && unreviewed:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, but no CodeRabbit review covers that change, so it waits for the owner. The worker says: %s", p.Commit, t.BaseRef, res.Reason)
		if len(res.ProtectedFiles) > 0 {
			why += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
		}
	case pureSync && bypassed && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, bypassed blocking CodeRabbit CLI findings, and modified review-held files for manual review, so it waits for the owner.\n\n%s\n\nModified review-held files:\n%s",
			p.Commit, t.BaseRef, publish.BypassedSummary(res.BypassedFindings), publish.ProtectedSummary(res.ProtectedFiles))
	case pureSync && bypassed:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.\n\n%s", p.Commit, t.BaseRef, publish.BypassedSummary(res.BypassedFindings))
	case pureSync && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, and modified review-held files that require manual review, so it waits for the owner.\n\n%s", p.Commit, t.BaseRef, publish.ProtectedSummary(res.ProtectedFiles))
	case pureSync && uiUnverified:
		why = fmt.Sprintf("The agent pushed %s to sync with %s, but local UI verification was unverifiable, so it waits for the owner.\n\n%s", p.Commit, t.BaseRef, p.UIUnverified)
	case unreviewed:
		why = fmt.Sprintf("The agent pushed %s and answered %s, but no CodeRabbit review covers that change, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d need the owner's decision.", len(needs))
		}
		why += " The worker says: " + res.Reason
		if len(res.ProtectedFiles) > 0 {
			why += "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
		}
	case bypassed && protectedHeld:
		why = fmt.Sprintf("The agent pushed %s and answered %s, bypassed blocking CodeRabbit CLI findings, and modified review-held files for manual review, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.BypassedSummary(res.BypassedFindings) + "\n\nModified review-held files:\n" + publish.ProtectedSummary(res.ProtectedFiles)
	case bypassed:
		why = fmt.Sprintf("The agent pushed %s and answered %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.", p.Commit, every)
		if p.Commit == "" {
			why = fmt.Sprintf("The agent answered %s, and bypassed blocking CodeRabbit CLI findings for manual review, so it waits for the owner.", every)
		}
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.BypassedSummary(res.BypassedFindings)
	case protectedHeld:
		why = fmt.Sprintf("The agent pushed %s and answered %s, and modified review-held files that require manual review, so it waits for the owner.", p.Commit, every)
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + publish.ProtectedSummary(res.ProtectedFiles)
	case uiUnverified:
		why = fmt.Sprintf("The agent pushed %s and answered %s, but local UI verification was unverifiable, so it waits for the owner.", p.Commit, every)
		if p.Commit == "" {
			why = fmt.Sprintf("The agent answered %s, but local UI verification was unverifiable, so it waits for the owner.", every)
		}
		if len(needs) > 0 {
			why += fmt.Sprintf(" %d also need the owner's decision.", len(needs))
		}
		why += "\n\n" + p.UIUnverified
	case p.Commit != "":
		why = fmt.Sprintf("The agent pushed %s and answered %s, and %d need the owner's decision.", p.Commit, every, len(needs))
	default:
		why = fmt.Sprintf("The agent answered %s, and %d need the owner's decision.", every, len(needs))
	}
	if uiUnverified && (unreviewed || bypassed || protectedHeld) && p.UIUnverified != "" {
		why += "\n\nLocal UI verification was unverifiable:\n" + p.UIUnverified
	}
	return why
}

func reconcileRoundRecords(prPath string, t task.Task, checkNames []string, commentIDs []int64, p *Published) {
	if p.ChecksAnswered && len(checkNames) > 0 {
		if err := setAnswered(prPath, t.PR.HeadSHA, checkNames); err != nil {
			// The comment's markers still say so.
			p.Problems = append(p.Problems, "record the checks answered: "+err.Error())
		}
	}
	if p.CommentsAnswered && len(commentIDs) > 0 {
		if err := setAnsweredComments(prPath, commentIDs, t.PR.SkippedCommentID); err != nil {
			// The comment's markers still say so.
			p.Problems = append(p.Problems, "record the comments answered: "+err.Error())
		}
	}
}

func roundItemsLabel(pr *task.PullRequest) string {
	var parts []string
	if len(pr.Threads) > 0 {
		parts = append(parts, "thread")
	}
	if len(pr.Checks) > 0 {
		parts = append(parts, "failing check")
	}
	if len(pr.Comments) > 0 {
		parts = append(parts, "pull request comment")
	}
	switch len(parts) {
	case 0:
		return "item"
	case 1:
		return "every " + parts[0]
	case 2:
		return "every " + parts[0] + " and " + parts[1]
	default:
		return "every " + strings.Join(parts[:len(parts)-1], ", ") + ", and " + parts[len(parts)-1]
	}
}

// openThreads lists every one of the task's threads with the agent's note,
// for a handoff of a round that needs a person as a whole.
func openThreads(t task.Task, res task.Result, owner, repo string) []publish.Open {
	notes := map[string]string{}
	for _, o := range append(append(append([]task.ThreadOutcome{}, res.Threads...), res.FailedChecks...), res.PRComments...) {
		notes[o.ID] = o.Note
	}
	var items []publish.Open
	for _, th := range t.PR.Threads {
		note, ok := notes[th.ID]
		if !ok {
			note = "the agent did not answer this thread"
		}
		items = append(items, openThread(t, th, note, owner, repo))
	}
	for _, c := range t.PR.Checks {
		note, ok := notes[c.ID]
		if !ok {
			note = "the agent did not answer this check"
		}
		items = append(items, openCheck(t, c, note, owner, repo))
	}
	for _, c := range t.PR.Comments {
		note, ok := notes[c.ID]
		switch {
		case c.Truncated:
			note = "the comment exceeded the queue size limit and was truncated, so it needs the owner's review"
		case !ok:
			note = "the agent did not answer this comment"
		}
		items = append(items, openComment(t, c, note, owner, repo))
	}
	return items
}

// collectCheckAnswers maps the round's failing checks (using IDs and names
// from the task, never from the result) to answers, check names, and open
// handoff items. A fix nothing was pushed for, or a check the result doesn't
// answer, needs a person.
func collectCheckAnswers(owner, repo string, t task.Task, res task.Result, p *Published) ([]publish.CheckAnswer, []string, []publish.Open) {
	if len(t.PR.Checks) == 0 {
		return nil, nil, nil
	}
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.FailedChecks {
		outcomes[o.ID] = o
	}
	var needs []publish.Open
	var answers []publish.CheckAnswer
	var names []string
	for _, c := range t.PR.Checks {
		o, ok := outcomes[c.ID]
		verdict := o.Answer()
		switch {
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this check"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this check, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openCheck(t, c, o.Note, owner, repo))
		}
		answers, names = append(answers, publish.CheckAnswer{Name: c.Name, Verdict: verdict, Note: o.Note}), append(names, c.Name)
	}
	return answers, names, needs
}

// collectCommentAnswers maps the round's top-level owner pull request comments
// (using IDs from the task, never from the result) to answers, positive
// non-truncated comment IDs, whether any comment was truncated, and open
// handoff items.
func collectCommentAnswers(owner, repo string, t task.Task, res task.Result, p *Published) ([]publish.CommentAnswer, []int64, bool, []publish.Open) {
	if len(t.PR.Comments) == 0 {
		return nil, nil, false, nil
	}
	outcomes := map[string]task.ThreadOutcome{}
	for _, o := range res.PRComments {
		outcomes[o.ID] = o
	}
	var needs []publish.Open
	var answers []publish.CommentAnswer
	var ids []int64
	hasTruncated := false
	for _, c := range t.PR.Comments {
		o, ok := outcomes[c.ID]
		verdict := o.Answer()
		switch {
		case c.Truncated:
			hasTruncated = true
			verdict, o.Note = task.VerdictNeedsPerson, "the comment exceeded the queue size limit and was truncated, so it needs the owner's review"
		case !ok:
			verdict, o.Note = task.VerdictNeedsPerson, "the agent did not answer this comment"
		case verdict == task.VerdictFixed && p.Commit == "":
			verdict, o.Note = task.VerdictNeedsPerson, "the agent said it fixed this comment, but nothing was pushed"
		}
		if verdict == task.VerdictNeedsPerson {
			needs = append(needs, openComment(t, c, o.Note, owner, repo))
		}
		var u string
		if c.CommentID > 0 {
			u = fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-%d", owner, repo, t.PR.Number, c.CommentID)
			if !c.Truncated {
				ids = append(ids, c.CommentID)
			}
		}
		answers = append(answers, publish.CommentAnswer{CommentID: c.CommentID, URL: u, Verdict: verdict, Note: o.Note, OmitMarker: c.Truncated})
	}
	return answers, ids, hasTruncated, needs
}

func reconcilePostedRoundReply(ctx context.Context, client githubapp.Client, ac app.Config, owner, repo string, t task.Task, commentIDs []int64, checkNames []string, wantComments, wantChecks *bool, p *Published) bool {
	needComments := *wantComments && len(commentIDs) > 0
	needChecks := *wantChecks && len(checkNames) > 0
	if !needComments && !needChecks {
		return true
	}
	pr, err := resolve.Fetch(ctx, client, owner, repo, t.PR.Number, ac.CapLabel)
	if err != nil {
		p.Problems = append(p.Problems, "check answered round replies: "+err.Error())
		return false
	}
	policy := resolve.Policy{
		Owner:         ac.Owner,
		AgentMarker:   publish.AgentMarker,
		CommentMarker: publish.CommentMarker,
		CheckMarker: func(name string) string {
			return publish.CheckMarker(t.PR.HeadSHA, name)
		},
	}
	if needComments && resolve.CommentsAnswered(pr, policy, commentIDs) {
		*wantComments = false
		p.CommentsAnswered = true
	}
	if needChecks && resolve.ChecksAnswered(pr, policy, checkNames) {
		*wantChecks = false
		p.ChecksAnswered = true
	}
	return true
}

func openComment(t task.Task, c task.PRComment, note, owner, repo string) publish.Open {
	url := fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, t.PR.Number)
	loc := "pull request comment"
	if c.CommentID > 0 {
		url = fmt.Sprintf("%s#issuecomment-%d", url, c.CommentID)
		loc = fmt.Sprintf("comment %d", c.CommentID)
	}
	return publish.Open{URL: url, Location: loc, Note: note}
}

// openCheck is a failing check the agent left to the owner, for a handoff,
// linked to the pull request's checks: the link the CI gives is its own.
func openCheck(t task.Task, c task.Check, note, owner, repo string) publish.Open {
	return publish.Open{URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d/checks", owner, repo, t.PR.Number), Location: "the check " + c.Name, Note: note}
}

// openThread is one thread for a handoff, linked by numbers from the task.
func openThread(t task.Task, th task.Thread, note, owner, repo string) publish.Open {
	return publish.Open{
		URL:      fmt.Sprintf("https://github.com/%s/%s/pull/%d#discussion_r%d", owner, repo, t.PR.Number, th.CommentID),
		Location: location(th), Note: note,
	}
}

func location(th task.Thread) string {
	if th.Line > 0 {
		return fmt.Sprintf("%s:%d", th.Path, th.Line)
	}
	return th.Path
}

func dispositionKey(t task.Task, th task.Thread) string {
	id := th.NodeID
	if id == "" {
		id = th.ID
	}
	return fmt.Sprintf("%s:%d", id, t.PR.Round)
}

func tallyThreadDispositions(prPath string, p *Published, items []ReviewDisposition) {
	if len(items) == 0 {
		return
	}
	seen, err := readCountedDispositions(prPath)
	if err != nil {
		p.Problems = append(p.Problems, "read counted dispositions: "+err.Error())
		return
	}
	applyThreadDispositions(seen, items, p)
}

func applyThreadDispositions(seen map[string]bool, items []ReviewDisposition, p *Published) {
	if seen == nil {
		seen = map[string]bool{}
	}
	for _, d := range p.ReviewDispositions {
		seen[d.Key] = true
	}
	for _, item := range items {
		if item.Key == "" || seen[item.Key] {
			continue
		}
		seen[item.Key] = true
		p.ReviewDispositions = append(p.ReviewDispositions, item)
		switch item.Verdict {
		case task.VerdictFixed:
			p.ReviewStats.Accepted++
		case task.VerdictInvalid:
			p.ReviewStats.Rejected++
		default:
			p.ReviewStats.Escalated++
		}
	}
}
