package validator

import (
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func TestAnySetupRelevantPath(t *testing.T) {
	t.Parallel()
	cmds := []repoconfig.Command{
		{"sh", "./scripts/bootstrap.sh", "--frozen"},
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
		{"python requirements", []string{"requirements-dev.txt"}, true},
		{"python constraints", []string{"constraints-py312.txt"}, true},
		{"generic lock", []string{"custom.lock"}, true},
		{"hyphen lock", []string{"deps-lock.json"}, true},
		{"dotnet csproj", []string{"src/App/App.csproj"}, true},
		{"ruby gemspec", []string{"foo.gemspec"}, true},
		{"rust cargo", []string{"crates/core/Cargo.toml"}, true},
		{"nix flake", []string{"flake.nix"}, true},
		{"setup script exact", []string{"scripts/bootstrap.sh"}, true},
		{"setup script dot prefix", []string{"./scripts/bootstrap.sh"}, true},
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
	})
	if !got["scripts/install.sh"] || !got["setup.sh"] {
		t.Fatalf("extractSetupScriptPaths missing expected paths: %v", got)
	}
	if !anySetupRelevantPath([]string{"Makefile"}, nil) {
		t.Fatal("anySetupRelevantPath(Makefile) = false, want true via exactSetupFiles")
	}
	if got["-e"] || got["/usr/bin/env"] || got["../outside.sh"] || got["bash"] || got["echo"] || got["makefile"] {
		t.Fatalf("extractSetupScriptPaths included non-relative path: %v", got)
	}
}
