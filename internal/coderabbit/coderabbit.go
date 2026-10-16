// Package coderabbit runs the CodeRabbit CLI in agent mode and reads its
// NDJSON stream. A review is trusted only when it completed in full: an exit
// code of 1, an error event, a skipped review or unreviewed files all mean
// the review says nothing about the change.
package coderabbit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/proc"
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

// Review runs `coderabbit review --agent` against baseSHA, including
// untracked files so new files are reviewed too.
// extraEnv is added to r.Env for this review only, such as the trusted git
// directory of the checkout.
func (r Runner) Review(ctx context.Context, dir, baseSHA string, extraEnv ...string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, "review", "--agent", "--base-commit", baseSHA, "--include-untracked")
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(append(append([]string{}, r.Env...), extraEnv...)...)
	proc.Group(cmd, 10*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	proc.KillGroup(cmd)

	res := Parse(stdout.Bytes())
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
	cmd.Env = proc.CleanEnv(r.Env...)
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
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &head) != nil {
			res.BadLines++
			continue
		}
		switch head.Type {
		case "finding":
			var f Finding
			if json.Unmarshal(line, &f) != nil {
				res.BadFindings++
				continue
			}
			res.Findings = append(res.Findings, f)
		case "complete":
			var c Complete
			if json.Unmarshal(line, &c) != nil {
				res.BadLines++
				continue
			}
			res.Complete = &c
		case "error":
			res.Errors = append(res.Errors, string(line))
		}
	}
	res.ScanErr = sc.Err()
	return res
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
	for _, raw := range r.Errors {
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

// knownSeverities are the severities CodeRabbit documents.
var knownSeverities = map[string]bool{"critical": true, "major": true, "minor": true, "trivial": true, "info": true, "none": true}

// Blocking returns the findings whose severity blocks the change. A severity
// CodeRabbit doesn't document blocks too, so a renamed level can't slip by.
func (r Result) Blocking(blocks func(severity string) bool) []Finding {
	var out []Finding
	for _, f := range r.Findings {
		sev := normalize(f.Severity)
		if blocks(sev) || !knownSeverities[sev] {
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
