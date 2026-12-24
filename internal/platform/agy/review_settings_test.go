package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReadOnlySlotSettingsAndReviewSchema(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	stateDir := filepath.Join(tmp, "state")
	stagedDiff := filepath.Join(tmp, "diffs")
	for _, d := range []string{workDir, stateDir, stagedDiff} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := ReadOnlySlotSettings(workDir, stateDir, "KW-42", 2, 3, stagedDiff)
	if err != nil {
		t.Fatalf("ReadOnlySlotSettings error = %v", err)
	}
	var parsed struct {
		ToolPermission string `json:"toolPermission"`
		Permissions    struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal ReadOnlySlotSettings: %v", err)
	}
	if parsed.ToolPermission != "request-review" {
		t.Fatalf("toolPermission = %q, want request-review", parsed.ToolPermission)
	}
	for _, rule := range parsed.Permissions.Allow {
		if !strings.HasPrefix(rule, "read_file(") {
			t.Fatalf("unexpected non-read_file allow rule %q in ReadOnlySlotSettings", rule)
		}
	}
	wantSlot := filepath.Join(workDir, "slot-2", "kw-42")
	if !slices.Contains(parsed.Permissions.Allow, "read_file("+wantSlot+")") {
		t.Fatalf("allow = %q, missing own slot checkout %q", parsed.Permissions.Allow, wantSlot)
	}
	if !slices.Contains(parsed.Permissions.Allow, "read_file("+stagedDiff+")") {
		t.Fatalf("allow = %q, missing stagedDiff %q", parsed.Permissions.Allow, stagedDiff)
	}
	for _, wantDeny := range []string{
		"write_file(*)",
		"bash(*)",
		"command(*)",
		"mcp(*)",
		"read_file(" + stateDir + ")",
		"read_file(" + filepath.Join(workDir, "slot-1") + ")",
		"read_file(" + filepath.Join(workDir, "slot-3") + ")",
	} {
		if !slices.Contains(parsed.Permissions.Deny, wantDeny) {
			t.Fatalf("deny = %q, missing %q", parsed.Permissions.Deny, wantDeny)
		}
	}

	// Rejects overlapping stateDir symlink and invalid slot inputs.
	evilLink := filepath.Join(tmp, "evil-state")
	if err := os.Symlink(stateDir, evilLink); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOnlySlotSettings(workDir, stateDir, "KW-42", 1, 2, evilLink); err == nil {
		t.Fatal("ReadOnlySlotSettings accepted symlink into stateDir")
	}
	if _, err := ReadOnlySlotSettings("", stateDir, "KW-42", 1, 2); err == nil {
		t.Fatal("ReadOnlySlotSettings accepted empty workDir")
	}
	if _, err := ReadOnlySlotSettings(workDir, "", "KW-42", 1, 2); err == nil {
		t.Fatal("ReadOnlySlotSettings accepted empty stateDir")
	}
	if _, err := ReadOnlySlotSettings(workDir, stateDir, "../bad", 1, 2); err == nil {
		t.Fatal("ReadOnlySlotSettings accepted invalid taskID")
	}
	if _, err := ReadOnlySlotSettings(workDir, stateDir, "KW-42", 0, 2); err == nil {
		t.Fatal("ReadOnlySlotSettings accepted slot 0")
	}

	// ReviewSchema must be valid JSON describing summary, findings, spec_gaps, and test_gaps.
	var schema map[string]any
	if err := json.Unmarshal([]byte(ReviewSchema), &schema); err != nil {
		t.Fatalf("ReviewSchema invalid JSON: %v", err)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("ReviewSchema missing properties: %+v", schema)
	}
	for _, key := range []string{"summary", "findings", "spec_gaps", "test_gaps"} {
		if _, exists := props[key]; !exists {
			t.Errorf("ReviewSchema missing property %q", key)
		}
	}
}

func TestReadOnlySlotSettingsResolvesSymlinkedWorkRootBeforeCheckoutExists(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	realWork := filepath.Join(tmp, "real-work")
	linkWork := filepath.Join(tmp, "link-work")
	stateDir := filepath.Join(tmp, "state")
	if err := os.MkdirAll(realWork, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realWork, linkWork); err != nil {
		t.Fatal(err)
	}
	resolvedWork, err := filepath.EvalSymlinks(realWork)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := ReadOnlySlotSettings(linkWork, stateDir, "KW-42", 1, 2)
	if err != nil {
		t.Fatalf("ReadOnlySlotSettings error = %v", err)
	}
	var parsed struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, wantAllow := range []string{
		"read_file(" + filepath.Join(linkWork, "slot-1", "kw-42") + ")",
		"read_file(" + filepath.Join(resolvedWork, "slot-1", "kw-42") + ")",
	} {
		if !slices.Contains(parsed.Permissions.Allow, wantAllow) {
			t.Fatalf("allow = %q, missing %q", parsed.Permissions.Allow, wantAllow)
		}
	}
	for _, wantDeny := range []string{
		"read_file(" + filepath.Join(linkWork, "slot-2") + ")",
		"read_file(" + filepath.Join(resolvedWork, "slot-2") + ")",
	} {
		if !slices.Contains(parsed.Permissions.Deny, wantDeny) {
			t.Fatalf("deny = %q, missing %q", parsed.Permissions.Deny, wantDeny)
		}
	}
}
