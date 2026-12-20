package validator

import (
	"context"
	"path"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

// exactSetupFiles lists universal lowercase dependency manifests, lockfiles,
// workspace configs, and build descriptors across common ecosystems.
var exactSetupFiles = map[string]bool{
	// JavaScript / TypeScript / Node / Bun / Deno
	"package.json":        true,
	"package-lock.json":   true,
	"npm-shrinkwrap.json": true,
	"pnpm-lock.yaml":      true,
	"pnpm-workspace.yaml": true,
	"yarn.lock":           true,
	"shrinkwrap.yaml":     true,
	"bun.lock":            true,
	"bun.lockb":           true,
	"deno.json":           true,
	"deno.jsonc":          true,
	"deno.lock":           true,
	".npmrc":              true,
	".nvmrc":              true,
	".node-version":       true,
	".yarnrc":             true,
	".yarnrc.yml":         true,
	// Go
	"go.mod":      true,
	"go.sum":      true,
	"go.work":     true,
	"go.work.sum": true,
	// Python
	"pyproject.toml":   true,
	"setup.py":         true,
	"setup.cfg":        true,
	"pipfile":          true,
	"pipfile.lock":     true,
	"poetry.lock":      true,
	"uv.lock":          true,
	"pdm.lock":         true,
	"requirements.txt": true,
	"environment.yml":  true,
	"environment.yaml": true,
	".python-version":  true,
	// Rust
	"cargo.toml":          true,
	"cargo.lock":          true,
	"rust-toolchain":      true,
	"rust-toolchain.toml": true,
	// Ruby
	"gemfile":       true,
	"gemfile.lock":  true,
	".ruby-version": true,
	// JVM (Maven / Gradle / SBT / Coursier)
	"pom.xml":             true,
	"build.gradle":        true,
	"build.gradle.kts":    true,
	"settings.gradle":     true,
	"settings.gradle.kts": true,
	"libs.versions.toml":  true,
	"gradle.lockfile":     true,
	"build.sbt":           true,
	"coursier.lock":       true,
	// Swift / Apple / CocoaPods / Carthage
	"package.swift":    true,
	"package.resolved": true,
	"podfile":          true,
	"podfile.lock":     true,
	"cartfile":         true,
	// Dart / Flutter
	"pubspec.yaml": true,
	"pubspec.lock": true,
	// PHP / Elixir
	"composer.json": true,
	"composer.lock": true,
	"mix.exs":       true,
	"mix.lock":      true,
	// .NET / NuGet
	"directory.packages.props": true,
	"directory.build.props":    true,
	"packages.lock.json":       true,
	"global.json":              true,
	// C / C++ / Bazel / Nix
	"cmakelists.txt":  true,
	"meson.build":     true,
	"build.bazel":     true,
	"workspace":       true,
	"workspace.bazel": true,
	"module.bazel":    true,
	"flake.nix":       true,
	"flake.lock":      true,
	"shell.nix":       true,
	"default.nix":     true,
	// Codegen / schema / task runners / submodules
	"schema.prisma":  true,
	"buf.yaml":       true,
	"buf.gen.yaml":   true,
	"buf.lock":       true,
	"makefile":       true,
	"justfile":       true,
	"taskfile.yml":   true,
	"taskfile.yaml":  true,
	".tool-versions": true,
	"mise.toml":      true,
	".gitmodules":    true,
}

// needsMergeSetupRefresh reports whether setup commands must run again at
// curTree. It fails open when MergeSetupTree is empty (no setup has succeeded
// yet) and never mutates MergeSetupTree on skip so cumulative multi-round diffs
// stay anchored to the last tree where setup actually succeeded.
func (v *Validator) needsMergeSetupRefresh(ctx context.Context, curTree string) (bool, error) {
	if v.MergeSetupTree == "" {
		return true, nil
	}
	if curTree == v.MergeSetupTree {
		return false, nil
	}
	changed, err := v.Repo.DiffTreePaths(ctx, v.MergeSetupTree, curTree)
	if err != nil {
		return false, err
	}
	return anySetupRelevantPath(changed, v.Config.Setup), nil
}

// anySetupRelevantPath reports whether any changed repository path is a known
// dependency manifest, lockfile, build config, or relative script referenced by
// setupCmds.
func anySetupRelevantPath(paths []string, setupCmds []repoconfig.Command) bool {
	if len(paths) == 0 {
		return false
	}
	scripts := extractSetupScriptPaths(setupCmds)
	for _, raw := range paths {
		clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
		clean = strings.TrimPrefix(clean, "./")
		if clean == "" || clean == "." {
			continue
		}
		lower := strings.ToLower(clean)
		if scripts[lower] {
			return true
		}
		base := path.Base(lower)
		if exactSetupFiles[base] {
			return true
		}
		if strings.HasSuffix(base, ".lock") || strings.Contains(base, "-lock.") {
			return true
		}
		if isPythonDepFile(lower, base) {
			return true
		}
		for _, ext := range []string{".gemspec", ".csproj", ".fsproj", ".vbproj", ".sln"} {
			if strings.HasSuffix(base, ext) {
				return true
			}
		}
	}
	return false
}

func isPythonDepFile(cleanLower, base string) bool {
	if strings.Contains(cleanLower, "/requirements/") || strings.HasPrefix(cleanLower, "requirements/") {
		if strings.HasSuffix(base, ".txt") || strings.HasSuffix(base, ".in") {
			return true
		}
	}
	if strings.HasSuffix(base, ".txt") || strings.HasSuffix(base, ".in") {
		for _, kw := range []string{"requirements", "constraints"} {
			if strings.HasPrefix(base, kw) || strings.HasSuffix(strings.TrimSuffix(strings.TrimSuffix(base, ".txt"), ".in"), "-"+kw) || strings.HasSuffix(strings.TrimSuffix(strings.TrimSuffix(base, ".txt"), ".in"), "_"+kw) {
				return true
			}
		}
	}
	return false
}

func isShellCFlag(tok string) bool {
	return len(tok) >= 2 && tok[0] == '-' && tok[1] != '-' && strings.ContainsRune(tok[1:], 'c')
}

func addRelativeScriptToken(out map[string]bool, tok string) {
	s := strings.TrimSpace(tok)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "/") {
		return
	}
	clean := path.Clean(strings.ReplaceAll(s, "\\", "/"))
	clean = strings.TrimPrefix(clean, "./")
	if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
		return
	}
	if strings.Contains(clean, "/") || strings.Contains(clean, ".") {
		out[strings.ToLower(clean)] = true
	}
}

func extractSetupScriptPaths(setupCmds []repoconfig.Command) map[string]bool {
	out := map[string]bool{}
	splitShell := func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '\r', ';', '&', '|', '(', ')', '"', '\'', '`':
			return true
		}
		return false
	}
	for _, argv := range setupCmds {
		for i, tok := range argv {
			if i > 0 && isShellCFlag(argv[i-1]) {
				for _, sub := range strings.FieldsFunc(tok, splitShell) {
					addRelativeScriptToken(out, sub)
				}
				continue
			}
			addRelativeScriptToken(out, tok)
		}
	}
	return out
}
