package app

import (
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"testing"
)

func TestGitHubRepo(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:jkjamies/KodalityWasm.git":       "jkjamies/KodalityWasm",
		"https://github.com/jkjamies/agy-sdlc":           "jkjamies/agy-sdlc",
		"https://github.com/jkjamies/agy-sdlc.git":       "jkjamies/agy-sdlc",
		"ssh://git@github.com/jkjamies/Omnivore.git":     "jkjamies/Omnivore",
		"https://github.com.evil.example/jkjamies/x.git": "",
		"git@gitlab.com:jkjamies/x.git":                  "",
		"https://github.com/jkjamies/x/../../y":          "",
		"https://github.com/../x":                        "",
	} {
		owner, repo, err := GitHubRepo(url)
		got := owner + "/" + repo
		if err != nil {
			got = ""
		}
		if got != want {
			t.Errorf("GitHubRepo(%q) = %q, want %q", url, got, want)
		}
	}
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAppConfig(t *testing.T) {
	// No key, and no secret of any kind: the login is a file of its own.
	c, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","review_bots":["coderabbitai[bot]"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRounds != 3 || c.CapLabel != "needs-human" || c.CommitAuthor != "bot" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if c.LoginPath() != ExpandHome(DefaultLogin) {
		t.Fatalf("LoginPath() = %q", c.LoginPath())
	}
	if c, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies_acme"}`)); err != nil || c.Owner != "jkjamies_acme" {
		t.Fatalf("Load() = %+v, %v; an enterprise's managed user can be the owner", c, err)
	}
	c, err = Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","login":"~/elsewhere/login.json","commit_author":"owner"}`))
	if err != nil || c.LoginPath() != ExpandHome("~/elsewhere/login.json") || c.CommitAuthor != "owner" {
		t.Fatalf("Load() = %+v, %v", c, err)
	}
}

func TestAppConfigChecksItsSettings(t *testing.T) {
	for name, body := range map[string]string{
		"no owner":             `{"client_id":"Iv23test"}`,
		"no client ID":         `{"owner":"jkjamies"}`,
		"an unknown author":    `{"client_id":"Iv23test","owner":"jkjamies","commit_author":"agent"}`,
		"a plain-http API":     `{"client_id":"Iv23test","owner":"jkjamies","api":"http://github.example.com"}`,
		"a plain-http login":   `{"client_id":"Iv23test","owner":"jkjamies","web":"http://github.example.com"}`,
		"a name for the owner": `{"client_id":"Iv23test","owner":"Mona Lisa"}`,
	} {
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTheGuardFindsTheOwnersCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	none := filepath.Join(t.TempDir(), "missing.json")
	login := filepath.Join(t.TempDir(), "github-user.json")
	if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none, login); !ok || got != login {
		t.Fatalf("ReadableSecret() = %q, %v; a login it is told of and can read must be found", got, ok)
	}
	if _, ok := ReadableSecret(none, filepath.Join(t.TempDir(), "absent.json")); ok {
		t.Fatal("a login that isn't there was found")
	}
	// The App config names the login.
	if _, ok := ReadableSecret(writeConfig(t, `{"login":"`+login+`"}`)); !ok {
		t.Error("ReadableSecret() missed the login the App config names")
	}
	// A private_key line left in it does nothing: no App key is a
	// credential of the owner's any more, so nothing looks for one.
	key := filepath.Join(t.TempDir(), "github-app.pem")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json")
	if got, ok := ReadableSecret(writeConfig(t, `{"login":"`+absent+`","private_key":"`+key+`"}`)); ok {
		t.Errorf("ReadableSecret() = %q; a leftover private_key names nothing to guard", got)
	}
	// And the default login, in this user's home.
	def := ExpandHome(DefaultLogin)
	if err := os.MkdirAll(filepath.Dir(def), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableSecret(none); !ok || got != def {
		t.Fatalf("ReadableSecret() = %q, %v; the default login must be found", got, ok)
	}
}

func TestATildeInTheConfigIsItsOwnersHome(t *testing.T) {
	// HOME says one thing; the config's owner, this user, has another home
	// in the user database. The login's path follows the owner.
	t.Setenv("HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(cfg, []byte(`{"login":"~/.agy-sdlc/secrets/github-user.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerHome(cfg); got != me.HomeDir {
		t.Fatalf("ownerHome() = %q, want the owner's home %q, not $HOME", got, me.HomeDir)
	}
	if got := expandFor("~/a/b.pem", "/Users/owner"); got != "/Users/owner/a/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
	if got := expandFor("/abs/b.pem", "/Users/owner"); got != "/abs/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
}

func TestALoginSendsNothingInTheClear(t *testing.T) {
	dir := t.TempDir()
	write := func(cfg string) string {
		p := filepath.Join(dir, "github-app.json")
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li"}`,
		`{"client_id": "Iv23li", "web": "https://github.com", "api": "https://api.github.com"}`,
		`{"client_id": "Iv23li", "web": "http://127.0.0.1:8080", "api": "http://localhost:8080"}`,
	} {
		if _, _, err := LoginApp(write(cfg)); err != nil {
			t.Errorf("LoginApp(%s) = %v", cfg, err)
		}
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li", "web": "http://github.example.com"}`,
		`{"client_id": "Iv23li", "api": "http://10.0.0.5"}`,
		`{"client_id": "Iv23li", "web": "github.com"}`,
		`{"web": "https://github.com"}`,
	} {
		if _, _, err := LoginApp(write(cfg)); err == nil {
			t.Errorf("LoginApp(%s) accepted it", cfg)
		}
	}
}

func TestTheLoginFileComesFromTheConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "github-app.json")
	if got, err := LoginFile(path); err != nil || got != ExpandHome(DefaultLogin) {
		t.Fatalf("LoginFile(missing) = %q, %v; without a config it is the default", got, err)
	}
	if err := os.WriteFile(path, []byte(`{"login":"~/logins/me.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(path); err != nil || got != ExpandHome("~/logins/me.json") {
		t.Fatalf("LoginFile() = %q, %v", got, err)
	}
	if _, file, err := LoginApp(path); err == nil || file != "" {
		t.Fatalf("LoginApp() = %q, %v; it still needs the client ID", file, err)
	}
	// A config that may name a file of its own, but can't be read, names
	// none: falling back on the default would act on another file.
	if err := os.WriteFile(path, []byte(`{"login":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(path); err == nil {
		t.Fatalf("LoginFile(unparsable) = %q", got)
	}
	// A directory can't be read as a file by anyone, root included.
	unreadable := filepath.Join(dir, "a-directory.json")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := LoginFile(unreadable); err == nil {
		t.Fatalf("LoginFile(unreadable) = %q", got)
	}
}

func TestEveryPlaceTheGuardLooksIsASecretToSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	login := filepath.Join(t.TempDir(), "github-user.json")
	told := filepath.Join(t.TempDir(), "owners-login.json")
	got := SecretPaths(writeConfig(t, `{"login":"`+login+`"}`), told, "")
	// Whether or not they exist yet: a sandbox profile is made before a
	// login may be.
	for _, want := range []string{told, login, ExpandHome(DefaultLogin)} {
		if !slices.Contains(got, want) {
			t.Errorf("SecretPaths() = %q; it leaves out %s", got, want)
		}
	}
	if slices.Contains(got, "") {
		t.Errorf("SecretPaths() = %q; an empty path names nothing", got)
	}
}

func TestALeftoverPrivateKeyLineIsIgnored(t *testing.T) {
	// An App config from before logins named a private key; the line does
	// nothing now, and the config still loads.
	if _, err := Load(writeConfig(t, `{"client_id":"Iv23test","owner":"jkjamies","private_key":"~/.agy-sdlc/secrets/github-app.pem"}`)); err != nil {
		t.Fatalf("Load() = %v", err)
	}
}
