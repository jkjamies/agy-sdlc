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
func (res Result) Incomplete() string {
	switch {
	case res.ScanErr != nil:
		return "review stream unreadable: " + res.ScanErr.Error()
	case res.BadLines > 0 || res.BadFindings > 0:
		return fmt.Sprintf("review stream had %d unreadable lines and %d unreadable findings", res.BadLines, res.BadFindings)
	case len(res.Errors) > 0:
		return "review reported an error: " + truncate(res.Errors[0], 300)
	case res.Complete == nil:
		return fmt.Sprintf("review ended without a complete event (exit %d)", res.ExitCode)
	case res.ExitCode != 0:
		return fmt.Sprintf("coderabbit exited %d", res.ExitCode)
	case res.Complete.Status != "review_completed":
		return fmt.Sprintf("review status %q: %s", res.Complete.Status, res.Complete.Message)
	case res.Complete.Outcome == "failed":
		return "review outcome failed"
	case res.Complete.UnreviewedFileCount > 0:
		return fmt.Sprintf("%d files were not reviewed", res.Complete.UnreviewedFileCount)
	case res.Complete.Findings != len(res.Findings):
		return fmt.Sprintf("the review reported %d findings but %d arrived", res.Complete.Findings, len(res.Findings))
	}
	return ""
}

// knownSeverities are the severities CodeRabbit documents.
var knownSeverities = map[string]bool{"critical": true, "major": true, "minor": true, "trivial": true, "info": true, "none": true}

// Blocking returns the findings whose severity blocks the change. A severity
// CodeRabbit doesn't document blocks too, so a renamed level can't slip by.
func (res Result) Blocking(blocks func(severity string) bool) []Finding {
	var out []Finding
	for _, f := range res.Findings {
		sev := normalize(f.Severity)
		if blocks(sev) || !knownSeverities[sev] {
			out = append(out, f)
		}
	}
	return out
}

// BySeverity counts findings per severity.
func (res Result) BySeverity() map[string]int {
	m := map[string]int{}
	for _, f := range res.Findings {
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
