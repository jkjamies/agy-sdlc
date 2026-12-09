package agy

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The stderr line agy 1.3.4 printed when a headless run tried to write a file
// without a write_file allow rule. The run still reported SUCCESS.
const deniedStderr = `jetski: no output produced — a tool required the "write_file" permission that headless mode cannot prompt for, so it was auto-denied. Add an allow-rule under permissions.allow in settings.json (e.g. write_file(<target>)). Alternatively, re-run with --dangerously-skip-permissions to auto-approve all tools.`

func TestDenials(t *testing.T) {
	got := Denials("some log line\n" + deniedStderr + "\n")
	if len(got) != 1 || got[0] != "write_file" {
		t.Fatalf("Denials() = %v, want [write_file]", got)
	}
	if got := Denials("nothing was denied here? no: all fine"); len(got) != 1 {
		t.Fatalf("a line mentioning 'denied' without a permission is kept verbatim, got %v", got)
	}
	if got := Denials("clean run\n"); len(got) != 0 {
		t.Fatalf("Denials() = %v, want none", got)
	}
}

func TestParseAndStreamDeniedDetailsAndRedaction(t *testing.T) {
	cmdDeniedStderr := `jetski: no output produced — a tool required the "command" permission that headless mode cannot prompt for, so it was auto-denied.`
	mcpDeniedStderr := `jetski: no output produced — a tool required the "mcp" permission that headless mode cannot prompt for, so it was auto-denied.`
	tok := "gh" + "p_" + strings.Repeat("a1B2", 9)

	// 1. Clean run without denials leaves DeniedDetails nil even when a tool step stays active.
	activeCmdStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-clean"}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(activeCmdStream)}); len(got.DeniedDetails) != 0 {
		t.Fatalf("Parse(no denial).DeniedDetails = %q, want empty", got.DeniedDetails)
	}

	// 2. Direct Parse extracts failed/aborted matching tool command line, ignores unrelated
	// earlier tool errors, and preserves command line when a follow-up ERROR omits args.
	matchedStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-cmd"}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","tool_info":{"name":"read_file","parameters":{"Path":"main.go"}}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","tool_info":{"name":"read_file","parameters":{"Path":"missing.go"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ERROR","tool_name":"run_command"}}`,
		`{"event":"result","result":{"conversation_id":"c-cmd","status":"SUCCESS","usage":{"total_tokens":100}}}`,
	}, "\n") + "\n"
	gotCmd := Parse(Run{Stdout: []byte(matchedStream), Stderr: cmdDeniedStderr})
	if !slices.Equal(gotCmd.Denied, []string{"command"}) {
		t.Fatalf("Denied = %q, want [command]", gotCmd.Denied)
	}
	if !slices.Equal(gotCmd.DeniedDetails, []string{"run_command: grep -rn Triage( internal/"}) {
		t.Fatalf("DeniedDetails = %q, want [run_command: grep -rn Triage( internal/]", gotCmd.DeniedDetails)
	}

	// 3. Unindexed tool_calls extraction, MCP ServerName/ToolName extraction, and write_file/edit_file upgrade.
	unindexedStream := `{"event":"step_update","tool_calls":[{"name":"run_command","args":{"command_line":"grep -n +1 internal/"}}]}` + "\n"
	if got := Parse(Run{Stdout: []byte(unindexedStream), Stderr: cmdDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"run_command: grep -n +1 internal/"}) {
		t.Fatalf("unindexed DeniedDetails = %q", got.DeniedDetails)
	}
	mcpStream := `{"event":"step_update","step_index":1,"state":"ACTIVE","tool_name":"call_mcp_tool","tool_args":{"ServerName":"atlassian","ToolName":"getJiraIssue"}}` + "\n"
	if got := Parse(Run{Stdout: []byte(mcpStream), Stderr: mcpDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"call_mcp_tool: atlassian/getJiraIssue"}) {
		t.Fatalf("mcp DeniedDetails = %q", got.DeniedDetails)
	}
	upgradeStream := strings.Join([]string{
		`{"event":"step_update","step_index":1,"state":"ACTIVE","tool_name":"edit_file"}`,
		`{"event":"step_update","step_index":1,"state":"ERROR","tool_name":"edit_file","tool_args":{"Path":"/outside/a.go"}}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(upgradeStream), Stderr: deniedStderr}); !slices.Equal(got.DeniedDetails, []string{"edit_file: /outside/a.go"}) {
		t.Fatalf("write_file upgrade DeniedDetails = %q", got.DeniedDetails)
	}

	// 4. Pass 2 fallback: uncompleted step with unmapped verbatim stderr denial line.
	verbatimStream := `{"event":"step_update","step_index":0,"state":"ACTIVE","tool_name":"custom_tool","path":"/outside/secret.txt"}` + "\n"
	if got := Parse(Run{Stdout: []byte(verbatimStream), Stderr: "headless mode denied the action\n"}); !slices.Equal(got.DeniedDetails, []string{"custom_tool: /outside/secret.txt"}) {
		t.Fatalf("verbatim fallback DeniedDetails = %q", got.DeniedDetails)
	}

	// 5. Pass 3 fallback: all steps marked DONE falls back to the last step matching the denied permission.
	allDoneStream := strings.Join([]string{
		`{"event":"step_update","step_index":0,"state":"DONE","tool_name":"run_command","tool_args":{"Command":"ls"}}`,
		`{"event":"step_update","step_index":1,"state":"DONE","tool_name":"run_command","tool_args":{"command":"grep -n Usage() internal/"}}`,
		`{"event":"step_update","step_index":2,"state":"DONE","tool_name":"read_file","path":"README.md"}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(allDoneStream), Stderr: cmdDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"run_command: grep -n Usage() internal/"}) {
		t.Fatalf("all-done fallback DeniedDetails = %q", got.DeniedDetails)
	}

	// 6. Bounding (maxDeniedDetails, maxDeniedDetailRunes), deduplication, single-line normalization,
	// and secretscan redaction BEFORE rune truncation.
	boundedStream := strings.Join([]string{
		`{"event":"step_update","step_index":0,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-0"}}}`,
		`{"event":"step_update","step_index":1,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-1"}}}`,
		`{"event":"step_update","step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-1"}}}`,
		`{"event":"step_update","step_index":3,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"` + strings.Repeat("a", maxDeniedDetailRunes+20) + `"}}}`,
		`{"event":"step_update","step_index":4,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"` + strings.Repeat("x", maxDeniedDetailRunes+20) + ` ` + tok + `"}}}`,
		`{"event":"step_update","step_index":5,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn\nfoo\tbar ."}}}`,
	}, "\n") + "\n"
	gotBounded := Parse(Run{Stdout: []byte(boundedStream), Stderr: cmdDeniedStderr})
	wantBounded := []string{
		"run_command: cmd-1",
		"run_command: " + strings.Repeat("a", maxDeniedDetailRunes-len("run_command: ")) + "...",
		withheldBreadcrumb,
		"run_command: grep -rn foo bar .",
	}
	if !slices.Equal(gotBounded.DeniedDetails, wantBounded) {
		t.Fatalf("bounded DeniedDetails = %q, want %q", gotBounded.DeniedDetails, wantBounded)
	}
	if strings.Contains(strings.Join(gotBounded.DeniedDetails, "\n"), "gh"+"p_") {
		t.Fatalf("DeniedDetails leaked credential: %q", gotBounded.DeniedDetails)
	}

	// 7. Live streamState preserves DeniedDetails past maxRetainedStdout into Parse.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"init","conversation_id":"c-cap"}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","path":"` + strings.Repeat("dir/", 40) + `big.go"}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}` + "\n"))
	state.writeStderr([]byte(cmdDeniedStderr + "\n"))
	collected := state.collect()
	parsed := Parse(collected)
	if !slices.Equal(parsed.Denied, []string{"command"}) || !slices.Equal(parsed.DeniedDetails, []string{"run_command: grep -rn Triage( internal/"}) {
		t.Fatalf("capped stream Parse = Denied:%q DeniedDetails:%q", parsed.Denied, parsed.DeniedDetails)
	}
}

func TestStreamStderrCapChunkSplitAndIncrementalDenials(t *testing.T) {
	cmdDeniedStderr := `jetski: no output produced — a tool required the "command" permission that headless mode cannot prompt for, so it was auto-denied.`
	mcpDeniedStderr := `jetski: no output produced — a tool required the "mcp" permission that headless mode cannot prompt for, so it was auto-denied.`
	tok := "gh" + "p_" + strings.Repeat("c3D4", 9)

	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.stderrLimit = 96
	state.maxLine = 400

	// Denial emitted before the stderr cap is extracted while retained stderr truncates at stderrLimit.
	state.writeStderr([]byte(cmdDeniedStderr + "\n"))
	// Continuous noisy warnings cannot grow retained stderr past stderrLimit.
	state.writeStderr([]byte(strings.Repeat("warning: noisy stderr line\n", 20)))
	// Duplicate denial and whitespace-only permission match are ignored cleanly.
	state.writeStderr([]byte(cmdDeniedStderr + "\n" + `tool required the "   " permission and was denied` + "\n"))
	// Oversized stderr line is discarded while a valid denial after its newline is still extracted.
	state.writeStderr([]byte(strings.Repeat("x", 450) + " denied\n" + "custom after oversized denied\n"))
	// Chunk-split denial emitted well after the stderr cap is still framed and extracted.
	state.writeStderr([]byte(deniedStderr[:40]))
	state.writeStderr([]byte(deniedStderr[40:120]))
	state.writeStderr([]byte(deniedStderr[120:] + "\n"))
	// Credential-bearing verbatim denial line is redacted before retention.
	state.writeStderr([]byte("denied with token " + tok + "\n"))
	// Chunk-split trailing denial without final newline is flushed on collect().
	state.writeStderr([]byte(mcpDeniedStderr[:40]))
	state.writeStderr([]byte(mcpDeniedStderr[40:]))

	collected := state.collect()
	parsed := Parse(collected)
	if len(collected.Stderr) != 96 || len(parsed.Stderr) != 96 {
		t.Fatalf("Stderr len = collected %d / parsed %d, want 96", len(collected.Stderr), len(parsed.Stderr))
	}
	for i, got := range parsed.Denied {
		if strings.Contains(got, "gh"+"p_") {
			t.Fatalf("parsed.Denied[%d] leaked synthetic credential", i)
		}
	}
	want := []string{"command", "custom after oversized denied", "write_file", withheldBreadcrumb, "mcp"}
	if len(parsed.Denied) != len(want) {
		t.Fatalf("parsed.Denied len = %d, want %d", len(parsed.Denied), len(want))
	}
	for i, w := range want {
		if parsed.Denied[i] != w {
			t.Fatalf("parsed.Denied[%d] did not match expected %q", i, w)
		}
	}

	// Incremental denial extraction is bounded to maxStreamDenials and ignores EOF mid-discard.
	capped := newStreamState(time.Now(), nil, maxRetainedStdout)
	capped.stderrLimit = 64
	capped.maxLine = 128
	for i := range maxStreamDenials + 5 {
		capped.writeStderr([]byte(fmt.Sprintf("tool-%d was denied\n", i)))
	}
	capped.writeStderr([]byte(strings.Repeat("q", 200) + " denied"))
	got := Parse(capped.collect())
	if len(got.Stderr) != 64 {
		t.Fatalf("capped Stderr len = %d, want 64", len(got.Stderr))
	}
	if len(got.Denied) != maxStreamDenials {
		t.Fatalf("capped Denied len = %d, want %d", len(got.Denied), maxStreamDenials)
	}
	if got.Denied[0] != "tool-0 was denied" || got.Denied[maxStreamDenials-1] != fmt.Sprintf("tool-%d was denied", maxStreamDenials-1) {
		t.Fatalf("capped Denied bounds = [%q .. %q]", got.Denied[0], got.Denied[len(got.Denied)-1])
	}

	// An oversized stderr line starting with "denied" and a credential is discarded
	// during framing and must not be re-parsed from capped retained Stderr by Parse.
	oversizedOnly := newStreamState(time.Now(), nil, maxRetainedStdout)
	oversizedOnly.stderrLimit = 128
	oversizedOnly.maxLine = 256
	oversizedOnly.writeStderr([]byte("denied with token " + tok + " " + strings.Repeat("x", 300) + "\n"))
	gotOversized := Parse(oversizedOnly.collect())
	if len(gotOversized.Stderr) != 128 {
		t.Fatalf("oversized-only Stderr len = %d, want 128", len(gotOversized.Stderr))
	}
	if len(gotOversized.Denied) != 0 {
		t.Fatalf("oversized-only Denied len = %d, want 0", len(gotOversized.Denied))
	}

	// Parse preserves pre-extracted stream denials even when Stderr is empty.
	if pre := Parse(Run{Denied: []string{"write_file"}}); !slices.Equal(pre.Denied, []string{"write_file"}) {
		t.Fatalf("Parse(pre-extracted Denied) = %q, want [write_file]", pre.Denied)
	}
}
