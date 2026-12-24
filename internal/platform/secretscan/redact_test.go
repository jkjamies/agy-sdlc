package secretscan

import (
	"strings"
	"testing"
)

func TestRedactLines(t *testing.T) {
	t.Parallel()

	clean := "line 1 ok\nline 2 error: undefined foo\n"
	if got, rules := RedactLines(clean); got != clean || len(rules) != 0 {
		t.Fatalf("clean RedactLines = %q, %v", got, rules)
	}

	ghToken := "ghp_" + strings.Repeat("A", 36)
	mixed := "build start\nAPI_TOKEN=" + ghToken + "\ncompiler error: missing return\n"
	got, rules := RedactLines(mixed)
	if strings.Contains(got, ghToken) {
		t.Fatalf("leaked token in %q", got)
	}
	if !strings.Contains(got, "build start") || !strings.Contains(got, "compiler error: missing return") || !strings.Contains(got, "[REDACTED: GitHub token]") {
		t.Fatalf("expected non-secret lines preserved and token line redacted, got:\n%s", got)
	}
	if len(rules) != 1 || rules[0] != "GitHub token" {
		t.Fatalf("rules = %v, want [GitHub token]", rules)
	}

	// Multi-line PEM block is stripped cleanly without blanking surrounding lines.
	pem := "before\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234567890\n-----END RSA PRIVATE KEY-----\nafter\n"
	gotPEM, pemRules := RedactLines(pem)
	if strings.Contains(gotPEM, "MIIEpAIBAAKCAQEA1234567890") || !strings.Contains(gotPEM, "before") || !strings.Contains(gotPEM, "after") || !strings.Contains(gotPEM, "[REDACTED: private key]") {
		t.Fatalf("unexpected PEM redaction:\n%s (rules=%v)", gotPEM, pemRules)
	}

	// Unterminated PEM block is stripped to EOF.
	openPEM := "header\n-----BEGIN PRIVATE KEY-----\nsecretline1\nsecretline2"
	gotOpen, _ := RedactLines(openPEM)
	if strings.Contains(gotOpen, "secretline1") || !strings.Contains(gotOpen, "header") {
		t.Fatalf("unterminated PEM leaked:\n%s", gotOpen)
	}

	// Multi-line bare base64 private key body redacts the key without swallowing the clean line after it.
	bareKey := "start\nMIIEowIBAAKCAQEA" + strings.Repeat("A", 16) + "\n" + strings.Repeat("B", 24) + "\n--- error: missing return\n"
	gotBare, bareRules := RedactLines(bareKey)
	if len(Found(gotBare)) != 0 || len(bareRules) == 0 {
		t.Fatalf("bare key survived redaction: %q (rules=%v)", gotBare, bareRules)
	}
	if strings.Contains(gotBare, strings.Repeat("B", 24)) || !strings.Contains(gotBare, "start") || !strings.Contains(gotBare, "--- error: missing return") {
		t.Fatalf("bare key redaction wrong:\n%s", gotBare)
	}

	// First line without preceding newline and last line without trailing newline.
	edgeFirst, _ := RedactLines("TOK=" + ghToken)
	if edgeFirst != "[REDACTED: GitHub token]" {
		t.Fatalf("single-line edge = %q", edgeFirst)
	}
	edgeLast, _ := RedactLines("ok\nTOK=" + ghToken + " trailing")
	if edgeLast != "ok\n[REDACTED: GitHub token]" {
		t.Fatalf("last-line edge = %q", edgeLast)
	}

	// Same-start overlapping spans hit sort tie-breaker, nested merge, and extending merge branches.
	sameStart := "prefix " + ghToken + " extra\nend"
	gotMerge, mergeRules := redactSpans(sameStart, []string{"GitHub token", "custom"}, []byteSpan{
		{start: 0, end: 25, rules: []string{"custom"}},
		{start: 0, end: 20, rules: []string{"GitHub token"}},
		{start: 10, end: len(sameStart), rules: []string{"other"}},
	})
	if !strings.Contains(gotMerge, "[REDACTED: GitHub token, custom, other]") || len(mergeRules) != 3 {
		t.Fatalf("redactSpans merge = %q, %v", gotMerge, mergeRules)
	}

	// Empty spans fallback withholds whole block.
	if gotEmpty, r := redactSpans("secret "+ghToken, []string{"GitHub token"}, nil); gotEmpty != "[credential withheld: GitHub token]" || len(r) != 1 {
		t.Fatalf("redactSpans(empty) = %q, %v", gotEmpty, r)
	}

	// Residual secret after span replacement triggers whole-block defense-in-depth fallback.
	if gotRes, r := redactSpans("safe\n"+ghToken, []string{"GitHub token"}, []byteSpan{{start: 0, end: 4, rules: []string{"other"}}}); gotRes != "[credential withheld: GitHub token, other]" || len(r) != 2 {
		t.Fatalf("redactSpans(residual) = %q, %v", gotRes, r)
	}

	// Dense single-line matches expand line bounds monotonically in O(n) without losing surrounding lines.
	dense := "head\n" + strings.Repeat(ghToken+" ", 2000) + "\ntail\n"
	gotDense, denseRules := RedactLines(dense)
	if gotDense != "head\n[REDACTED: GitHub token]\ntail\n" || len(denseRules) != 1 || denseRules[0] != "GitHub token" {
		t.Fatalf("dense single-line RedactLines unexpected (rules=%v, len=%d)", denseRules, len(gotDense))
	}

	// Multi-line match starting on the same line as an earlier match extends the existing span.
	overlapPEM := "prefix\n-----BEGIN " + "PRIVATE KEY----------END " + "PRIVATE KEY----- " + "-----BEGIN " + "PRIVATE KEY-----\nbody\n-----END " + "PRIVATE KEY-----\nsuffix\n"
	gotOverlap, overlapRules := RedactLines(overlapPEM)
	if strings.Contains(gotOverlap, "body") || gotOverlap != "prefix\n[REDACTED: private key]\nsuffix\n" || len(overlapRules) != 1 {
		t.Fatalf("overlapping PEM RedactLines failed (rules=%v)", overlapRules)
	}
}
