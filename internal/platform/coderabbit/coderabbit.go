// Package coderabbit runs the CodeRabbit CLI in agent mode and reads its
// NDJSON stream. A review is trusted only when it completed in full: an exit
// code of 1, an error event, a skipped review or unreviewed files all mean
// the review says nothing about the change.
package coderabbit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// Runner starts one review.
type Runner struct {
	Bin     string // usually "coderabbit"
	Timeout time.Duration
	Env     []string // added to a scrubbed environment
}

// Finding is one "finding" event.
type Finding struct {
	Severity            string `json:"severity"`
	FileName            string `json:"fileName"`
	Title               string `json:"title"`
	Comment             string `json:"comment"`
	CodegenInstructions string `json:"codegenInstructions"`
	StartLine           int    `json:"startLine"`
	EndLine             int    `json:"endLine"`
}

// Complete is the final "complete" event.
type Complete struct {
	Status              string `json:"status"`
	Outcome             string `json:"outcome"`
	Message             string `json:"message"`
	Findings            int    `json:"findings"`
	UnreviewedFileCount int    `json:"unreviewedFileCount"`
	Reused              bool   `json:"reused"`
}

// Result is one parsed review.
type Result struct {
	Raw         []byte
	ExitCode    int
	Complete    *Complete
	Findings    []Finding
	Errors      []string // raw "error" events
	BadLines    int      // lines that were not JSON
	BadFindings int      // "finding" events that did not decode
	ScanErr     error    // the stream could not be read to the end
}

func (r Runner) env(extra ...string) []string {
	// Default NODE_USE_SYSTEM_CA=1 first so the CLI's Bun/Node runtime trusts
	// the system's root certificate store (such as macOS's System.keychain
	// behind an enterprise TLS proxy) without requiring an exported PEM file,
	// while still letting the environment, r.Env or extra override it.
	env := append([]string{"NODE_USE_SYSTEM_CA=1"}, proc.CleanEnv(r.Env...)...)
	return append(env, extra...)
}

// Event represents one parsed NDJSON record emitted during a CodeRabbit run.
type Event struct {
	Type    string   // JSON "type": "finding", "complete", "error", etc.
	Finding *Finding // populated when Type == "finding" and valid
	Error   string   // populated when Type == "error"
}

// ReviewOpts selects how ReviewWith invokes the CodeRabbit CLI.
type ReviewOpts struct {
	BaseSHA string      // commit passed to --base-commit
	Deep    bool        // pass --deep for full pull-request policy review
	Env     []string    // extra environment variables added for this review only
	Stream  io.Writer   // optional live raw NDJSON sink flushed per line
	OnEvent func(Event) // optional live parsed event callback per NDJSON line
}

// Review runs `coderabbit review --deep --fresh --agent` against baseSHA,
// ordering --deep immediately before --fresh so --deep [focus] never consumes
// a positional token, and including untracked files so new files are reviewed too.
// extraEnv is added to r.Env for this review only, such as the trusted git
// directory of the checkout.
func (r Runner) Review(ctx context.Context, dir, baseSHA string, extraEnv ...string) (Result, error) {
	return r.ReviewWith(ctx, dir, ReviewOpts{BaseSHA: baseSHA, Deep: true, Env: extraEnv})
}

// ReviewWith runs `coderabbit review` against opts.BaseSHA, always passing
// --fresh and passing --deep when opts.Deep is set, keeping --deep immediately
// before --fresh so --deep [focus] never consumes a positional token.
func (r Runner) ReviewWith(ctx context.Context, dir string, opts ReviewOpts) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	args := []string{"review"}
	if opts.Deep {
		args = append(args, "--deep")
	}
	args = append(args, "--fresh", "--agent", "--base-commit", opts.BaseSHA, "--include-untracked")
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = r.env(opts.Env...)
	proc.Group(cmd, 10*time.Second)
	var stderr bytes.Buffer
	stdout := &streamSink{stream: opts.Stream, onEvent: opts.OnEvent}
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	err := cmd.Run()
	proc.KillGroup(cmd)
	stdout.finish()

	res := Parse(stdout.raw.Bytes())
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	case err != nil:
		return res, fmt.Errorf("start coderabbit: %w", err)
	}
	if stderr.Len() > 0 && res.Complete == nil {
		res.Errors = append(res.Errors, "stderr: "+strings.TrimSpace(stderr.String()))
	}
	return res, nil
}

// SignedIn reports whether the CLI is signed in to CodeRabbit, as its auth
// status says in agent mode. It reads that one field: the rest names the
// account, which nothing here needs. A status that doesn't say is an error,
// as is one that can't be had. ctx bounds it.
func (r Runner) SignedIn(ctx context.Context) (bool, error) {
	cmd := exec.CommandContext(ctx, r.Bin, "auth", "status", "--agent")
	cmd.Env = r.env()
	proc.Group(cmd, 10*time.Second)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	err := cmd.Run()
	proc.KillGroup(cmd)
	for _, line := range bytes.Split(stdout.Bytes(), []byte("\n")) {
		var status struct {
			Authenticated *bool `json:"authenticated"`
		}
		if json.Unmarshal(bytes.TrimSpace(line), &status) == nil && status.Authenticated != nil {
			return *status.Authenticated, nil
		}
	}
	if err != nil {
		return false, fmt.Errorf("coderabbit auth status: %w", err)
	}
	return false, errors.New("coderabbit auth status didn't say whether it is signed in")
}

// Parse reads an NDJSON review stream. Unknown event types are ignored, so
// newer CLI versions that add events do not break the worker.
func Parse(raw []byte) Result {
	res := Result{Raw: raw}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		parseLine(bytes.TrimSpace(sc.Bytes()), &res)
	}
	res.ScanErr = sc.Err()
	return res
}

type flusher interface {
	Flush() error
}

type streamSink struct {
	raw     bytes.Buffer
	pending []byte
	stream  io.Writer
	onEvent func(Event)
}

func (s *streamSink) Write(p []byte) (int, error) {
	s.raw.Write(p)
	if s.stream == nil && s.onEvent == nil {
		return len(p), nil
	}
	s.pending = append(s.pending, p...)
	for {
		idx := bytes.IndexByte(s.pending, '\n')
		if idx < 0 {
			break
		}
		line := s.pending[:idx+1]
		s.pending = s.pending[idx+1:]
		s.emitLine(line)
	}
	return len(p), nil
}

func (s *streamSink) finish() {
	if len(s.pending) > 0 {
		s.emitLine(s.pending)
		s.pending = nil
	}
}

func (s *streamSink) emitLine(line []byte) {
	if s.stream != nil {
		_, _ = s.stream.Write(line)
		if f, ok := s.stream.(flusher); ok {
			_ = f.Flush()
		}
	}
	if s.onEvent != nil {
		var scratch Result
		if ev, ok := parseLine(bytes.TrimSpace(line), &scratch); ok {
			s.onEvent(ev)
		}
	}
}

func parseLine(line []byte, res *Result) (Event, bool) {
	if len(line) == 0 {
		return Event{}, false
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		res.BadLines++
		return Event{}, false
	}
	ev := Event{Type: head.Type}
	switch head.Type {
	case "finding":
		var f Finding
		if json.Unmarshal(line, &f) != nil {
			res.BadFindings++
			return Event{}, false
		}
		res.Findings = append(res.Findings, f)
		ev.Finding = &f
	case "complete":
		var c Complete
		if json.Unmarshal(line, &c) != nil {
			res.BadLines++
			return Event{}, false
		}
		res.Complete = &c
	case "error":
		msg := string(line)
		res.Errors = append(res.Errors, msg)
		ev.Error = msg
	}
	return ev, true
}

// Incomplete explains why the review cannot be trusted, or returns "". It
// fails closed: anything the parser had to drop could have been a blocking
// finding, so the review doesn't count.
func (r Result) Incomplete() string {
	switch {
	case r.ScanErr != nil:
		return "review stream unreadable: " + r.ScanErr.Error()
	case r.BadLines > 0 || r.BadFindings > 0:
		return fmt.Sprintf("review stream had %d unreadable lines and %d unreadable findings", r.BadLines, r.BadFindings)
	case len(r.Errors) > 0:
		return "review reported an error: " + truncate(r.Errors[0], 300)
	case r.Complete == nil:
		return fmt.Sprintf("review ended without a complete event (exit %d)", r.ExitCode)
	case r.ExitCode != 0:
		return fmt.Sprintf("coderabbit exited %d", r.ExitCode)
	case r.Complete.Status != "review_completed":
		return fmt.Sprintf("review status %q: %s", r.Complete.Status, r.Complete.Message)
	case r.Complete.Outcome == "failed":
		return "review outcome failed"
	case r.Complete.UnreviewedFileCount > 0:
		return fmt.Sprintf("%d files were not reviewed", r.Complete.UnreviewedFileCount)
	case r.Complete.Findings != len(r.Findings):
		return fmt.Sprintf("the review reported %d findings but %d arrived", r.Complete.Findings, len(r.Findings))
	}
	return ""
}

// RateLimited reports whether the CLI refused the review because the
// account had used its reviews for now, and how long it says to wait. Only
// an error event that says so in its own fields counts: errorType
// rate_limit, marked recoverable, with a wait it states. A refused review
// isn't one CodeRabbit counted.
func (r Result) RateLimited() (time.Duration, bool) {
	return rateLimitedFromErrors(r.Errors)
}

func rateLimitedFromErrors(errs []string) (time.Duration, bool) {
	for _, raw := range errs {
		var e struct {
			ErrorType   string `json:"errorType"`
			Recoverable bool   `json:"recoverable"`
			WaitTime    string `json:"waitTime"`
			Metadata    struct {
				WaitTime string `json:"waitTime"`
			} `json:"metadata"`
		}
		if json.Unmarshal([]byte(raw), &e) != nil || e.ErrorType != "rate_limit" || !e.Recoverable {
			continue
		}
		wait := e.Metadata.WaitTime
		if wait == "" {
			wait = e.WaitTime
		}
		if d, ok := parseWait(wait); ok {
			return d, true
		}
	}
	return 0, false
}

// TransientError reports whether the CLI stopped on a recoverable transient
// connection error rather than a permanent failure, rate limit, or completed
// review. Only JSON error events with errorType "connection" and recoverable
// true qualify; any other structured error event disqualifies the result, while
// trailing "stderr: " lines appended by ReviewWith alongside a qualifying event
// are tolerated.
func (r Result) TransientError() bool {
	if r.Complete != nil || r.ScanErr != nil {
		return false
	}
	return transientErrorFromErrors(r.Errors)
}

func transientErrorFromErrors(errs []string) bool {
	found := false
	for _, raw := range errs {
		if strings.HasPrefix(raw, "stderr: ") {
			continue
		}
		var e struct {
			ErrorType   string `json:"errorType"`
			Recoverable bool   `json:"recoverable"`
		}
		if json.Unmarshal([]byte(raw), &e) != nil || e.ErrorType != "connection" || !e.Recoverable {
			return false
		}
		found = true
	}
	return found
}

var waitPart = regexp.MustCompile(`(\d+)\s*(hour|minute|second)s?\b`)

// parseWait reads a wait as the CLI writes it, such as "8 seconds", "14
// minutes and 29 seconds" or "1 hour".
func parseWait(s string) (time.Duration, bool) {
	var d time.Duration
	for _, m := range waitPart.FindAllStringSubmatch(strings.ToLower(s), -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 24*60*60 {
			return 0, false
		}
		switch m[2] {
		case "hour":
			d += time.Duration(n) * time.Hour
		case "minute":
			d += time.Duration(n) * time.Minute
		default:
			d += time.Duration(n) * time.Second
		}
	}
	return d, d > 0
}

// knownSeverities are the severities CodeRabbit and adversarial review document.
var knownSeverities = map[string]bool{"critical": true, "major": true, "minor": true, "nitpick": true, "trivial": true, "info": true, "none": true}

// NormalizedSeverity returns f's trimmed, lowercase severity.
func (f Finding) NormalizedSeverity() string {
	return normalize(f.Severity)
}

// IsCritical reports whether f has normalized severity "critical".
func (f Finding) IsCritical() bool {
	return normalize(f.Severity) == "critical"
}

// IsUnknownSeverity reports whether f's normalized severity is outside the
// severities CodeRabbit documents.
func (f Finding) IsUnknownSeverity() bool {
	return !knownSeverities[normalize(f.Severity)]
}

// IsBlocking reports whether f's severity blocks the change under blocks, or
// is a severity CodeRabbit doesn't document.
func (f Finding) IsBlocking(blocks func(severity string) bool) bool {
	sev := normalize(f.Severity)
	return blocks(sev) || !knownSeverities[sev]
}

// IsMinor reports whether f has normalized severity "minor".
func (f Finding) IsMinor() bool {
	return normalize(f.Severity) == "minor"
}

// IsQuestion reports whether f is a speculative verification probe whose first
// non-empty title or comment line begins with "Question:". Critical and
// unknown-severity findings never qualify so safety blocks cannot be
// downgraded by phrasing.
func (f Finding) IsQuestion() bool {
	if f.IsCritical() || f.IsUnknownSeverity() {
		return false
	}
	return hasQuestionPrefix(f.Title) || hasQuestionPrefix(f.Comment)
}

func hasQuestionPrefix(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		return strings.HasPrefix(strings.ToLower(trimmed), "question:")
	}
	return false
}

// NormalizedPath normalizes a repository-relative slash path, returning "" for
// empty, current-directory, rooted, or parent-escaping paths.
func NormalizedPath(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	if s == "" {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return ""
	}
	return cleaned
}

// Fingerprint returns a stable key for f across review iterations, combining
// its normalized slash path, 25-line band, and normalized title or summary.
func (f Finding) Fingerprint() string {
	rawFile := strings.TrimSpace(strings.ReplaceAll(f.FileName, "\\", "/"))
	rawFile = strings.TrimPrefix(rawFile, "./")
	file := ""
	if rawFile != "" {
		file = path.Clean(rawFile)
	}
	band := 0
	if f.StartLine > 0 {
		band = (f.StartLine-1)/25 + 1
	}
	summary := strings.TrimSpace(f.Title)
	if summary == "" {
		summary = strings.TrimSpace(f.Comment)
	}
	if summary == "" {
		summary = strings.TrimSpace(f.CodegenInstructions)
	}
	return fmt.Sprintf("%s#%d#%s", file, band, normalizeText(summary))
}

// FingerprintID returns the hex-encoded SHA-256 digest of f.Fingerprint()
// prefixed with "sha256:".
func (f Finding) FingerprintID() string {
	sum := sha256.Sum256([]byte(f.Fingerprint()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func normalizeText(s string) string {
	var b strings.Builder
	space := false
	count := 0
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
				count++
			}
			b.WriteRune(r)
			space = false
			count++
			if count >= 120 {
				break
			}
			continue
		}
		space = true
	}
	return b.String()
}

// Blocking returns the findings whose severity blocks the change. A severity
// CodeRabbit doesn't document blocks too, so a renamed level can't slip by.
func (r Result) Blocking(blocks func(severity string) bool) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.IsBlocking(blocks) {
			out = append(out, f)
		}
	}
	return out
}

// Minor returns the findings whose normalized severity is "minor".
func (r Result) Minor() []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.IsMinor() {
			out = append(out, f)
		}
	}
	return out
}

// BySeverity counts findings per severity.
func (r Result) BySeverity() map[string]int {
	m := map[string]int{}
	for _, f := range r.Findings {
		m[normalize(f.Severity)]++
	}
	return m
}

// normalize makes "Major", " major" and "MAJOR" the same severity.
func normalize(severity string) string { return strings.ToLower(strings.TrimSpace(severity)) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
