package planner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func initCloneConfigOrigin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "origin.git")
	work := filepath.Join(root, "work")
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "git", args...)
		cmd.Env = gitEnv()
		if dir != "" {
			cmd.Dir = dir
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("", "init", "--bare", "--initial-branch=main", bare)
	runGit("", "clone", bare, work)
	runGit(work, "config", "user.name", "Test")
	runGit(work, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(work, "add", "README.md")
	runGit(work, "commit", "-m", "init")
	runGit(work, "push", "origin", "main")
	return bare
}

func TestAgyUsesCloneConfigAndPassesFullNameToHydrate(t *testing.T) {
	origin := initCloneConfigOrigin(t)
	state := filepath.Join(t.TempDir(), "state")
	work := filepath.Join(t.TempDir(), "work")
	ly, err := layout.New(work, state)
	if err != nil {
		t.Fatal(err)
	}

	var gotCfg repoconfig.Config
	var gotHydrateFullName string
	a := &Agy{
		Layout: ly,
		Repos: func(name string) (repoconfig.Config, error) {
			return repoconfig.Config{
				Name:       name,
				Account:    "work-pat",
				FullName:   "acme/service",
				CloneURL:   origin,
				BaseBranch: "main",
			}, nil
		},
		CloneConfig: func(ctx context.Context, cfg repoconfig.Config, repo gitx.Repo) error {
			gotCfg = cfg
			return gitx.Clone(ctx, cfg.CloneURL, cfg.BaseBranch, repo)
		},
		Hydrate: func(_ context.Context, req HydrateRequest) (*ctxbundle.Bundle, *StageRun, string, error) {
			gotHydrateFullName = req.FullName
			return nil, nil, "skipped", nil
		},
		Run: func(_ context.Context, _, _, _, _ string, _ time.Duration, _ bool) (agy.Run, error) {
			return agy.Parse(agy.Run{Stdout: []byte(`{"conversation_id":"c-1","status":"SUCCESS","structured_output":{"plan":"1. Do it","questions":[]}}`)}), nil
		},
	}

	plan, _, err := a.GrillPlan(context.Background(), Input{
		ID:           "KW-120",
		Repo:         "service",
		Title:        "Test clone config",
		Kind:         "feature",
		Risk:         "low",
		HydrateScope: HydrateScopePlan,
	})
	if err != nil {
		t.Fatalf("GrillPlan: %v", err)
	}
	if plan == "" {
		t.Fatal("expected non-empty plan")
	}
	if gotCfg.Account != "work-pat" || gotCfg.FullName != "acme/service" {
		t.Fatalf("CloneConfig got %+v, want account=work-pat full_name=acme/service", gotCfg)
	}
	if gotHydrateFullName != "acme/service" {
		t.Fatalf("HydrateRequest.FullName = %q, want acme/service", gotHydrateFullName)
	}
}
