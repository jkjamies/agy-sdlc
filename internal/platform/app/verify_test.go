package app

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestRepoOverrideAppliesMaxVerifies(t *testing.T) {
	zero := 0
	g := RepoOverride{
		Repo:             "demo",
		CodeRabbitVerify: true,
		Budget:           repoconfig.Budget{MaxVerifies: &zero},
	}
	if !g.HasBaseSettings() || !g.IsSetUp() {
		t.Fatalf("expected HasBaseSettings and IsSetUp for MaxVerifies override")
	}
	cfg := g.ApplyTo(repoconfig.Config{
		Name:       "demo",
		CloneURL:   "git@github.com:owner/demo.git",
		BaseBranch: "main",
	})
	if !cfg.CodeRabbitVerify || cfg.Budget.Verifies() != 0 || cfg.Budget.MaxVerifies == nil {
		t.Fatalf("ApplyTo() = %+v, verifies=%d", cfg, cfg.Budget.Verifies())
	}
	// Mutating original pointer must not mutate applied config.
	zero = 3
	if cfg.Budget.Verifies() != 0 {
		t.Fatalf("ApplyTo() aliased MaxVerifies pointer: got %d", cfg.Budget.Verifies())
	}
}
