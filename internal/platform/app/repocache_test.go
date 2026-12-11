package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestARepoCacheKeepsOnlyWhatItCanTrust(t *testing.T) {
	dir := t.TempDir()
	c := RepoCache{Path: filepath.Join(dir, "secrets", "token-repos.json")}
	if _, ok := c.Load("jkjamies", "https://api.github.com", "github_pat_a"); ok {
		t.Fatal("an absent cache answered")
	}
	repos := []InstalledRepo{{FullName: "o/r", CloneURL: "git@github.com:o/r.git", DefaultBranch: "main", Private: true}}
	if err := c.Save("jkjamies", "https://api.github.com", "github_pat_a", repos); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(c.Path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the cache = %v, %v; want it readable by the owner alone", fi, err)
	}
	raw, err := os.ReadFile(c.Path)
	if err != nil || strings.Contains(string(raw), "github_pat_a") {
		t.Fatalf("cache file = %q, %v; must never contain the raw token", raw, err)
	}
	if got, ok := c.Load("JKJamies", "https://api.github.com", "github_pat_a"); !ok || len(got) != 1 || got[0] != repos[0] {
		t.Fatalf("Load() = %+v, %v; want what was saved, whatever the login's case", got, ok)
	}
	// Legacy v1 cache entries without version: 2 must miss so SSH clone URLs refresh to HTTPS.
	legacy := `{"owner":"jkjamies","api":"https://api.github.com","token_key":"` + tokenDigest("github_pat_a") + `","repos":[{"full_name":"o/r","clone_url":"git@github.com:o/r.git","default_branch":"main"}]}`
	if err := os.WriteFile(c.Path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Load("jkjamies", "https://api.github.com", "github_pat_a"); ok {
		t.Fatal("legacy v1 repo cache should be invalidated")
	}
	if err := c.Save("jkjamies", "https://api.github.com", "github_pat_a", repos); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Load("jkjamies", "https://api.github.com", "github_pat_b"); ok {
		t.Fatal("another token read the previous token's cached repositories")
	}
	defCache := (Config{Login: filepath.Join(dir, "secrets", "github-user.json")}).RepoCachePath()
	altCache := (Config{Login: filepath.Join(dir, "secrets", "second-user.json")}).RepoCachePath()
	acctCache := (Config{Login: filepath.Join(dir, "secrets", "github-user-alice-token.json")}).RepoCachePath()
	if defCache == altCache || filepath.Base(defCache) != "token-repos.json" {
		t.Fatalf("RepoCachePath() = %q vs %q; want distinct cache files for distinct login files", defCache, altCache)
	}
	if filepath.Base(acctCache) != "token-repos-alice-token.json" {
		t.Fatalf("RepoCachePath(per-account) = %q, want basename token-repos-alice-token.json", acctCache)
	}
	if err := os.WriteFile(c.Path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Load("jkjamies", "https://api.github.com", "github_pat_a"); ok {
		t.Error("a broken cache answered")
	}
	if err := c.Clear(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := RepoCache{Path: filepath.Join(dir, "file", "token-repos.json")}
	if err := blocked.Save("jkjamies", "https://api.github.com", "github_pat_a", repos); err == nil {
		t.Error("Save() under a file succeeded")
	}
	full := filepath.Join(dir, "full")
	if err := os.MkdirAll(filepath.Join(full, "token-repos.json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (RepoCache{Path: filepath.Join(full, "token-repos.json")}).Clear(); err == nil {
		t.Error("Clear() of a folder that isn't empty succeeded")
	}
	if err := (RepoCache{Path: filepath.Join(full, "token-repos.json")}).Save("jkjamies", "", "github_pat_a", repos); err == nil {
		t.Error("Save() over a folder succeeded")
	}
}
