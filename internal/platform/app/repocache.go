package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// RepoCache keeps the repositories a personal access token reaches, so the
// listing, which for a token on all of an organization's repositories runs to
// thousands, is fetched once and not on every sync.
type RepoCache struct {
	Path string
}

const repoCacheVersion = 2

type cachedRepos struct {
	Version  int             `json:"version,omitempty"`
	Owner    string          `json:"owner"`
	API      string          `json:"api"`
	TokenKey string          `json:"token_key,omitempty"`
	Fetched  time.Time       `json:"fetched"`
	Repos    []InstalledRepo `json:"repos"`
}

func tokenDigest(token string) string {
	if token == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("agy-sdlc/repo-cache:" + token))
	return hex.EncodeToString(sum[:])
}

// RepoCachePath is where the token's repositories are cached: beside the
// login, tied to that login file's name so distinct login files never share
// one listing.
func (c Config) RepoCachePath() string {
	return RepoCachePathFor(c.LoginPath())
}

// RepoCachePathFor returns the repository-cache file path associated with a
// login file path. Standard per-account login files github-user-<id>.json map
// to adjacent token-repos-<id>.json caches.
func RepoCachePathFor(loginPath string) string {
	base := strings.TrimSuffix(filepath.Base(loginPath), ".json")
	if base == "" || base == "github-user" {
		return filepath.Join(filepath.Dir(loginPath), "token-repos.json")
	}
	if id, ok := strings.CutPrefix(base, "github-user-"); ok && ValidAccountID(id) {
		return filepath.Join(filepath.Dir(loginPath), "token-repos-"+id+".json")
	}
	sum := sha256.Sum256([]byte(filepath.Clean(loginPath)))
	return filepath.Join(filepath.Dir(loginPath), "token-repos-"+hex.EncodeToString(sum[:6])+".json")
}

// Load returns the cached repositories when they were listed for the owner
// and token on the API given.
func (r RepoCache) Load(owner, api, token string) ([]InstalledRepo, bool) {
	want := tokenDigest(token)
	if want == "" {
		return nil, false
	}
	info, err := os.Lstat(r.Path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return nil, false
	}
	b, err := os.ReadFile(r.Path)
	if err != nil {
		return nil, false
	}
	var c cachedRepos
	if json.Unmarshal(b, &c) != nil || c.Version != repoCacheVersion || !strings.EqualFold(c.Owner, owner) || c.API != api || c.TokenKey != want {
		return nil, false
	}
	return c.Repos, true
}

// Save replaces the cache with repos, listed for the owner and token on the
// API given.
func (r RepoCache) Save(owner, api, token string, repos []InstalledRepo) error {
	b, err := json.Marshal(cachedRepos{Version: repoCacheVersion, Owner: owner, API: api, TokenKey: tokenDigest(token), Fetched: time.Now().UTC(), Repos: repos})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.Path), layout.DirMode); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.Path), ".token-repos-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, r.Path)
	}
	if werr != nil {
		os.Remove(tmp)
		return fmt.Errorf("caching the token's repositories: %w", werr)
	}
	return nil
}

// Clear drops the cache, so the next listing asks GitHub.
func (r RepoCache) Clear() error {
	if err := os.Remove(r.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
