package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Sentinel errors returned when resolving accounts in a Registry.
var (
	ErrNoAccounts      = errors.New("no GitHub accounts configured")
	ErrAccountRequired = errors.New("multiple GitHub accounts configured; specify --account")
	ErrUnboundAccount  = errors.New("no GitHub account bound")
	ErrUnknownAccount  = errors.New("unknown GitHub account")
)

var slugNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// ValidAccountID reports whether id is a valid filename-safe GitHub account ID
// matching ^[a-z0-9][a-z0-9-]{0,31}$.
func ValidAccountID(id string) bool {
	return repoconfig.ValidAccountID(id)
}

// SuggestAccountID derives a default filename-safe account ID of the form
// <owner>-<mode> (e.g., alice-acme-app, alice-token) bounded to 32 characters.
func SuggestAccountID(owner, authMode string) string {
	mode := AuthApp
	if authMode == AuthToken {
		mode = AuthToken
	}
	base := slugNonAlnum.ReplaceAllString(strings.ToLower(strings.TrimSpace(owner)), "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = "github"
	}
	suffix := "-" + mode
	limit := 32 - len(suffix)
	if len(base) > limit {
		base = strings.TrimRight(base[:limit], "-")
	}
	if base == "" {
		base = "github"
	}
	return base + suffix
}

// AccountsDir returns the accounts directory adjacent to appPath.
func AccountsDir(appPath string) string {
	return filepath.Join(filepath.Dir(appPath), "accounts")
}

// AccountPath returns the config file path for account id beside appPath.
func AccountPath(appPath, id string) string {
	return filepath.Join(AccountsDir(appPath), id+".json")
}

// Account holds one GitHub account's configuration in accounts/<id>.json beside
// github-app.json. ReviewBots, MaxRounds, and CapLabel optionally override the
// shared defaults in github-app.json.
type Account struct {
	ID           string   `json:"id"`
	AuthMode     string   `json:"auth_mode,omitempty"`
	ClientID     string   `json:"client_id,omitempty"`
	Owner        string   `json:"owner"`
	Login        string   `json:"login,omitempty"`
	CommitAuthor string   `json:"commit_author,omitempty"`
	API          string   `json:"api,omitempty"`
	Web          string   `json:"web,omitempty"`
	ReviewBots   []string `json:"review_bots,omitempty"`
	MaxRounds    int      `json:"max_rounds,omitempty"`
	CapLabel     string   `json:"cap_label,omitempty"`
}

// IsTokenAuth reports whether a uses a personal access token rather than a
// GitHub App.
func (a Account) IsTokenAuth() bool {
	return a.AuthMode == AuthToken
}

// LoginPath returns the login file path for a with any leading ~/ expanded.
func (a Account) LoginPath() string {
	if a.Login == "" {
		return ExpandHome(DefaultLoginFor(a.ID))
	}
	return ExpandHome(a.Login)
}

// GitHubApp returns the device-flow / token verification endpoints for a.
func (a Account) GitHubApp() githubauth.App {
	return githubauth.App{ClientID: a.ClientID, Web: a.Web, API: a.API}
}

// Resolve merges a with global defaults d into a resolved Config carrying AccountID.
func (a Account) Resolve(d Defaults) Config {
	cfg := Config{
		AccountID:    a.ID,
		AuthMode:     a.AuthMode,
		ClientID:     a.ClientID,
		Login:        a.Login,
		Owner:        a.Owner,
		ReviewBots:   slices.Clone(d.ReviewBots),
		MaxRounds:    d.MaxRounds,
		CapLabel:     d.CapLabel,
		CommitAuthor: a.CommitAuthor,
		API:          a.API,
		Web:          a.Web,
	}
	if cfg.AuthMode == "" {
		cfg.AuthMode = AuthApp
	}
	if cfg.CommitAuthor == "" {
		if cfg.AuthMode == AuthToken {
			cfg.CommitAuthor = "owner"
		} else {
			cfg.CommitAuthor = "bot"
		}
	}
	if a.ReviewBots != nil {
		cfg.ReviewBots = slices.Clone(a.ReviewBots)
	}
	if a.MaxRounds != 0 {
		cfg.MaxRounds = a.MaxRounds
	}
	if cfg.MaxRounds == 0 {
		cfg.MaxRounds = DefaultMaxRounds
	}
	if a.CapLabel != "" {
		cfg.CapLabel = a.CapLabel
	}
	if cfg.CapLabel == "" {
		cfg.CapLabel = DefaultCapLabel
	}
	return cfg
}

// LoadAccount reads and validates one account file at path, rejecting symlinks
// and filename/ID mismatches.
func LoadAccount(path string) (Account, error) {
	b, fileID, err := readRegularAccountFile(path)
	if err != nil {
		return Account{}, err
	}
	return ParseAccount(b, fileID, path)
}

// ParseAccount parses and validates an account JSON payload b. When expectedID
// is non-empty, the parsed account's id must match expectedID.
func ParseAccount(b []byte, expectedID, path string) (Account, error) {
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return Account{}, fmt.Errorf("%s holds what looks like a credential (%s)", path, strings.Join(found, ", "))
	}
	var a Account
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Account{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if dec.More() {
		return Account{}, fmt.Errorf("parse %s: more than one JSON value", path)
	}
	if a.AuthMode == "" {
		a.AuthMode = AuthApp
	}
	if a.CommitAuthor == "" {
		if a.AuthMode == AuthToken {
			a.CommitAuthor = "owner"
		} else {
			a.CommitAuthor = "bot"
		}
	}
	var errs []error
	if !ValidAccountID(a.ID) {
		errs = append(errs, errors.New("id must match ^[a-z0-9][a-z0-9-]{0,31}$"))
	} else if expectedID != "" && a.ID != expectedID {
		errs = append(errs, fmt.Errorf("id %q does not match filename %q", a.ID, expectedID+".json"))
	}
	if a.AuthMode != AuthApp && a.AuthMode != AuthToken {
		errs = append(errs, errors.New("auth_mode must be app or token"))
	}
	if a.AuthMode == AuthApp && (a.ClientID == "" || a.Owner == "") {
		errs = append(errs, errors.New("client_id and owner are required"))
	} else if a.AuthMode == AuthToken && a.Owner == "" {
		errs = append(errs, errors.New("owner is required"))
	}
	if a.ClientID != "" && invalidClientID(a.ClientID) {
		errs = append(errs, errors.New("client_id isn't a valid GitHub App client ID"))
	}
	if a.Owner != "" && (!ghname.IsLogin(a.Owner) || len(secretscan.Found(a.Owner)) > 0) {
		errs = append(errs, errors.New("owner isn't a GitHub login"))
	}
	if a.CommitAuthor != "bot" && a.CommitAuthor != "owner" {
		errs = append(errs, errors.New("commit_author must be bot or owner"))
	}
	if a.MaxRounds != 0 && (a.MaxRounds < MinMaxRounds || a.MaxRounds > MaxMaxRounds) {
		errs = append(errs, fmt.Errorf("max_rounds %d must be between %d and %d", a.MaxRounds, MinMaxRounds, MaxMaxRounds))
	}
	if a.CapLabel != "" {
		if err := checkLabel(a.CapLabel); err != nil {
			errs = append(errs, fmt.Errorf("cap_label %w", err))
		}
	}
	for _, bot := range a.ReviewBots {
		if err := checkReviewBot(bot); err != nil {
			errs = append(errs, fmt.Errorf("review_bots: %w", err))
		}
	}
	for name, u := range map[string]string{"web": a.Web, "api": a.API} {
		if err := secureURL(u); err != nil {
			errs = append(errs, fmt.Errorf("%s %w", name, err))
		}
	}
	return a, errors.Join(errs...)
}

func invalidClientID(id string) bool {
	return strings.TrimSpace(id) != id || strings.ContainsAny(id, " \"\\/") || githubauth.IsFineGrainedToken(id) || len(secretscan.Found(id)) > 0
}

func readRegularAccountFile(path string) ([]byte, string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, "", fmt.Errorf("read account config %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("account config %s must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("account config %s is not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("read account config %s: %w", path, err)
	}
	base := filepath.Base(path)
	fileID := strings.TrimSuffix(base, ".json")
	if fileID == base {
		fileID = ""
	}
	return b, fileID, nil
}

// LoginAppFor reads what logging in needs from the account config at path:
// the App's client ID, where GitHub is, and the login file path. With
// ErrNoClientID, it still returns the rest.
func LoginAppFor(path string) (githubauth.App, string, error) {
	b, fileID, err := readRegularAccountFile(path)
	if err != nil {
		return githubauth.App{}, "", err
	}
	var a Account
	if err := json.Unmarshal(b, &a); err != nil {
		return githubauth.App{}, "", fmt.Errorf("parse %s: %w", path, err)
	}
	if a.ID == "" {
		a.ID = fileID
	}
	for name, u := range map[string]string{"web": a.Web, "api": a.API} {
		if err := secureURL(u); err != nil {
			return githubauth.App{}, "", fmt.Errorf("%s: %s %w", path, name, err)
		}
	}
	if a.AuthMode != AuthToken && a.ClientID == "" {
		return a.GitHubApp(), a.LoginPath(), fmt.Errorf("%s has %w", path, ErrNoClientID)
	}
	return a.GitHubApp(), a.LoginPath(), nil
}

// LoginFileFor returns the login file path named by the account config at path,
// or DefaultLoginFor(<id>) when login is omitted or the file does not exist.
func LoginFileFor(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		fileID := strings.TrimSuffix(filepath.Base(path), ".json")
		if ValidAccountID(fileID) {
			return ExpandHome(DefaultLoginFor(fileID)), nil
		}
		return ExpandHome(DefaultLogin), nil
	}
	if err != nil {
		return "", fmt.Errorf("read account config %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("account config %s must not be a symlink", path)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("account config %s is not a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read account config %s: %w", path, err)
	}
	var a Account
	if err := json.Unmarshal(b, &a); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	if a.ID == "" {
		a.ID = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	return a.LoginPath(), nil
}

// Registry holds the global GitHub defaults and all configured accounts loaded
// from accounts/*.json beside github-app.json.
type Registry struct {
	Defaults Defaults
	Accounts map[string]Account
	Order    []string
}

// LoadRegistry reads global defaults from appPath and every account config in
// accounts/*.json beside appPath. It rejects symlinks in accounts/ or its
// entries, invalid account IDs, filename/ID mismatches, duplicate IDs, and
// credential-shaped values.
func LoadRegistry(appPath string) (Registry, error) {
	defs, err := LoadDefaults(appPath)
	if err != nil {
		return Registry{}, err
	}
	reg := Registry{
		Defaults: defs,
		Accounts: map[string]Account{},
	}
	dir := AccountsDir(appPath)
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return reg, nil
	}
	if err != nil {
		return Registry{}, fmt.Errorf("read accounts dir %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Registry{}, fmt.Errorf("accounts dir %s must not be a symlink", dir)
	}
	if !info.IsDir() {
		return Registry{}, fmt.Errorf("accounts path %s is not a directory", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Registry{}, fmt.Errorf("read accounts dir %s: %w", dir, err)
	}
	seenLower := map[string]string{}
	for _, en := range entries {
		name := en.Name()
		fullPath := filepath.Join(dir, name)
		fi, lerr := os.Lstat(fullPath)
		if lerr != nil {
			return Registry{}, fmt.Errorf("stat %s: %w", fullPath, lerr)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return Registry{}, fmt.Errorf("account entry %s must not be a symlink", fullPath)
		}
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		if !fi.Mode().IsRegular() {
			return Registry{}, fmt.Errorf("account config %s is not a regular file", fullPath)
		}
		fileID := strings.TrimSuffix(name, ".json")
		if !ValidAccountID(fileID) {
			return Registry{}, fmt.Errorf("account filename %s has invalid account id %q (must match ^[a-z0-9][a-z0-9-]{0,31}$)", fullPath, fileID)
		}
		b, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			return Registry{}, fmt.Errorf("read account config %s: %w", fullPath, rerr)
		}
		acct, perr := ParseAccount(b, fileID, fullPath)
		if perr != nil {
			return Registry{}, fmt.Errorf("account %s: %w", fileID, perr)
		}
		low := strings.ToLower(acct.ID)
		if prev, dup := seenLower[low]; dup {
			return Registry{}, fmt.Errorf("duplicate account id %q (already defined in %s)", acct.ID, prev)
		}
		seenLower[low] = fullPath
		reg.Accounts[acct.ID] = acct
		reg.Order = append(reg.Order, acct.ID)
	}
	sort.Strings(reg.Order)
	return reg, nil
}

// AccountIDs returns a copy of all configured account IDs in sorted order.
func (r Registry) AccountIDs() []string {
	return slices.Clone(r.Order)
}

// AllConfigs returns the resolved Config for every configured account in sorted
// ID order.
func (r Registry) AllConfigs() []Config {
	out := make([]Config, 0, len(r.Order))
	for _, id := range r.Order {
		out = append(out, r.Accounts[id].Resolve(r.Defaults))
	}
	return out
}

// DefaultAccountID returns the sole configured account ID when exactly one
// account exists. It fails closed with ErrNoAccounts when none exist or
// ErrAccountRequired when two or more exist.
func (r Registry) DefaultAccountID() (string, error) {
	switch len(r.Order) {
	case 0:
		return "", fmt.Errorf("%w: run agy-orchestrator init or agy-orchestrator account add", ErrNoAccounts)
	case 1:
		return r.Order[0], nil
	default:
		return "", fmt.Errorf("%w (%s)", ErrAccountRequired, strings.Join(r.Order, ", "))
	}
}

// ResolveAccount resolves accountID into a merged Config. It fails closed when
// accountID is empty or unknown without falling back across accounts.
func (r Registry) ResolveAccount(accountID string) (Config, error) {
	if accountID == "" {
		return Config{}, ErrUnboundAccount
	}
	a, ok := r.Accounts[accountID]
	if !ok {
		return Config{}, fmt.Errorf("%w: %s", ErrUnknownAccount, accountID)
	}
	return a.Resolve(r.Defaults), nil
}

// ResolveOrDefault resolves accountID, or the sole configured account when
// accountID is empty and exactly one account exists.
func (r Registry) ResolveOrDefault(accountID string) (Config, error) {
	if accountID == "" {
		id, err := r.DefaultAccountID()
		if err != nil {
			return Config{}, err
		}
		accountID = id
	}
	return r.ResolveAccount(accountID)
}

// ResolveForRepo resolves the bound GitHub account for ov. It fails closed when
// ov is flagged ambiguous, has no account bound, or references an unknown account.
func (r Registry) ResolveForRepo(ov RepoOverride) (Config, error) {
	if ov.Ambiguous {
		return Config{}, fmt.Errorf("%w: repo %s is visible to multiple GitHub accounts; bind one with agy-orchestrator repo set %s --account ID", ErrUnboundAccount, ov.Repo, ov.Repo)
	}
	if ov.Account == "" {
		return Config{}, fmt.Errorf("%w: repo %s has no bound GitHub account; bind one with agy-orchestrator repo set %s --account ID", ErrUnboundAccount, ov.Repo, ov.Repo)
	}
	return r.ResolveAccount(ov.Account)
}
