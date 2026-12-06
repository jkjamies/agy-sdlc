package repoconfig

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestResolveInstructionFiles(t *testing.T) {
	t.Parallel()

	t.Run("exact, case-insensitive, nested, symlink, deduplication, and rejections", func(t *testing.T) {
		checkout := t.TempDir()
		outside := t.TempDir()

		writeTestFile := func(dir, rel, content string) {
			t.Helper()
			full := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		writeTestFile(checkout, "AGENTS.md", "# Exact\n")
		writeTestFile(checkout, "docs/agents.md", "# Nested lowercase\n")
		writeTestFile(checkout, "real.md", "# Real target\n")
		writeTestFile(checkout, "realdir/nested.md", "# Nested in symlinked dir\n")
		writeTestFile(checkout, ".git/AGENTS.md", "# Must never resolve\n")
		writeTestFile(checkout, "sub/.GIT/AGENTS.md", "# Must never resolve\n")
		writeTestFile(outside, "secret.md", "# Outside secret\n")

		// Directory named AGENTS.md (must not match as regular file).
		if err := os.MkdirAll(filepath.Join(checkout, "dir-as-file", "AGENTS.md"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Benign leaf symlink inside checkout.
		if err := os.Symlink("real.md", filepath.Join(checkout, "LINK.md")); err != nil {
			t.Fatal(err)
		}
		// Benign directory symlink inside checkout.
		if err := os.Symlink("realdir", filepath.Join(checkout, "dirlink")); err != nil {
			t.Fatal(err)
		}
		// Escaping symlinks (absolute and relative).
		if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(checkout, "ABS_ESCAPE.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../"+filepath.Base(outside)+"/secret.md", filepath.Join(checkout, "REL_ESCAPE.md")); err != nil {
			t.Fatal(err)
		}
		// Symlink pointing into .git.
		if err := os.Symlink(".git/AGENTS.md", filepath.Join(checkout, "GIT_LINK.md")); err != nil {
			t.Fatal(err)
		}
		// Symlink cycle.
		if err := os.Symlink("cycle_b.md", filepath.Join(checkout, "cycle_a.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("cycle_a.md", filepath.Join(checkout, "cycle_b.md")); err != nil {
			t.Fatal(err)
		}

		got := ResolveInstructionFiles(checkout, []string{
			"",
			".",
			"./AGENTS.md",
			"agents.md", // deduplicated with AGENTS.md
			"Docs/AGENTS.md",
			"LINK.md",
			"dirlink/NESTED.md",
			"dir-as-file/AGENTS.md",
			"ABS_ESCAPE.md",
			"REL_ESCAPE.md",
			"GIT_LINK.md",
			"cycle_a.md",
			".git/AGENTS.md",
			"sub/.git/AGENTS.md",
			"../outside.md",
			"sub/../AGENTS.md",
			"/abs.md",
			`bad\path.md`,
			"bad\x00.md",
			"AGENTS.md/",
			"MISSING.md",
		})
		want := []string{"AGENTS.md", "docs/agents.md", "LINK.md", "dirlink/nested.md"}
		if !slices.Equal(got, want) {
			t.Fatalf("ResolveInstructionFiles() = %v, want %v", got, want)
		}
	})

	t.Run("lowercase root agents.md matched by uppercase AGENTS.md", func(t *testing.T) {
		checkout := t.TempDir()
		if err := os.WriteFile(filepath.Join(checkout, "agents.md"), []byte("# lowercase\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := ResolveInstructionFiles(checkout, []string{"AGENTS.md", "CLAUDE.md"})
		// On case-sensitive filesystems (Linux), fallback matches "agents.md".
		// On case-insensitive filesystems (macOS), exact Lstat matches the requested name.
		if len(got) != 1 || (got[0] != "agents.md" && got[0] != "AGENTS.md") {
			t.Fatalf("ResolveInstructionFiles(lowercase) = %v, want [agents.md] or [AGENTS.md]", got)
		}
	})

	t.Run("empty or missing checkout returns nil", func(t *testing.T) {
		if got := ResolveInstructionFiles("", []string{"AGENTS.md"}); got != nil {
			t.Fatalf("empty checkout = %v, want nil", got)
		}
		if got := ResolveInstructionFiles(t.TempDir(), nil); got != nil {
			t.Fatalf("empty files = %v, want nil", got)
		}
		if got := ResolveInstructionFiles(filepath.Join(t.TempDir(), "does-not-exist"), []string{"AGENTS.md"}); got != nil {
			t.Fatalf("missing checkout = %v, want nil", got)
		}
	})
}
