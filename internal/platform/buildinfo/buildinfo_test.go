package buildinfo

import (
	"runtime/debug"
	"strings"
	"testing"
)

func TestAReleaseSaysItsVersionAndCommit(t *testing.T) {
	info := &debug.BuildInfo{GoVersion: "go1.27.1", Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "d69c60f9a60186d0a0f0e36911efa6375f0a27c9"},
		{Key: "vcs.time", Value: "2026-10-15T20:06:00Z"},
		{Key: "vcs.modified", Value: "false"},
	}}
	got := describe("agy-orchestrator", "v0.1.0", info)
	if want := "agy-orchestrator v0.1.0 (commit d69c60f9a601, committed 2026-10-15T20:06:00Z, go1.27.1)"; got != want {
		t.Fatalf("describe() = %q, want %q", got, want)
	}
}

func TestABuildFromAChangedTreeSaysSo(t *testing.T) {
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.modified", Value: "true"}}}
	if got := describe("agy-worker", "", info); got != "agy-worker dev (commit abc123, modified)" {
		t.Fatalf("describe() = %q", got)
	}
}

func TestABuildWithNothingRecordedIsDev(t *testing.T) {
	if got := describe("agy-worker", "", nil); got != "agy-worker dev" {
		t.Fatalf("describe() = %q", got)
	}
	if got := describe("agy-worker", "", &debug.BuildInfo{}); got != "agy-worker dev" {
		t.Fatalf("describe() with empty build info = %q", got)
	}
}

func TestDescribeNamesTheBinary(t *testing.T) {
	if got := Describe("agy-orchestrator", "v9.9.9"); !strings.HasPrefix(got, "agy-orchestrator v9.9.9") {
		t.Fatalf("Describe() = %q", got)
	}
}
