package coderabbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

const (
	// VerifyActivityURL is the CodeRabbit Verify dashboard page linked from pull
	// requests when the CLI emits a run ID without a direct report URL.
	VerifyActivityURL = "https://app.coderabbit.ai/verify/activity"

	verifySupportTimeout = 15 * time.Second
	verifyMaxLineBytes   = 16 * 1024 * 1024
	verifyMaxRawBytes    = 64 * 1024 * 1024
	verifyMaxStderrBytes = 1024 * 1024
)

// VerifyOpts selects how VerifyWith invokes `coderabbit verify`.
type VerifyOpts struct {
	BaseSHA string            // commit passed to --base-commit
	Timeout time.Duration     // optional override; defaults to Runner.Timeout when 0
	Env     []string          // extra environment variables added for this verify run only
	Stream  io.Writer         // optional live raw NDJSON sink flushed per line
	OnEvent func(VerifyEvent) // optional live parsed event callback per NDJSON line
}

// VerifyEvent represents one parsed NDJSON record emitted during a Verify run.
type VerifyEvent struct {
	Type    string // JSON "type": "verify", "complete", "heartbeat", "error", etc.
	Phase   string // JSON "phase" when Type == "verify"
	Status  string // JSON "status" when present
	Message string // human-readable progress or completion message
	RunID   string // locator.runId when present
	Error   string // raw JSON line when Type == "error"
}

// VerifyLocator identifies one hosted CodeRabbit Verify run.
type VerifyLocator struct {
	SchemaVersion  int    `json:"schemaVersion,omitempty"`
	RunID          string `json:"runId,omitempty"`
	OrganizationID string `json:"organizationId,omitempty"`
	RepositoryID   string `json:"repositoryId,omitempty"`
	HeadSHA        string `json:"headSha,omitempty"`
	Source         string `json:"source,omitempty"`
	SnapshotSHA256 string `json:"snapshotSha256,omitempty"`
}

// VerifyBug describes one runtime bug reported by CodeRabbit Verify.
type VerifyBug struct {
	Scenario    string `json:"scenario,omitempty"`
	Severity    string `json:"severity,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Repro       string `json:"repro,omitempty"`
	Evidence    string `json:"evidence,omitempty"`
	Suggestion  string `json:"suggestion,omitempty"`
}

// Fingerprint returns a stable deduplication key for b.
func (b VerifyBug) Fingerprint() string {
	summary := strings.TrimSpace(b.Title)
	if summary == "" {
		summary = strings.TrimSpace(b.Description)
	}
	return normalizeText(b.Scenario) + "#" + normalizeText(summary)
}

// VerifyBlocker describes one sandbox or environment blocker reported by Verify.
type VerifyBlocker struct {
	Scenario string `json:"scenario,omitempty"`
	Title    string `json:"title,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// VerifyComplete is the final outer "complete" event emitted by `coderabbit verify`.
type VerifyComplete struct {
	Command   string `json:"command"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	URL       string `json:"url,omitempty"`
	ReportURL string `json:"reportUrl,omitempty"`
}

// VerifyResult is one parsed `coderabbit verify --agent` run.
type VerifyResult struct {
	Raw              []byte
	ExitCode         int
	InvocationID     string
	RunID            string
	ReportURL        string // validated https://app.coderabbit.ai/... URL, if emitted
	Status           string // normalized payload status: passed, failed, blocked, skipped, error, incomplete
	Summary          string
	ScenariosTotal   int
	ScenariosPassed  int
	ScenariosFailed  int
	ScenariosBlocked int
	Bugs             []VerifyBug
	Blockers         []VerifyBlocker
	Caveats          []string
	Complete         *VerifyComplete
	HasResult        bool
	Errors           []string
	BadLines         int
	ScanErr          error
}

// VerifyWith runs `coderabbit verify --agent --base-commit <BaseSHA> --include-untracked`
// in dir using the scrubbed environment plus opts.Env.
func (r Runner) VerifyWith(ctx context.Context, dir string, opts VerifyOpts) (VerifyResult, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = r.Timeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	args := []string{"verify", "--agent", "--base-commit", opts.BaseSHA, "--include-untracked"}
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = r.env(opts.Env...)
	proc.Group(cmd, 10*time.Second)
	stderr := &limitedBuffer{max: verifyMaxStderrBytes}
	stdout := &verifyStreamSink{stream: opts.Stream, onEvent: opts.OnEvent}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	proc.KillGroup(cmd)
	stdout.finish()

	res := ParseVerify(stdout.raw.Bytes())
	if oerr := stdout.overflowErr(); oerr != nil && res.ScanErr == nil {
		res.ScanErr = oerr
	}
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return res, fmt.Errorf("coderabbit verify: %w", ctx.Err())
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case err != nil:
		return res, fmt.Errorf("start coderabbit verify: %w", err)
	}
	if stderr.Len() > 0 && res.Complete == nil {
		res.Errors = append(res.Errors, "stderr: "+stderr.String())
	}
	res.finalize()
	return res, nil
}

// VerifySupported reports whether the installed CodeRabbit CLI supports
// `coderabbit verify --agent --base-commit` by inspecting `verify --help`
// offline without spending hosted Verify credits.
func (r Runner) VerifySupported(ctx context.Context) (bool, string, error) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = verifySupportTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, "verify", "--help")
	cmd.Env = r.env()
	proc.Group(cmd, 10*time.Second)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	proc.KillGroup(cmd)
	text := out.String()
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return false, "", fmt.Errorf("coderabbit verify --help: %w", ctx.Err())
	case errors.As(err, &exitErr):
		return false, "installed coderabbit CLI does not support `verify` (requires 0.9.7+)", nil
	case err != nil:
		return false, "", fmt.Errorf("coderabbit verify --help: %w", err)
	}
	if !strings.Contains(text, "--agent") || !strings.Contains(text, "--base-commit") {
		return false, "installed coderabbit CLI `verify` lacks --agent or --base-commit flags (requires 0.9.7+)", nil
	}
	return true, "", nil
}

// ValidateVerifyURL returns raw unchanged if it is a plain HTTPS URL on
// app.coderabbit.ai with no userinfo, port, or control characters, or "".
func ValidateVerifyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Host, "app.coderabbit.ai") {
		return ""
	}
	return s
}

// ParseVerify reads an NDJSON stream emitted by `coderabbit verify --agent`.
// Unknown event types and unknown fields inside verify results or scenarios
// are ignored so future CLI versions do not break parsing.
func ParseVerify(raw []byte) VerifyResult {
	res := VerifyResult{Raw: raw}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), verifyMaxLineBytes)
	for sc.Scan() {
		parseVerifyLine(bytes.TrimSpace(sc.Bytes()), &res)
	}
	res.ScanErr = sc.Err()
	res.finalize()
	return res
}

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if !b.truncated && b.max > 0 {
		rem := b.max - b.buf.Len()
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			if rem > 0 {
				b.buf.Write(p[:rem])
			}
			b.truncated = true
		}
	}
	return n, nil
}

func (b *limitedBuffer) Len() int { return b.buf.Len() }

func (b *limitedBuffer) String() string {
	s := strings.TrimSpace(b.buf.String())
	if b.truncated {
		if s == "" {
			return "...(truncated)"
		}
		return s + " ...(truncated)"
	}
	return s
}

type verifyStreamSink struct {
	raw         bytes.Buffer
	pending     []byte
	stream      io.Writer
	onEvent     func(VerifyEvent)
	maxRaw      int // defaults to verifyMaxRawBytes when <= 0
	maxLine     int // defaults to verifyMaxLineBytes when <= 0
	rawTooLong  bool
	lineTooLong bool
	dropLine    bool
}

func (s *verifyStreamSink) rawLimit() int {
	if s.maxRaw > 0 {
		return s.maxRaw
	}
	return verifyMaxRawBytes
}

func (s *verifyStreamSink) lineLimit() int {
	if s.maxLine > 0 {
		return s.maxLine
	}
	return verifyMaxLineBytes
}

func (s *verifyStreamSink) overflowErr() error {
	switch {
	case s.lineTooLong:
		return fmt.Errorf("verify stream line exceeded %d bytes", s.lineLimit())
	case s.rawTooLong:
		return fmt.Errorf("verify stream exceeded %d bytes", s.rawLimit())
	default:
		return nil
	}
}

func (s *verifyStreamSink) Write(p []byte) (int, error) {
	n := len(p)
	if !s.rawTooLong {
		rem := s.rawLimit() - s.raw.Len()
		if len(p) <= rem {
			s.raw.Write(p)
		} else {
			if rem > 0 {
				s.raw.Write(p[:rem])
			}
			s.rawTooLong = true
		}
	}
	if s.stream == nil && s.onEvent == nil {
		return n, nil
	}
	limit := s.lineLimit()
	for len(p) > 0 {
		idx := bytes.IndexByte(p, '\n')
		if s.dropLine {
			if idx < 0 {
				return n, nil
			}
			s.dropLine = false
			p = p[idx+1:]
			continue
		}
		var seg []byte
		hasNL := idx >= 0
		if hasNL {
			seg = p[:idx+1]
			p = p[idx+1:]
		} else {
			seg = p
			p = nil
		}
		if len(s.pending)+len(seg) > limit {
			s.lineTooLong = true
			s.pending = nil
			if !hasNL {
				s.dropLine = true
			}
			continue
		}
		if hasNL {
			if len(s.pending) == 0 {
				s.emitLine(seg)
			} else {
				s.pending = append(s.pending, seg...)
				s.emitLine(s.pending)
				s.pending = s.pending[:0]
			}
		} else {
			s.pending = append(s.pending, seg...)
		}
	}
	return n, nil
}

func (s *verifyStreamSink) finish() {
	if len(s.pending) > 0 && !s.dropLine {
		s.emitLine(s.pending)
	}
	s.pending = nil
}

func (s *verifyStreamSink) emitLine(line []byte) {
	if s.stream != nil && !s.rawTooLong {
		_, _ = s.stream.Write(line)
		if f, ok := s.stream.(flusher); ok {
			_ = f.Flush()
		}
	}
	if s.onEvent != nil {
		var scratch VerifyResult
		if ev, ok := parseVerifyLine(bytes.TrimSpace(line), &scratch); ok {
			s.onEvent(ev)
		}
	}
}

type rawVerifyEvent struct {
	Type         string            `json:"type"`
	Phase        string            `json:"phase"`
	Message      string            `json:"message"`
	InvocationID string            `json:"invocationId"`
	URL          string            `json:"url"`
	ReportURL    string            `json:"reportUrl"`
	Locator      *VerifyLocator    `json:"locator"`
	Result       *rawVerifyPayload `json:"result"`
}

type rawVerifyPayload struct {
	SchemaVersion int               `json:"schemaVersion"`
	Locator       *VerifyLocator    `json:"locator"`
	Status        string            `json:"status"`
	Summary       string            `json:"summary"`
	URL           string            `json:"url"`
	ReportURL     string            `json:"reportUrl"`
	DashboardURL  string            `json:"dashboardUrl"`
	Scenarios     []json.RawMessage `json:"scenarios"`
	Bugs          []rawVerifyBug    `json:"bugs"`
	Blockers      []rawVerifyBlock  `json:"blockers"`
	Caveats       []string          `json:"caveats"`
}

type rawVerifyScenario struct {
	Name        string           `json:"name"`
	Title       string           `json:"title"`
	Status      string           `json:"status"`
	Outcome     string           `json:"outcome"`
	Summary     string           `json:"summary"`
	Description string           `json:"description"`
	Details     string           `json:"details"`
	Error       string           `json:"error"`
	Message     string           `json:"message"`
	Repro       string           `json:"repro"`
	Steps       string           `json:"steps"`
	Evidence    string           `json:"evidence"`
	Suggestion  string           `json:"suggestion"`
	Bugs        []rawVerifyBug   `json:"bugs"`
	Blockers    []rawVerifyBlock `json:"blockers"`
}

type rawVerifyBug struct {
	Scenario     string `json:"scenario"`
	Severity     string `json:"severity"`
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	Description  string `json:"description"`
	Details      string `json:"details"`
	Message      string `json:"message"`
	Repro        string `json:"repro"`
	Steps        string `json:"steps"`
	Evidence     string `json:"evidence"`
	Logs         string `json:"logs"`
	Suggestion   string `json:"suggestion"`
	SuggestedFix string `json:"suggestedFix"`
}

type rawVerifyBlock struct {
	Scenario string `json:"scenario"`
	Title    string `json:"title"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	Details  string `json:"details"`
}

func parseVerifyLine(line []byte, res *VerifyResult) (VerifyEvent, bool) {
	if len(line) == 0 {
		return VerifyEvent{}, false
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		res.BadLines++
		return VerifyEvent{}, false
	}
	ev := VerifyEvent{Type: head.Type}
	switch head.Type {
	case "verify":
		var ve rawVerifyEvent
		if json.Unmarshal(line, &ve) != nil {
			res.BadLines++
			return VerifyEvent{}, false
		}
		ev.Phase = ve.Phase
		ev.Message = ve.Message
		if ve.InvocationID != "" {
			res.InvocationID = ve.InvocationID
		}
		if ve.Locator != nil && ve.Locator.RunID != "" {
			res.RunID = ve.Locator.RunID
			ev.RunID = ve.Locator.RunID
		}
		res.setReportURL(ve.ReportURL, ve.URL)
		if ve.Result != nil {
			res.applyPayload(ve.Result)
			ev.Status = res.Status
			if ev.RunID == "" {
				ev.RunID = res.RunID
			}
		}
	case "complete":
		var c VerifyComplete
		if json.Unmarshal(line, &c) != nil {
			res.BadLines++
			return VerifyEvent{}, false
		}
		res.Complete = &c
		res.setReportURL(c.ReportURL, c.URL)
		ev.Status = c.Status
		ev.Message = c.Message
	case "error":
		msg := string(line)
		res.Errors = append(res.Errors, msg)
		ev.Error = msg
	}
	return ev, true
}

func (r *VerifyResult) setReportURL(candidates ...string) {
	if r.ReportURL != "" {
		return
	}
	for _, c := range candidates {
		if valid := ValidateVerifyURL(c); valid != "" {
			r.ReportURL = valid
			return
		}
	}
}

func (r *VerifyResult) applyPayload(p *rawVerifyPayload) {
	r.HasResult = true
	if p.Locator != nil && p.Locator.RunID != "" {
		r.RunID = p.Locator.RunID
	}
	r.setReportURL(p.ReportURL, p.DashboardURL, p.URL)
	if st := normalizeVerifyStatus(p.Status); st != "" {
		r.Status = st
	}
	if s := strings.TrimSpace(p.Summary); s != "" {
		r.Summary = s
	}
	for _, c := range p.Caveats {
		if s := strings.TrimSpace(c); s != "" {
			r.Caveats = append(r.Caveats, s)
		}
	}
	for _, b := range p.Bugs {
		r.Bugs = append(r.Bugs, b.toBug(""))
	}
	for _, bl := range p.Blockers {
		r.Blockers = append(r.Blockers, bl.toBlocker(""))
	}
	for _, rawSc := range p.Scenarios {
		r.parseScenario(rawSc)
	}
}

func (r *VerifyResult) parseScenario(raw json.RawMessage) {
	r.ScenariosTotal++
	var sc rawVerifyScenario
	if json.Unmarshal(raw, &sc) != nil {
		r.ScenariosBlocked++
		r.Blockers = append(r.Blockers, VerifyBlocker{Reason: truncate(strings.TrimSpace(string(raw)), 300)})
		return
	}
	name := firstNonEmpty(sc.Name, sc.Title)
	st := normalizeVerifyStatus(firstNonEmpty(sc.Status, sc.Outcome))
	for _, b := range sc.Bugs {
		r.Bugs = append(r.Bugs, b.toBug(name))
	}
	for _, bl := range sc.Blockers {
		r.Blockers = append(r.Blockers, bl.toBlocker(name))
	}
	switch {
	case st == "passed":
		r.ScenariosPassed++
	case st == "blocked":
		r.ScenariosBlocked++
		if len(sc.Blockers) == 0 {
			reason := firstNonEmpty(sc.Error, sc.Message, sc.Details, sc.Summary, sc.Description, truncate(strings.TrimSpace(string(raw)), 300))
			r.Blockers = append(r.Blockers, VerifyBlocker{Scenario: name, Title: name, Reason: reason})
		}
	case st == "failed":
		if len(sc.Bugs) == 0 && len(sc.Blockers) > 0 {
			r.ScenariosBlocked++
			return
		}
		r.ScenariosFailed++
		if len(sc.Bugs) == 0 {
			desc := firstNonEmpty(sc.Description, sc.Details, sc.Error, sc.Message, sc.Summary, truncate(strings.TrimSpace(string(raw)), 300))
			r.Bugs = append(r.Bugs, VerifyBug{
				Scenario:    name,
				Title:       firstNonEmpty(sc.Summary, sc.Title, sc.Name),
				Description: desc,
				Repro:       firstNonEmpty(sc.Repro, sc.Steps),
				Evidence:    strings.TrimSpace(sc.Evidence),
				Suggestion:  strings.TrimSpace(sc.Suggestion),
			})
		}
	case len(sc.Bugs) > 0:
		r.ScenariosFailed++
	case len(sc.Blockers) > 0:
		r.ScenariosBlocked++
	default:
		r.ScenariosBlocked++
		rawStatus := firstNonEmpty(sc.Status, sc.Outcome)
		detail := firstNonEmpty(sc.Error, sc.Message, sc.Details, sc.Summary, sc.Description)
		var reason string
		switch {
		case rawStatus != "" && detail != "":
			reason = fmt.Sprintf("scenario status %q: %s", rawStatus, detail)
		case rawStatus != "":
			reason = fmt.Sprintf("scenario status %q", rawStatus)
		case detail != "":
			reason = "unclassified scenario outcome: " + detail
		default:
			reason = "unclassified scenario outcome: " + truncate(strings.TrimSpace(string(raw)), 300)
		}
		r.Blockers = append(r.Blockers, VerifyBlocker{Scenario: name, Title: name, Reason: reason})
	}
}

func (r *VerifyResult) finalize() {
	if !r.HasResult && r.Status == "" && r.Complete != nil {
		r.Status = normalizeVerifyStatus(r.Complete.Status)
	}
	if r.Status == "failed" || r.ExitCode == 2 {
		if len(r.Bugs) == 0 && len(r.Blockers) == 0 {
			if msg := firstNonEmpty(r.Summary, completeMessage(r.Complete)); msg != "" {
				r.Bugs = append(r.Bugs, VerifyBug{Title: truncate(msg, 200), Description: msg})
			}
		}
	}
	if r.Status == "blocked" && len(r.Blockers) == 0 {
		msg := firstNonEmpty(r.Summary, strings.Join(r.Caveats, "; "), completeMessage(r.Complete))
		if msg != "" {
			r.Blockers = append(r.Blockers, VerifyBlocker{Reason: msg})
		}
	}
}

func completeMessage(c *VerifyComplete) string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.Message)
}

func (b rawVerifyBug) toBug(scenario string) VerifyBug {
	return VerifyBug{
		Scenario:    firstNonEmpty(b.Scenario, scenario),
		Severity:    normalize(b.Severity),
		Title:       firstNonEmpty(b.Title, b.Summary),
		Description: firstNonEmpty(b.Description, b.Details, b.Message),
		Repro:       firstNonEmpty(b.Repro, b.Steps),
		Evidence:    firstNonEmpty(b.Evidence, b.Logs),
		Suggestion:  firstNonEmpty(b.Suggestion, b.SuggestedFix),
	}
}

func (b rawVerifyBlock) toBlocker(scenario string) VerifyBlocker {
	return VerifyBlocker{
		Scenario: firstNonEmpty(b.Scenario, scenario),
		Title:    strings.TrimSpace(b.Title),
		Reason:   firstNonEmpty(b.Reason, b.Message, b.Details),
	}
}

func normalizeVerifyStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "passed", "pass", "ok", "success", "completed", "verify_completed":
		return "passed"
	case "failed", "fail", "failures", "bug", "bugs_found":
		return "failed"
	case "blocked", "blocker", "env_blocked":
		return "blocked"
	case "skipped", "skip":
		return "skipped"
	case "incomplete":
		return "incomplete"
	case "error":
		return "error"
	default:
		return strings.ToLower(strings.TrimSpace(s))
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func isTerminalVerifyStatus(s string) bool {
	switch normalizeVerifyStatus(s) {
	case "passed", "failed", "blocked":
		return true
	default:
		return false
	}
}

func (r VerifyResult) effectiveStatus() string {
	if s := normalizeVerifyStatus(r.Status); s != "" {
		return s
	}
	if !r.HasResult && r.Complete != nil {
		return normalizeVerifyStatus(r.Complete.Status)
	}
	return ""
}

// Skipped reports whether Verify exited cleanly with no selected changes to test.
func (r VerifyResult) Skipped() bool {
	return r.Incomplete() == "" && r.ExitCode == 0 && r.Complete != nil && normalizeVerifyStatus(r.Complete.Status) == "skipped"
}

// Passed reports whether Verify completed cleanly with zero bugs and zero blockers.
func (r VerifyResult) Passed() bool {
	return r.Incomplete() == "" && !r.Skipped() && r.effectiveStatus() == "passed" &&
		normalizeVerifyStatus(r.Complete.Status) == "passed" &&
		len(r.Bugs) == 0 && len(r.Blockers) == 0 && r.ExitCode == 0
}

// Blocked reports whether Verify completed with sandbox or environment blockers
// and no actionable runtime bugs.
func (r VerifyResult) Blocked() bool {
	return r.Incomplete() == "" && len(r.Bugs) == 0 &&
		(len(r.Blockers) > 0 || r.effectiveStatus() == "blocked" || (r.Complete != nil && normalizeVerifyStatus(r.Complete.Status) == "blocked"))
}

// HasBugs reports whether Verify reported at least one runtime bug.
func (r VerifyResult) HasBugs() bool {
	return len(r.Bugs) > 0
}

// RateLimited reports whether the CLI refused the Verify run due to rate limits.
func (r VerifyResult) RateLimited() (time.Duration, bool) {
	return rateLimitedFromErrors(r.Errors)
}

// Incomplete explains why the Verify stream cannot be trusted as a completed
// pass or bug/blocker report, or returns "".
func (r VerifyResult) Incomplete() string {
	completeStatus := ""
	if r.Complete != nil {
		completeStatus = normalizeVerifyStatus(r.Complete.Status)
	}
	resultStatus := normalizeVerifyStatus(r.Status)
	switch {
	case r.ScanErr != nil:
		return "verify stream unreadable: " + r.ScanErr.Error()
	case r.BadLines > 0:
		return fmt.Sprintf("verify stream had %d unreadable lines", r.BadLines)
	case len(r.Errors) > 0:
		return "verify reported an error: " + truncate(r.Errors[0], 300)
	case r.Complete == nil:
		return fmt.Sprintf("verify ended without a complete event (exit %d)", r.ExitCode)
	case r.Complete.Command != "" && r.Complete.Command != "verify":
		return fmt.Sprintf("verify complete event had command %q", r.Complete.Command)
	case completeStatus == "skipped" && r.ExitCode == 0:
		if r.HasResult && resultStatus != "" && resultStatus != "skipped" {
			return fmt.Sprintf("verify result status %q disagrees with skipped complete event", r.Status)
		}
		return ""
	case r.ExitCode != 0 && r.ExitCode != 2:
		if msg := firstNonEmpty(r.Summary, r.Complete.Message); msg != "" {
			return fmt.Sprintf("coderabbit verify exited %d: %s", r.ExitCode, truncate(msg, 300))
		}
		return fmt.Sprintf("coderabbit verify exited %d", r.ExitCode)
	case completeStatus == "incomplete" || completeStatus == "error":
		return fmt.Sprintf("verify status %q: %s", r.Complete.Status, truncate(firstNonEmpty(r.Summary, r.Complete.Message), 300))
	case resultStatus == "incomplete" || resultStatus == "error":
		return fmt.Sprintf("verify result status %q: %s", r.Status, truncate(firstNonEmpty(r.Summary, r.Complete.Message), 300))
	case r.ExitCode == 2 && len(r.Bugs) == 0 && len(r.Blockers) == 0:
		return "verify exited 2 without reporting bugs or blockers"
	case r.ExitCode == 0 && !r.HasResult && completeStatus != "passed":
		return fmt.Sprintf("verify status %q without result payload", r.Complete.Status)
	case !isTerminalVerifyStatus(completeStatus):
		return fmt.Sprintf("verify status %q is not a terminal outcome", r.Complete.Status)
	case (r.HasResult || resultStatus != "") && !isTerminalVerifyStatus(resultStatus):
		return fmt.Sprintf("verify result status %q is not a terminal outcome", r.Status)
	case (resultStatus == "failed" || completeStatus == "failed") && len(r.Bugs) == 0 && len(r.Blockers) == 0:
		return "verify reported failure without bugs or blockers"
	}
	return ""
}

// ErrorKind classifies an incomplete or errored Verify run into a coarse
// soft-degrade category ("rate_limit", "out_of_credits", "unconfigured",
// "timeout", or "incomplete"), or "" when the run completed cleanly.
func (r VerifyResult) ErrorKind() string {
	if _, ok := r.RateLimited(); ok {
		return "rate_limit"
	}
	why := r.Incomplete()
	if why == "" {
		return ""
	}
	joined := strings.ToLower(strings.Join(append(append([]string{why, r.Summary, completeMessage(r.Complete)}, r.Errors...), r.Caveats...), " "))
	switch {
	case strings.Contains(joined, "rate_limit") || strings.Contains(joined, "rate limit"):
		return "rate_limit"
	case isOutOfCreditsError(joined):
		return "out_of_credits"
	case strings.Contains(joined, "not configured") || strings.Contains(joined, "unconfigured") || strings.Contains(joined, "not enabled") || strings.Contains(joined, "no verify environment"):
		return "unconfigured"
	case strings.Contains(joined, "timeout") || strings.Contains(joined, "timed out") || strings.Contains(joined, "deadline"):
		return "timeout"
	default:
		return "incomplete"
	}
}

func isOutOfCreditsError(s string) bool {
	for _, phrase := range []string{
		"out of credit",
		"out_of_credits",
		"insufficient credit",
		"insufficient verify credit",
		"credit limit",
		"no credits",
		"no verify credits",
		"credits exhausted",
		"credit exhausted",
		"quota",
		"billing limit",
	} {
		if strings.Contains(s, phrase) {
			return true
		}
	}
	return false
}
