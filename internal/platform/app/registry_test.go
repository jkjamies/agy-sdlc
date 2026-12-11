package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultsLoadingAndValidation(t *testing.T) {
	d, err := LoadDefaults(writeConfig(t, `{}`))
	if err != nil {
		t.Fatalf("LoadDefaults({}) = %v", err)
	}
	if d.MaxRounds != DefaultMaxRounds || d.CapLabel != DefaultCapLabel || len(d.ReviewBots) != 0 {
		t.Fatalf("LoadDefaults({}) = %+v", d)
	}
	d, err = LoadDefaults(writeConfig(t, `{"review_bots":["coderabbitai[bot]"],"max_rounds":9,"cap_label":"review-needed"}`))
	if err != nil || d.MaxRounds != 9 || d.CapLabel != "review-needed" || len(d.ReviewBots) != 1 {
		t.Fatalf("LoadDefaults(custom) = %+v, %v", d, err)
	}
	secret := "github_" + "pat_defaultssecret1234567890"
	for name, body := range map[string]string{
		"unknown field":       `{"client_id":"Iv23test"}`,
		"max_rounds too high": `{"max_rounds":20}`,
		"max_rounds negative": `{"max_rounds":-1}`,
		"bad cap_label":       `{"cap_label":"line1\nline2"}`,
		"bad review_bot":      `{"review_bots":["bad bot"]}`,
		"secret in defaults":  `{"cap_label":"` + secret + `"}`,
		"trailing json":       `{} {}`,
	} {
		_, err := LoadDefaults(writeConfig(t, body))
		if err == nil {
			t.Errorf("LoadDefaults(%s) succeeded; want error", name)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("LoadDefaults(%s) echoed secret: %v", name, err)
		}
	}
}

func TestAccountIDValidationAndSuggestion(t *testing.T) {
	for _, good := range []string{"a", "0", "alice-acme-app", "bob-token", strings.Repeat("a", 32)} {
		if !ValidAccountID(good) {
			t.Errorf("ValidAccountID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", "-a", "Alice", "alice_app", "a.b", "../a", strings.Repeat("a", 33)} {
		if ValidAccountID(bad) {
			t.Errorf("ValidAccountID(%q) = true, want false", bad)
		}
	}
	if got := SuggestAccountID("Alice_Acme", AuthApp); got != "alice-acme-app" {
		t.Errorf("SuggestAccountID(Alice_Acme, app) = %q, want alice-acme-app", got)
	}
	if got := SuggestAccountID("Monalisa", AuthToken); got != "monalisa-token" {
		t.Errorf("SuggestAccountID(Monalisa, token) = %q, want monalisa-token", got)
	}
	longOwner := strings.Repeat("abcdefghij", 4)
	if got := SuggestAccountID(longOwner, AuthToken); !ValidAccountID(got) || !strings.HasSuffix(got, "-token") {
		t.Errorf("SuggestAccountID(long) = %q, want valid id with -token suffix", got)
	}
	if got := SuggestAccountID("---", ""); !ValidAccountID(got) {
		t.Errorf("SuggestAccountID(---) = %q, want valid id", got)
	}
}

func TestLoadRegistryInheritanceResolutionAndGuards(t *testing.T) {
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{"review_bots":["coderabbitai[bot]"],"max_rounds":7,"cap_label":"owner-review"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Missing accounts directory yields an empty registry.
	emptyReg, err := LoadRegistry(appPath)
	if err != nil || len(emptyReg.Order) != 0 {
		t.Fatalf("LoadRegistry(no accounts dir) = %+v, %v", emptyReg, err)
	}
	if _, err := emptyReg.DefaultAccountID(); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("DefaultAccountID(empty) = %v, want ErrNoAccounts", err)
	}
	if _, err := emptyReg.ResolveOrDefault(""); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("ResolveOrDefault(empty) = %v, want ErrNoAccounts", err)
	}

	writeAccountFile(t, dir, "alice-app", `{"id":"alice-app","client_id":"Iv23liALICE","owner":"alice"}`)
	singleReg, err := LoadRegistry(appPath)
	if err != nil || len(singleReg.Order) != 1 {
		t.Fatalf("LoadRegistry(single) = %+v, %v", singleReg, err)
	}
	if id, err := singleReg.DefaultAccountID(); err != nil || id != "alice-app" {
		t.Fatalf("DefaultAccountID(single) = %q, %v", id, err)
	}
	if ac, err := singleReg.ResolveOrDefault(""); err != nil || ac.AccountID != "alice-app" || ac.MaxRounds != 7 || ac.CapLabel != "owner-review" || len(ac.ReviewBots) != 1 {
		t.Fatalf("ResolveOrDefault(single) = %+v, %v", ac, err)
	}

	// Second account overrides defaults.
	writeAccountFile(t, dir, "bob-token", `{"id":"bob-token","auth_mode":"token","owner":"bob_emu","max_rounds":3,"cap_label":"manual","review_bots":["other[bot]"]}`)
	reg, err := LoadRegistry(appPath)
	if err != nil {
		t.Fatalf("LoadRegistry(multi) = %v", err)
	}
	if !slices.Equal(reg.AccountIDs(), []string{"alice-app", "bob-token"}) {
		t.Fatalf("AccountIDs() = %v", reg.AccountIDs())
	}
	if all := reg.AllConfigs(); len(all) != 2 || all[0].AccountID != "alice-app" || all[1].AccountID != "bob-token" {
		t.Fatalf("AllConfigs() = %+v", all)
	}
	bob, err := reg.ResolveAccount("bob-token")
	if err != nil || bob.MaxRounds != 3 || bob.CapLabel != "manual" || !slices.Equal(bob.ReviewBots, []string{"other[bot]"}) || bob.CommitAuthor != "owner" {
		t.Fatalf("ResolveAccount(bob-token) = %+v, %v", bob, err)
	}
	if _, err := reg.DefaultAccountID(); !errors.Is(err, ErrAccountRequired) {
		t.Fatalf("DefaultAccountID(multi) = %v, want ErrAccountRequired", err)
	}
	if _, err := reg.ResolveOrDefault(""); !errors.Is(err, ErrAccountRequired) {
		t.Fatalf("ResolveOrDefault(multi empty) = %v, want ErrAccountRequired", err)
	}
	if _, err := reg.ResolveAccount(""); !errors.Is(err, ErrUnboundAccount) {
		t.Fatalf("ResolveAccount(empty) = %v, want ErrUnboundAccount", err)
	}
	if _, err := reg.ResolveAccount("missing"); !errors.Is(err, ErrUnknownAccount) {
		t.Fatalf("ResolveAccount(missing) = %v, want ErrUnknownAccount", err)
	}
	if _, err := reg.ResolveForRepo(RepoOverride{Repo: "web"}); !errors.Is(err, ErrUnboundAccount) {
		t.Fatalf("ResolveForRepo(unbound) = %v, want ErrUnboundAccount", err)
	}
	if _, err := reg.ResolveForRepo(RepoOverride{Repo: "web", Ambiguous: true, Off: true}); !errors.Is(err, ErrUnboundAccount) {
		t.Fatalf("ResolveForRepo(ambiguous) = %v, want ErrUnboundAccount", err)
	}
	if ac, err := reg.ResolveForRepo(RepoOverride{Repo: "web", Account: "alice-app"}); err != nil || ac.AccountID != "alice-app" {
		t.Fatalf("ResolveForRepo(alice-app) = %+v, %v", ac, err)
	}
}

func TestLoadRegistryRejectsMismatchAndSymlinks(t *testing.T) {
	// Filename / ID mismatch.
	dir := t.TempDir()
	appPath := filepath.Join(dir, "github-app.json")
	if err := os.WriteFile(appPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeAccountFile(t, dir, "alice-app", `{"id":"other-app","client_id":"Iv23test","owner":"alice"}`)
	if _, err := LoadRegistry(appPath); err == nil || !strings.Contains(err.Error(), "does not match filename") {
		t.Fatalf("LoadRegistry(id mismatch) = %v; want mismatch error", err)
	}

	// Symlink account file.
	dir2 := t.TempDir()
	appPath2 := filepath.Join(dir2, "github-app.json")
	if err := os.WriteFile(appPath2, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir2, "outside.json")
	if err := os.WriteFile(target, []byte(`{"id":"sym-app","client_id":"Iv23test","owner":"alice"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(AccountsDir(appPath2), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, AccountPath(appPath2, "sym-app")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(appPath2); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("LoadRegistry(symlink file) = %v; want symlink error", err)
	}

	// Symlink accounts directory.
	dir3 := t.TempDir()
	appPath3 := filepath.Join(dir3, "github-app.json")
	if err := os.WriteFile(appPath3, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	realAccts := filepath.Join(dir3, "real-accounts")
	if err := os.MkdirAll(realAccts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realAccts, AccountsDir(appPath3)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(appPath3); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("LoadRegistry(symlink dir) = %v; want symlink error", err)
	}
}

func TestRepoOverrideAccountAndAmbiguousValidation(t *testing.T) {
	if err := (RepoOverride{Repo: "web", Account: "alice-app", FullName: "org/web"}).Validate(); err != nil {
		t.Fatalf("Validate(valid) = %v", err)
	}
	if err := (RepoOverride{Repo: "web", Account: "BAD_ID"}).Validate(); err == nil || !strings.Contains(err.Error(), "account") {
		t.Fatalf("Validate(bad account) = %v", err)
	}
	if err := (RepoOverride{Repo: "web", Ambiguous: true, Off: false}).Validate(); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("Validate(ambiguous on) = %v", err)
	}
	if err := (RepoOverride{Repo: "web", Ambiguous: true, Off: true, Account: "alice-app"}).Validate(); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("Validate(ambiguous bound) = %v", err)
	}
	if err := (RepoOverride{Repo: "web", Ambiguous: true, Off: true}).Validate(); err != nil {
		t.Fatalf("Validate(ambiguous off unbound) = %v", err)
	}
}

func TestAccountMethodsResolveDefaultsAndParseEdges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Direct Account methods and Resolve() default-filling when fields are omitted.
	rawApp := Account{ID: "raw-app", ClientID: "Iv23raw", Owner: "alice", API: "https://api.github.com", Web: "https://github.com"}
	if rawApp.IsTokenAuth() {
		t.Fatal("rawApp.IsTokenAuth() = true, want false")
	}
	if got := rawApp.LoginPath(); got != ExpandHome(DefaultLoginFor("raw-app")) {
		t.Fatalf("rawApp.LoginPath() = %q, want default per-account login", got)
	}
	if ga := rawApp.GitHubApp(); ga.ClientID != "Iv23raw" || ga.API != "https://api.github.com" || ga.Web != "https://github.com" {
		t.Fatalf("rawApp.GitHubApp() = %+v", ga)
	}
	resApp := rawApp.Resolve(Defaults{})
	if resApp.AuthMode != AuthApp || resApp.CommitAuthor != "bot" || resApp.MaxRounds != DefaultMaxRounds || resApp.CapLabel != DefaultCapLabel {
		t.Fatalf("rawApp.Resolve(empty Defaults) = %+v", resApp)
	}
	if ga := resApp.GitHubApp(); ga.ClientID != "Iv23raw" || ga.API != "https://api.github.com" {
		t.Fatalf("Config.GitHubApp() = %+v", ga)
	}

	rawTok := Account{ID: "raw-tok", AuthMode: AuthToken, Owner: "bob", Login: "~/custom-bob.json"}
	if !rawTok.IsTokenAuth() {
		t.Fatal("rawTok.IsTokenAuth() = false, want true")
	}
	if got := rawTok.LoginPath(); got != ExpandHome("~/custom-bob.json") {
		t.Fatalf("rawTok.LoginPath() = %q", got)
	}
	resTok := rawTok.Resolve(Defaults{})
	if resTok.CommitAuthor != "owner" || resTok.MaxRounds != DefaultMaxRounds || resTok.CapLabel != DefaultCapLabel {
		t.Fatalf("rawTok.Resolve(empty Defaults) = %+v", resTok)
	}

	// ParseAccount edge validation cases.
	for name, body := range map[string]string{
		"trailing json":        `{"id":"a","client_id":"Iv23test","owner":"alice"} {}`,
		"invalid id":           `{"id":"BAD_ID","client_id":"Iv23test","owner":"alice"}`,
		"token missing owner":  `{"id":"a","auth_mode":"token"}`,
		"bad client id spaces": `{"id":"a","client_id":"Iv23 bad","owner":"alice"}`,
		"bad cap_label":        `{"id":"a","client_id":"Iv23test","owner":"alice","cap_label":"line1\nline2"}`,
		"bad review_bots":      `{"id":"a","client_id":"Iv23test","owner":"alice","review_bots":["bad bot"]}`,
	} {
		if _, err := ParseAccount([]byte(body), "", "test.json"); err == nil {
			t.Errorf("ParseAccount(%s) succeeded; want error", name)
		}
	}

	// LoadAccount file-level errors: missing, symlink, directory, and non-.json file.
	dir := t.TempDir()
	if _, err := LoadAccount(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("LoadAccount(missing) succeeded; want error")
	}
	subDir := filepath.Join(dir, "sub.json")
	if err := os.Mkdir(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAccount(subDir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("LoadAccount(dir) = %v; want regular file error", err)
	}
	plain := filepath.Join(dir, "alice-app.txt")
	if err := os.WriteFile(plain, []byte(`{"id":"alice-app","client_id":"Iv23test","owner":"alice"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if acct, err := LoadAccount(plain); err != nil || acct.ID != "alice-app" {
		t.Errorf("LoadAccount(non-.json regular file) = %+v, %v", acct, err)
	}
	sym := filepath.Join(dir, "sym.json")
	if err := os.Symlink(plain, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAccount(sym); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("LoadAccount(symlink) = %v; want symlink error", err)
	}

	// LoginAppFor and LoginFileFor edge cases.
	if _, _, err := LoginAppFor(filepath.Join(dir, "absent.json")); err == nil {
		t.Error("LoginAppFor(absent) succeeded; want error")
	}
	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoginAppFor(badJSON); err == nil {
		t.Error("LoginAppFor(bad json) succeeded; want error")
	}
	noIDTok := filepath.Join(dir, "tok-acct.json")
	if err := os.WriteFile(noIDTok, []byte(`{"auth_mode":"token","owner":"bob"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, lp, err := LoginAppFor(noIDTok); err != nil || lp != ExpandHome(DefaultLoginFor("tok-acct")) {
		t.Errorf("LoginAppFor(token without id) = %q, %v", lp, err)
	}
	if lp, err := LoginFileFor(noIDTok); err != nil || lp != ExpandHome(DefaultLoginFor("tok-acct")) {
		t.Errorf("LoginFileFor(without id) = %q, %v", lp, err)
	}
	if lp, err := LoginFileFor(filepath.Join(dir, "BAD_ID.json")); err != nil || lp != ExpandHome(DefaultLogin) {
		t.Errorf("LoginFileFor(missing invalid id) = %q, %v; want DefaultLogin", lp, err)
	}
	if _, err := LoginFileFor(sym); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("LoginFileFor(symlink) = %v; want symlink error", err)
	}
}

func TestLoadRegistryErrorBranchesAndNonJSONSkipping(t *testing.T) {
	// Missing github-app.json fails LoadDefaults.
	if _, err := LoadRegistry(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("LoadRegistry(missing appPath) succeeded; want error")
	}

	// accounts path is a regular file, not a directory.
	dir1 := t.TempDir()
	appPath1 := filepath.Join(dir1, "github-app.json")
	if err := os.WriteFile(appPath1, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(AccountsDir(appPath1), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(appPath1); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("LoadRegistry(accounts is file) = %v; want not a directory error", err)
	}

	// Dotfiles and non-.json files in accounts/ are ignored while valid accounts load.
	dir2 := t.TempDir()
	appPath2 := filepath.Join(dir2, "github-app.json")
	if err := os.WriteFile(appPath2, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeAccountFile(t, dir2, "alice-app", `{"id":"alice-app","client_id":"Iv23test","owner":"alice"}`)
	if err := os.WriteFile(filepath.Join(AccountsDir(appPath2), ".hidden.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(AccountsDir(appPath2), "README.txt"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(appPath2)
	if err != nil || !slices.Equal(reg.AccountIDs(), []string{"alice-app"}) {
		t.Fatalf("LoadRegistry(with dotfile/txt) = %+v, %v", reg, err)
	}

	// Directory named foo.json in accounts/ is rejected.
	if err := os.Mkdir(filepath.Join(AccountsDir(appPath2), "bad-dir.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(appPath2); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("LoadRegistry(dir.json) = %v; want not a regular file", err)
	}
	if err := os.Remove(filepath.Join(AccountsDir(appPath2), "bad-dir.json")); err != nil {
		t.Fatal(err)
	}

	// Invalid account filename in accounts/ is rejected.
	if err := os.WriteFile(filepath.Join(AccountsDir(appPath2), "BAD_NAME.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegistry(appPath2); err == nil || !strings.Contains(err.Error(), "invalid account id") {
		t.Fatalf("LoadRegistry(BAD_NAME.json) = %v; want invalid account id", err)
	}
}
