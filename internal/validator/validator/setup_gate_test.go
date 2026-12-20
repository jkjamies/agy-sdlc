package validator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestAnySetupRelevantPath(t *testing.T) {
	t.Parallel()
	cmds := []repoconfig.Command{
		{"sh", "./scripts/bootstrap.sh", "--frozen"},
		{"sh", "-c", "./scripts/install.sh && ./scripts/codegen.sh"},
	}
	cases := []struct {
		name  string
		paths []string
		want  bool
	}{
		{"empty", nil, false},
		{"blank only", []string{"", "."}, false},
		{"source only", []string{"internal/app/main.go", "docs/readme.md", "src/component.tsx"}, false},
		{"js lockfile", []string{"web/pnpm-lock.yaml"}, true},
		{"js manifest", []string{"package.json"}, true},
		{"go mod", []string{"go.mod"}, true},
		{"go sum", []string{"sub/go.sum"}, true},
		{"python requirements dash", []string{"requirements-dev.txt"}, true},
		{"python requirements underscore", []string{"requirements_dev.txt"}, true},
		{"python dev-requirements", []string{"dev-requirements.txt"}, true},
		{"python requirements.in", []string{"requirements.in"}, true},
		{"python requirements dir", []string{"requirements/base.txt"}, true},
		{"python sub requirements dir", []string{"api/requirements/prod.in"}, true},
		{"python constraints", []string{"constraints-py312.txt"}, true},
		{"generic lock", []string{"custom.lock"}, true},
		{"hyphen lock", []string{"deps-lock.json"}, true},
		{"dotnet csproj", []string{"src/App/App.csproj"}, true},
		{"ruby gemspec", []string{"foo.gemspec"}, true},
		{"rust cargo", []string{"crates/core/Cargo.toml"}, true},
		{"nix flake", []string{"flake.nix"}, true},
		{"setup script exact", []string{"scripts/bootstrap.sh"}, true},
		{"setup script dot prefix", []string{"./scripts/bootstrap.sh"}, true},
		{"shell wrapped script 1", []string{"scripts/install.sh"}, true},
		{"shell wrapped script 2", []string{"scripts/codegen.sh"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := anySetupRelevantPath(tc.paths, cmds); got != tc.want {
				t.Fatalf("anySetupRelevantPath(%v) = %v, want %v", tc.paths, got, tc.want)
			}
		})
	}
}

func TestExtractSetupScriptPaths(t *testing.T) {
	t.Parallel()
	got := extractSetupScriptPaths([]repoconfig.Command{
		{"bash", "-e", "./scripts/install.sh", "setup.sh", "/usr/bin/env", "../outside.sh", "Makefile", "echo", ""},
		{"sh", "-lc", "./scripts/a.sh && ./scripts/b.sh"},
	})
	if !got["scripts/install.sh"] || !got["setup.sh"] || !got["scripts/a.sh"] || !got["scripts/b.sh"] {
		t.Fatalf("extractSetupScriptPaths missing expected paths: %v", got)
	}
	if !anySetupRelevantPath([]string{"Makefile"}, nil) {
		t.Fatal("anySetupRelevantPath(Makefile) = false, want true via exactSetupFiles")
	}
	if got["-e"] || got["/usr/bin/env"] || got["../outside.sh"] || got["bash"] || got["echo"] || got["makefile"] {
		t.Fatalf("extractSetupScriptPaths included non-relative path: %v", got)
	}
}

func TestNeedsMergeSetupRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	work := t.TempDir()
	gitDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir=" + gitDir, "--work-tree=" + work}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "app.go")
	runGit("commit", "-q", "-m", "init")
	repo := gitx.Repo{WorkTree: work, GitDir: gitDir}
	tree0, err := repo.TreeSHA(ctx)
	if err != nil {
		t.Fatalf("TreeSHA(0) = %v", err)
	}

	v := &Validator{Repo: repo}
	// (a) Empty MergeSetupTree fails open.
	if need, err := v.needsMergeSetupRefresh(ctx, tree0); err != nil || !need {
		t.Fatalf("empty MergeSetupTree = (%v, %v), want (true, nil)", need, err)
	}
	// (b) Matching tree skips without diffing.
	v.MergeSetupTree = tree0
	if need, err := v.needsMergeSetupRefresh(ctx, tree0); err != nil || need {
		t.Fatalf("equal tree = (%v, %v), want (false, nil)", need, err)
	}
	// (c) Round 1 non-manifest change returns false and leaves MergeSetupTree anchored at tree0.
	if err := os.WriteFile(filepath.Join(work, "app.go"), []byte("package main // edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree1, err := repo.TreeSHA(ctx)
	if err != nil {
		t.Fatalf("TreeSHA(1) = %v", err)
	}
	if need, err := v.needsMergeSetupRefresh(ctx, tree1); err != nil || need {
		t.Fatalf("non-manifest change = (%v, %v), want (false, nil)", need, err)
	}
	if v.MergeSetupTree != tree0 {
		t.Fatalf("MergeSetupTree mutated on skip: got %q, want %q", v.MergeSetupTree, tree0)
	}
	// (d) Cumulative Round 2 manifest change triggers refresh against unadvanced tree0.
	if err := os.WriteFile(filepath.Join(work, "go.mod"), []byte("module example.com/m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree2, err := repo.TreeSHA(ctx)
	if err != nil {
		t.Fatalf("TreeSHA(2) = %v", err)
	}
	if need, err := v.needsMergeSetupRefresh(ctx, tree2); err != nil || !need {
		t.Fatalf("cumulative manifest change = (%v, %v), want (true, nil)", need, err)
	}
}
