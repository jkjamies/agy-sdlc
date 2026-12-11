package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

func synthPAT(suffix string) string {
	return "github_" + "pat_" + suffix
}

func synthAppTok(suffix string) string {
	return "ghu" + "_" + suffix
}

func TestAccountCLIAddListSetAndRemoveGuards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := sharedEnv(t)
	flags := cliFlags(e)

	// Empty list prints helpful hint.
	if err := os.WriteFile(e.appPath, []byte(`{"review_bots":["coderabbitai[bot]"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, accountCmd, append([]string{"list"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "No GitHub accounts") {
		t.Fatalf("account list (empty) = %d, %v, %q", code, err, out)
	}

	// Bad subcommand and bad invocations fail cleanly.
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"list", "extra"},
		{"add", "--owner", "alice"},
		{"add", "--mode", "token"},
		{"add", "BAD_ID", "--mode", "token", "--owner", "alice"},
		{"add", "--mode", "oauth", "--owner", "alice"},
		{"set"},
		{"set", "BAD_ID", "--owner", "alice"},
		{"set", "missing-id", "--owner", "alice"},
		{"remove"},
		{"remove", "BAD_ID"},
		{"remove", "missing-id"},
	} {
		if code, err := accountCmd(append(args, flags...)); code != 1 || err == nil {
			t.Errorf("account %q = %d, %v; want error", args, code, err)
		}
	}

	// Add an App account with suggested ID and a PAT account with explicit ID.
	if code, err := accountCmd(append([]string{"add", "--client-id", "Iv23liALICE", "--owner", "alice_acme"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add app = %d, %v", code, err)
	}
	if code, err := accountCmd(append([]string{"add", "bob-pat", "--mode", "token", "--owner", "bob", "--max-rounds", "9", "--cap-label", "manual", "--review-bot", "bot[bot]"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add token = %d, %v", code, err)
	}
	// Duplicate add is refused.
	if code, err := accountCmd(append([]string{"add", "bob-pat", "--mode", "token", "--owner", "bob"}, flags...)); code != 1 || err == nil {
		t.Fatalf("duplicate account add = %d, %v; want refusal", code, err)
	}

	// Conflicting set+clear flags are refused; valid set+clear works.
	for _, bad := range [][]string{
		{"set", "bob-pat", "--max-rounds", "5", "--clear-max-rounds"},
		{"set", "bob-pat", "--cap-label", "x", "--clear-cap-label"},
		{"set", "bob-pat", "--review-bot", "b[bot]", "--clear-review-bots"},
	} {
		if code, err := accountCmd(append(bad, flags...)); code != 1 || err == nil {
			t.Errorf("account %q = %d, %v; want conflict refusal", bad, code, err)
		}
	}
	if code, err := accountCmd(append([]string{"set", "bob-pat", "--clear-max-rounds", "--clear-cap-label", "--clear-review-bots"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account set clear overrides = %d, %v", code, err)
	}

	// List shows both accounts with their login statuses.
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	aliceCfg, _ := reg.ResolveAccount("alice-acme-app")
	bobCfg, _ := reg.ResolveAccount("bob-pat")
	if err := (githubauth.Store{Path: aliceCfg.LoginPath()}).Save(githubauth.Tokens{Login: "alice_acme", ID: 1, Access: synthAppTok("alice"), AccessExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := (githubauth.Store{Path: bobCfg.LoginPath()}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: synthPAT("bob12345")}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bobCfg.RepoCachePath(), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err = printed(t, accountCmd, append([]string{"list"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "alice-acme-app") || !strings.Contains(out, "bob-pat") || !strings.Contains(out, "logged in as bob") {
		t.Fatalf("account list = %d, %v, %q", code, err, out)
	}

	// Refuse removal when referenced by an orchestrator.json repo or active record.
	orch := `{"github":[{"repo":"svc","account":"bob-pat","clone_url":"git@github.com:org/svc.git","base_branch":"main"}]}`
	if err := os.WriteFile(e.orchPath, []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "bob-pat"}, flags...)); code != 1 || err == nil || !strings.Contains(err.Error(), "svc") {
		t.Fatalf("account remove (bound repo) = %d, %v; want refusal naming svc", code, err)
	}
	table := store.Dir{Root: filepath.Join(e.stateRoot, "table")}
	if err := table.Put(store.Record{ID: "KW-1", State: store.Published, Account: "bob-pat"}); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "bob-pat"}, flags...)); code != 1 || err == nil || !strings.Contains(err.Error(), "KW-1") {
		t.Fatalf("account remove (active record) = %d, %v; want refusal naming KW-1", code, err)
	}

	// With --force (without --delete-secrets): removes account, unbinds repo & sets off: true, keeps login/cache.
	if code, err := accountCmd(append([]string{"remove", "bob-pat", "--force"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account remove --force = %d, %v", code, err)
	}
	if ov, ok := e.findGitHubRepo("svc"); !ok || ov.Account != "" || !ov.Off {
		t.Fatalf("repo svc after --force remove = %+v, %v; want unbound and off", ov, ok)
	}
	if _, err := os.Stat(bobCfg.LoginPath()); err != nil {
		t.Fatalf("login file removed without --delete-secrets: %v", err)
	}

	// Re-add bob-pat and remove with --delete-secrets: deletes login and repo cache.
	if code, err := accountCmd(append([]string{"add", "bob-pat", "--mode", "token", "--owner", "bob"}, flags...)); code != 0 || err != nil {
		t.Fatalf("re-add bob-pat = %d, %v", code, err)
	}
	if err := table.Put(store.Record{ID: "KW-1", State: store.Merged, Account: "bob-pat"}); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "bob-pat", "--delete-secrets"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account remove --delete-secrets = %d, %v", code, err)
	}
	if _, err := os.Stat(bobCfg.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("login file remained after --delete-secrets: %v", err)
	}
	if _, err := os.Stat(bobCfg.RepoCachePath()); !os.IsNotExist(err) {
		t.Fatalf("repo cache remained after --delete-secrets: %v", err)
	}
}

func TestMultiAccountAuthRequiresAccountFlag(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := sharedEnv(t)
	srv := loginServer(t)
	writeTestAccount(t, e.appPath, "alice-app", map[string]any{"client_id": "Iv23liA", "owner": "jkjamies", "api": srv.URL, "web": srv.URL})
	writeTestAccount(t, e.appPath, "bob-app", map[string]any{"client_id": "Iv23liB", "owner": "jkjamies", "api": srv.URL, "web": srv.URL})

	for name, cmd := range map[string]func([]string) (int, error){
		"login":  loginCmd,
		"whoami": whoamiCmd,
		"logout": logoutCmd,
	} {
		if code, err := cmd([]string{"--app", e.appPath}); code != 1 || err == nil || !strings.Contains(err.Error(), "--account") {
			t.Errorf("%s without --account with 2 accounts = %d, %v; want --account required", name, code, err)
		}
	}
	if code, err := loginCmd([]string{"--app", e.appPath, "--account", "alice-app"}); code != 0 || err != nil {
		t.Fatalf("login --account alice-app = %d, %v", code, err)
	}
	if code, err := whoamiCmd([]string{"--app", e.appPath, "--account", "alice-app"}); code != 0 || err != nil {
		t.Fatalf("whoami --account alice-app = %d, %v", code, err)
	}
	if code, err := whoamiCmd([]string{"--app", e.appPath, "--account", "bob-app"}); code != 1 || err == nil {
		t.Fatalf("whoami --account bob-app (not logged in) = %d, %v; want login needed", code, err)
	}
	if code, err := logoutCmd([]string{"--app", e.appPath, "--account", "alice-app"}); code != 0 || err != nil {
		t.Fatalf("logout --account alice-app = %d, %v", code, err)
	}

	// Setup page exposes every configured account and requires an account ID for StartLogin when 2+ exist.
	s := &setup{e: e}
	if st := s.State(); len(st.Accounts) != 2 || st.AccountsProblem != "" {
		t.Fatalf("Setup State with 2 accounts = %+v, problem=%q; want 2 accounts", st.Accounts, st.AccountsProblem)
	}
	if err := s.StartLogin(t.Context(), ""); !errors.Is(err, app.ErrAccountRequired) {
		t.Fatalf("s.StartLogin with empty account and 2 accounts = %v; want ErrAccountRequired", err)
	}
	if _, err := s.AccountEdit(t.Context(), page.AccountForm{ID: "bob-app", AuthMode: app.AuthToken, Owner: "bob"}); err != nil {
		t.Fatalf("s.AccountEdit(bob-app -> token) = %v", err)
	}
	if err := s.StartLogin(t.Context(), "bob-app"); err == nil || !strings.Contains(err.Error(), "token mode") {
		t.Fatalf("s.StartLogin on token-mode account = %v; want token mode refusal", err)
	}
}

func TestMultiAccountSyncCollisionsSourcesHydrationFlowsAndDoctor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := sharedEnv(t)
	tokA := synthAppTok("alice12345")
	tokB := synthPAT("bob1234567890")
	var mu sync.Mutex
	var apiHits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		apiHits = append(apiHits, auth+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/user":
			if auth == "Bearer "+tokA {
				_ = json.NewEncoder(w).Encode(map[string]any{"login": "alice", "id": 10})
				return
			}
			if auth == "Bearer "+tokB {
				_ = json.NewEncoder(w).Encode(map[string]any{"login": "bob_emu", "id": 20})
				return
			}
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		case r.URL.Path == "/user/installations" && auth == "Bearer "+tokA:
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []any{map[string]any{
				"id":          1,
				"account":     map[string]any{"login": "org-a"},
				"permissions": map[string]string{"actions": "read", "checks": "read", "statuses": "read"},
			}}})
		case r.URL.Path == "/user/installations/1/repositories" && auth == "Bearer "+tokA:
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": []any{
				map[string]any{"full_name": "org-a/only-a", "ssh_url": "git@github.com:org-a/only-a.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/public-repo", "ssh_url": "git@github.com:org-shared/public-repo.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/bound-repo", "ssh_url": "git@github.com:org-shared/bound-repo.git", "default_branch": "main"},
			}})
		case r.URL.Path == "/user/repos" && auth == "Bearer "+tokB:
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"full_name": "org-b/only-b", "ssh_url": "git@github.com:org-b/only-b.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/public-repo", "ssh_url": "git@github.com:org-shared/public-repo.git", "default_branch": "main"},
				map[string]any{"full_name": "org-shared/bound-repo", "ssh_url": "git@github.com:org-shared/bound-repo.git", "default_branch": "main"},
			})
		case strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/contents"):
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "go.mod", "type": "file"}})
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": "main"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	writeTestAccount(t, e.appPath, "alice-app", map[string]any{"client_id": "Iv23liALICE", "owner": "alice", "api": srv.URL, "web": srv.URL})
	writeTestAccount(t, e.appPath, "bob-token", map[string]any{"auth_mode": "token", "owner": "bob_emu", "api": srv.URL, "web": srv.URL})
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	aliceCfg, _ := reg.ResolveAccount("alice-app")
	bobCfg, _ := reg.ResolveAccount("bob-token")
	if err := (githubauth.Store{Path: aliceCfg.LoginPath()}).Save(githubauth.Tokens{Login: "alice", ID: 10, Access: tokA, AccessExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := (githubauth.Store{Path: bobCfg.LoginPath()}).Save(githubauth.Tokens{Login: "bob_emu", ID: 20, Access: tokB}); err != nil {
		t.Fatal(err)
	}
	// Pre-bind bound-repo to alice-app; sync must preserve it even though bob-token also sees it.
	initial := `{"github":[{"repo":"bound-repo","account":"alice-app","full_name":"org-shared/bound-repo","clone_url":"git@github.com:org-shared/bound-repo.git","base_branch":"main","off":true}]}`
	if err := os.WriteFile(e.orchPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	// Sync across all accounts via CLI.
	out, code, err := printed(t, repoCmd, append([]string{"sync"}, cliFlags(e)...)...)
	if code != 0 || err != nil {
		t.Fatalf("repo sync = %d, %v, %q", code, err, out)
	}
	if !strings.Contains(out, "public-repo") || !strings.Contains(out, "visible to multiple") {
		t.Fatalf("repo sync output did not report collision: %q", out)
	}
	if ov, ok := e.findGitHubRepo("only-a"); !ok || ov.Account != "alice-app" || ov.Ambiguous {
		t.Fatalf("only-a = %+v, %v; want bound to alice-app", ov, ok)
	}
	if ov, ok := e.findGitHubRepo("only-b"); !ok || ov.Account != "bob-token" || ov.Ambiguous {
		t.Fatalf("only-b = %+v, %v; want bound to bob-token", ov, ok)
	}
	if ov, ok := e.findGitHubRepo("bound-repo"); !ok || ov.Account != "alice-app" || ov.Ambiguous {
		t.Fatalf("bound-repo = %+v, %v; want existing alice-app binding preserved", ov, ok)
	}
	if ov, ok := e.findGitHubRepo("public-repo"); !ok || ov.Account != "" || !ov.Ambiguous || !ov.Off {
		t.Fatalf("public-repo = %+v, %v; want unbound, ambiguous, off", ov, ok)
	}

	// Fail closed on ambiguous repo before binding.
	if code, err := repoCmd(append([]string{"issues", "public-repo", "on"}, cliFlags(e)...)); code != 1 || err == nil || !strings.Contains(err.Error(), "--account") {
		t.Fatalf("repo issues on ambiguous repo = %d, %v; want fail-closed refusal", code, err)
	}
	if api, err := e.githubAPIForRepo(t.Context(), "org-shared", "public-repo"); err != nil || api != nil {
		t.Fatalf("githubAPIForRepo(ambiguous) = %v, %v; want nil, nil (fail soft without fallback)", api, err)
	}
	if api, err := e.githubAPIForRepo(t.Context(), "org-a", "only-a"); err != nil || api == nil {
		t.Fatalf("githubAPIForRepo(only-a) = %v, %v; want alice-app client", api, err)
	}
	mu.Lock()
	for _, hit := range apiHits {
		if strings.Contains(hit, "org-a/only-a") && strings.Contains(hit, tokB) {
			t.Errorf("bob-token was sent for org-a/only-a: %s", hit)
		}
	}
	mu.Unlock()

	// Bind ambiguous repo explicitly with repo set --account, clearing ambiguity.
	if code, err := repoCmd(append([]string{"set", "public-repo", "--account", "bob-token"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo set --account bob-token = %d, %v", code, err)
	}
	if ov, ok := e.findGitHubRepo("public-repo"); !ok || ov.Account != "bob-token" || ov.Ambiguous {
		t.Fatalf("public-repo after binding = %+v, %v; want bob-token, Ambiguous=false", ov, ok)
	}
	if code, err := repoCmd(append([]string{"issues", "only-a", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues only-a on = %d, %v", code, err)
	}
	if code, err := repoCmd(append([]string{"issues", "only-b", "on"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("repo issues only-b on = %d, %v", code, err)
	}

	// Multi-account sources: each repo uses its own account owner handle (alice vs bob_emu).
	c, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	srcs, err := sources(e.orchPath, c, reg, e.registry, e.passRepoResolver)(t.Context())
	if err != nil {
		t.Fatalf("multi-account sources() = %v", err)
	}
	assignees := map[string]string{}
	for _, s := range srcs {
		if gs, ok := unwrapSource(s).(tickets.GitHub); ok {
			assignees[gs.RepoConfig] = gs.Assignee
		}
	}
	if assignees["only-a"] != "alice" || assignees["only-b"] != "bob_emu" {
		t.Fatalf("source assignees = %v; want only-a=alice, only-b=bob_emu", assignees)
	}

	// Per-account graceful degradation: removing bob-token's login leaves alice-app's sources healthy.
	if err := os.Remove(bobCfg.LoginPath()); err != nil {
		t.Fatal(err)
	}
	srcsDeg, degErr := sources(e.orchPath, c, reg, e.registry, e.passRepoResolver)(t.Context())
	if degErr == nil {
		t.Fatal("sources() with bob-token logged out returned nil error; want error for degraded account")
	}
	foundAlice := false
	for _, s := range srcsDeg {
		if gs, ok := unwrapSource(s).(tickets.GitHub); ok && gs.RepoConfig == "only-a" {
			foundAlice = true
		}
		if gs, ok := unwrapSource(s).(tickets.GitHub); ok && gs.RepoConfig == "only-b" {
			t.Fatal("logged-out bob-token repo still got a GitHub source")
		}
	}
	if !foundAlice {
		t.Fatalf("healthy alice-app source dropped during bob-token outage: %v", srcsDeg)
	}

	// githubFlows.resolve fails closed on unbound repo and unknown pinned account.
	flows := githubFlows{
		reg:     reg,
		loadReg: e.registry,
		repos: func(name string) (repoconfig.Config, error) {
			if name == "unbound" {
				return repoconfig.Config{Name: "unbound", CloneURL: "git@github.com:o/u.git", BaseBranch: "main"}, nil
			}
			return repoconfig.Config{Name: name, Account: "alice-app", CloneURL: "git@github.com:org-a/only-a.git", BaseBranch: "main"}, nil
		},
	}
	if _, _, err := flows.resolve("unbound", ""); !errors.Is(err, app.ErrUnboundAccount) {
		t.Fatalf("flows.resolve(unbound) = %v; want ErrUnboundAccount", err)
	}
	if _, _, err := flows.resolve("only-a", "no-such-account"); !errors.Is(err, app.ErrUnknownAccount) {
		t.Fatalf("flows.resolve(unknown pinned) = %v; want ErrUnknownAccount", err)
	}
	if ac, _, err := flows.resolve("only-a", "bob-token"); err != nil || ac.AccountID != "bob-token" {
		t.Fatalf("flows.resolve(pinned bob-token) = %+v, %v; want pinned account honored", ac, err)
	}

	// Doctor checks every account independently and warns/fails on ambiguous, unbound, and unknown-account repos.
	e.reach = func(context.Context, string, string) error { return nil }
	_ = e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		list = append(list,
			githubRepo{Repo: "ambig-r", Ambiguous: true, Off: true},
			githubRepo{Repo: "unbound-r", Off: true},
			githubRepo{Repo: "unknown-acct-r", Account: "ghost-app", Off: true},
		)
		return list, true, nil
	})
	results := e.doctor(t.Context(), filepath.Join(home, ".agy-sdlc", "work"), filepath.Join(home, "missing.json"))
	statusOf := map[string]doctor.Status{}
	for _, r := range results {
		statusOf[r.Name] = r.Status
	}
	for name, want := range map[string]doctor.Status{
		"account alice-app":        doctor.OK,
		"GitHub login (alice-app)": doctor.OK,
		"account bob-token":        doctor.OK,
		"GitHub login (bob-token)": doctor.Fail,
		"repo ambig-r":             doctor.Warn,
		"repo unbound-r":           doctor.Warn,
		"repo unknown-acct-r":      doctor.Fail,
	} {
		if got := statusOf[name]; got != want {
			t.Errorf("doctor[%q] = %q, want %q (all: %+v)", name, got, want, results)
		}
	}
}

func TestAccountSetModeSwitchListStatusesAppCmdAndListFiles(t *testing.T) {
	e, _ := sharedEnv(t)
	flags := cliFlags(e)

	// account add creates github-app.json defaults automatically when absent.
	if code, err := accountCmd(append([]string{"add", "alice-app", "--client-id", "Iv23liALICE", "--owner", "alice"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add (auto defaults) = %d, %v", code, err)
	}
	if _, err := os.Stat(e.appPath); err != nil {
		t.Fatalf("github-app.json not created by account add: %v", err)
	}
	// Extra positional arg refused by account add.
	if code, err := accountCmd(append([]string{"add", "a", "b", "--mode", "token", "--owner", "alice"}, flags...)); code != 1 || err == nil {
		t.Fatalf("account add extra arg = %d, %v; want error", code, err)
	}

	// account set validation errors and empty settings refusal.
	for _, bad := range [][]string{
		{"set", "alice-app"},
		{"set", "alice-app", "--mode", "oauth"},
		{"set", "alice-app", "--client-id", "bad id"},
		{"set", "alice-app", "--owner", "Bad Owner"},
		{"set", "alice-app", "--commit-author", "nobody"},
		{"set", "alice-app", "--max-rounds", "99"},
	} {
		if code, err := accountCmd(append(bad, flags...)); code != 1 || err == nil {
			t.Errorf("account %v = %d, %v; want error", bad, code, err)
		}
	}

	// Full account set flags including clearing optional strings and switching auth mode.
	customLogin := filepath.Join(t.TempDir(), "github-user-alice-app.json")
	fullSetArgs := append([]string{
		"set", "alice-app",
		"--commit-author", "owner",
		"--login", customLogin,
		"--api", "https://api.github.com",
		"--web", "https://github.com",
		"--max-rounds", "8",
		"--cap-label", "manual-review",
		"--review-bot", "bot[bot]",
	}, flags...)
	if code, err := accountCmd(fullSetArgs); code != 0 || err != nil {
		t.Fatalf("account set full flags = %d, %v", code, err)
	}
	if code, err := accountCmd(append([]string{"set", "alice-app", "--api", "", "--web", ""}, flags...)); code != 0 || err != nil {
		t.Fatalf("account set clear api/web = %d, %v", code, err)
	}

	// Switching auth mode clears saved login and repo cache, and reminds owner to log in again.
	if err := (githubauth.Store{Path: customLogin}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: synthAppTok("old")}); err != nil {
		t.Fatal(err)
	}
	cachePath := app.RepoCachePathFor(customLogin)
	if err := os.WriteFile(cachePath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, accountCmd, append([]string{"set", "alice-app", "--mode", "token"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(out, "Log in again") {
		t.Fatalf("account set mode switch = %d, %v, %q", code, err, out)
	}
	if _, err := os.Stat(customLogin); !os.IsNotExist(err) {
		t.Fatalf("login file remained after mode switch: %v", err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("cache file remained after mode switch: %v", err)
	}
	// Switch back to app mode.
	if code, err := accountCmd(append([]string{"set", "alice-app", "--mode", "app", "--client-id", "Iv23liALICE2"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account set back to app = %d, %v", code, err)
	}

	// Account list status variants: not logged in, mismatch, wrong token type (app & token), unreadable login.
	if code, err := accountCmd(append([]string{"add", "tok-acct", "--mode", "token", "--owner", "bob"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add tok-acct = %d, %v", code, err)
	}
	if code, err := accountCmd(append([]string{"add", "bad-acct", "--mode", "token", "--owner", "carol"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add bad-acct = %d, %v", code, err)
	}
	if code, err := accountCmd(append([]string{"add", "miss-acct", "--mode", "token", "--owner", "dave"}, flags...)); code != 0 || err != nil {
		t.Fatalf("account add miss-acct = %d, %v", code, err)
	}
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	tokCfg, _ := reg.ResolveAccount("tok-acct")
	badCfg, _ := reg.ResolveAccount("bad-acct")
	missCfg, _ := reg.ResolveAccount("miss-acct")
	// alice-app (app mode) gets a PAT -> wrong token type.
	if err := (githubauth.Store{Path: customLogin}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: synthPAT("wrongtype123")}); err != nil {
		t.Fatal(err)
	}
	// tok-acct (token mode) gets an app token -> wrong token type.
	if err := (githubauth.Store{Path: tokCfg.LoginPath()}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: synthAppTok("wrongtype")}); err != nil {
		t.Fatal(err)
	}
	// bad-acct gets unreadable login JSON -> unreadable login.
	if err := os.MkdirAll(filepath.Dir(badCfg.LoginPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badCfg.LoginPath(), []byte(`{not-json`), 0o600); err != nil {
		t.Fatal(err)
	}
	// miss-acct gets wrong login handle -> mismatch.
	if err := (githubauth.Store{Path: missCfg.LoginPath()}).Save(githubauth.Tokens{Login: "other-user", ID: 4, Access: synthPAT("mismatch1234")}); err != nil {
		t.Fatal(err)
	}
	listOut, code, err := printed(t, accountCmd, append([]string{"list"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("account list = %d, %v", code, err)
	}
	for _, want := range []string{"wrong token type", "unreadable login", "mismatch (logged in as other-user)"} {
		if !strings.Contains(listOut, want) {
			t.Errorf("account list missing %q:\n%s", want, listOut)
		}
	}

	// Removing an unreferenced account without --delete-secrets keeps login and prints note.
	remOut, code, err := printed(t, accountCmd, append([]string{"remove", "miss-acct"}, flags...)...)
	if code != 0 || err != nil || !strings.Contains(remOut, "Kept its login") {
		t.Fatalf("account remove unreferenced = %d, %v, %q", code, err, remOut)
	}

	// Refuses removal when active record has empty Account but references a repo bound to the account.
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[{"repo":"legacy-r","account":"tok-acct","clone_url":"git@github.com:o/legacy-r.git","base_branch":"main"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	table := store.Dir{Root: filepath.Join(e.stateRoot, "table")}
	if err := table.Put(store.Record{ID: "LEG-1", State: store.Published, Ticket: tickets.Ticket{Repo: "legacy-r"}}); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "tok-acct"}, flags...)); code != 1 || err == nil || !strings.Contains(err.Error(), "LEG-1") {
		t.Fatalf("account remove (legacy active record) = %d, %v; want refusal naming LEG-1", code, err)
	}

	// appCmd global defaults edge cases.
	for _, bad := range [][]string{
		{},
		{"bogus"},
		{"set", "extra"},
		{"set"},
		{"set", "--max-rounds", "99"},
	} {
		if code, err := appCmd(append(bad, flags...)); code != 1 || err == nil {
			t.Errorf("appCmd(%v) = %d, %v; want error", bad, code, err)
		}
	}
	eFresh, _ := sharedEnv(t)
	freshFlags := cliFlags(eFresh)
	if code, err := appCmd(append([]string{"set", "--max-rounds", "6", "--cap-label", "owner-check", "--review-bot", "bot[bot]"}, freshFlags...)); code != 0 || err != nil {
		t.Fatalf("appCmd(set on fresh env) = %d, %v", code, err)
	}
	if defs, err := app.LoadDefaults(eFresh.appPath); err != nil || defs.MaxRounds != 6 || defs.CapLabel != "owner-check" || !slices.Equal(defs.ReviewBots, []string{"bot[bot]"}) {
		t.Fatalf("LoadDefaults after app set = %+v, %v", defs, err)
	}

	// listAccountFiles edge cases: missing, symlink dir, non-dir, valid + ignored files, symlink entry, dir.json.
	tmp := t.TempDir()
	if ids, err := listAccountFiles(filepath.Join(tmp, "missing")); err != nil || ids != nil {
		t.Fatalf("listAccountFiles(missing) = %v, %v", ids, err)
	}
	nonDir := filepath.Join(tmp, "file")
	if err := os.WriteFile(nonDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listAccountFiles(nonDir); err == nil {
		t.Error("listAccountFiles(non-dir) succeeded")
	}
	realDir := filepath.Join(tmp, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(tmp, "symdir")
	if err := os.Symlink(realDir, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := listAccountFiles(symDir); err == nil {
		t.Error("listAccountFiles(symlink dir) succeeded")
	}
	if err := os.WriteFile(filepath.Join(realDir, "alice-app.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, ".hidden.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "README.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ids, err := listAccountFiles(realDir); err != nil || !slices.Equal(ids, []string{"alice-app"}) {
		t.Fatalf("listAccountFiles(valid) = %v, %v", ids, err)
	}
	subJSON := filepath.Join(realDir, "dir.json")
	if err := os.Mkdir(subJSON, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := listAccountFiles(realDir); err == nil {
		t.Error("listAccountFiles(dir.json) succeeded")
	}
	if err := os.Remove(subJSON); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nonDir, filepath.Join(realDir, "sym.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := listAccountFiles(realDir); err == nil {
		t.Error("listAccountFiles(symlink entry) succeeded")
	}
}

func TestAccountReviewHardeningGuards(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := sharedEnv(t)
	flags := cliFlags(e)

	// F1: removeAccount refuses when orchestrator.json or table cannot be read (with and without --force).
	writeTestAccount(t, e.appPath, "alice-app", map[string]any{"client_id": "Iv23liA", "owner": "alice"})
	if err := os.WriteFile(e.orchPath, []byte(`{corrupt`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "alice-app"}, flags...)); code != 1 || err == nil {
		t.Fatalf("remove with corrupt orchestrator.json = %d, %v; want refusal", code, err)
	}
	if code, err := accountCmd(append([]string{"remove", "alice-app", "--force"}, flags...)); code != 1 || err == nil {
		t.Fatalf("remove --force with corrupt orchestrator.json = %d, %v; want refusal", code, err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tableDir := filepath.Join(e.stateRoot, "table")
	if err := os.MkdirAll(tableDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tableDir, "broken-1.json"), []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "alice-app"}, flags...)); code != 1 || err == nil {
		t.Fatalf("remove with corrupt table record = %d, %v; want refusal", code, err)
	}
	if code, err := accountCmd(append([]string{"remove", "alice-app", "--force"}, flags...)); code != 1 || err == nil {
		t.Fatalf("remove --force with corrupt table record = %d, %v; want refusal", code, err)
	}
	if err := os.Remove(filepath.Join(tableDir, "broken-1.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tableDir, "UPPER-1.json"), []byte(`{"id":"UPPER-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := accountCmd(append([]string{"remove", "alice-app"}, flags...)); code != 1 || err == nil {
		t.Fatalf("remove with non-canonical table record filename = %d, %v; want refusal", code, err)
	}
	if err := os.Remove(filepath.Join(tableDir, "UPPER-1.json")); err != nil {
		t.Fatal(err)
	}

	// F2: --github-login is rejected for login/whoami with 2+ accounts, and mode switch clears the account's own login file.
	writeTestAccount(t, e.appPath, "bob-app", map[string]any{"client_id": "Iv23liB", "owner": "bob"})
	overrideLogin := filepath.Join(t.TempDir(), "override-login.json")
	if err := (githubauth.Store{Path: overrideLogin}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: synthAppTok("override")}); err != nil {
		t.Fatal(err)
	}
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	aliceCfg, _ := reg.ResolveAccount("alice-app")
	if err := (githubauth.Store{Path: aliceCfg.LoginPath()}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: synthAppTok("own")}); err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]func([]string) (int, error){
		"login":  loginCmd,
		"whoami": whoamiCmd,
		"logout": logoutCmd,
	} {
		args := []string{"--app", e.appPath, "--account", "alice-app", "--github-login", overrideLogin}
		if code, err := cmd(args); code != 1 || err == nil || !strings.Contains(err.Error(), "--github-login") {
			t.Errorf("%s with 2 accounts and --github-login = %d, %v; want refusal", name, code, err)
		}
	}
	modeSwitchArgs := append([]string{"set", "alice-app", "--mode", "token", "--github-login", overrideLogin}, flags...)
	if code, err := accountCmd(modeSwitchArgs); code != 0 || err != nil {
		t.Fatalf("account set mode switch with --github-login = %d, %v", code, err)
	}
	if _, err := os.Stat(aliceCfg.LoginPath()); !os.IsNotExist(err) {
		t.Fatalf("account's own login remained after mode switch with 2 accounts: %v", err)
	}
	if _, err := os.Stat(overrideLogin); err != nil {
		t.Fatalf("unrelated --github-login file was deleted during 2-account mode switch: %v", err)
	}
	// Restore alice-app to app mode for subsequent checks.
	if code, err := accountCmd(append([]string{"set", "alice-app", "--mode", "app", "--client-id", "Iv23liA"}, flags...)); code != 0 || err != nil {
		t.Fatalf("restore alice-app = %d, %v", code, err)
	}

	// F6: failed account registry reload keeps GitHub bindings on the prior consistent snapshot while Jira reloads independently.
	if err := (githubauth.Store{Path: aliceCfg.LoginPath()}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: synthAppTok("own"), AccessExpires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	jiraToken := filepath.Join(t.TempDir(), "jira.token")
	if err := os.WriteFile(jiraToken, []byte("jira-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origOrch := `{"github":[{"repo":"svc","account":"alice-app","full_name":"org/svc","clone_url":"git@github.com:org/svc.git","base_branch":"main","off":true}]}`
	if err := os.WriteFile(e.orchPath, []byte(origOrch), 0o600); err != nil {
		t.Fatal(err)
	}
	origCfg, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	origReg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	loader := sources(e.orchPath, origCfg, origReg, e.registry, e.passRepoResolver)
	// Enable svc under alice-app AND enable Jira in orchestrator.json, while corrupting accounts/alice-app.json.
	newOrch := `{"github":[{"repo":"svc","account":"alice-app","full_name":"org/svc","clone_url":"git@github.com:org/svc.git","base_branch":"main","off":false}],"jira":{"base_url":"https://acme.atlassian.net","email":"dev@acme.com","token_file":"` + jiraToken + `","projects":["KW"]}}`
	if err := os.WriteFile(e.orchPath, []byte(newOrch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.AccountPath(e.appPath, "alice-app"), []byte(`{broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	srcs, serr := loader(t.Context())
	if serr == nil || !strings.Contains(serr.Error(), "GitHub accounts are as they were") || strings.Contains(serr.Error(), "the ticket sources are as they were") {
		t.Fatalf("sources() with broken account = %v; want account reload error only", serr)
	}
	sawJira := false
	for _, s := range srcs {
		if _, isOff := s.(offSource); !isOff {
			if gs, ok := s.(tickets.GitHub); ok && gs.RepoConfig == "svc" {
				t.Fatal("newly enabled GitHub repo was polled against stale account registry")
			}
		}
		if _, ok := s.(*tickets.Jira); ok {
			sawJira = true
		}
	}
	if !sawJira {
		t.Fatalf("Jira did not reload independently during GitHub account reload failure: %v", srcs)
	}
}

func TestRepoSyncDefersNewBindingsOnPartialScan(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := sharedEnv(t)
	tokA := synthPAT("alice1234567890")
	tokB := synthPAT("bob123456789012")
	failB := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/user/repos" && auth == "Bearer "+tokA {
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"full_name": "org/shared", "ssh_url": "git@github.com:org/shared.git", "default_branch": "main"},
			})
			return
		}
		if r.URL.Path == "/user/repos" && auth == "Bearer "+tokB {
			if failB {
				http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"full_name": "org/shared", "ssh_url": "git@github.com:org/shared.git", "default_branch": "main"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	writeTestAccount(t, e.appPath, "alice-pat", map[string]any{"auth_mode": "token", "owner": "alice", "api": srv.URL, "web": srv.URL})
	writeTestAccount(t, e.appPath, "bob-pat", map[string]any{"auth_mode": "token", "owner": "bob", "api": srv.URL, "web": srv.URL})
	reg, err := e.registry()
	if err != nil {
		t.Fatal(err)
	}
	aliceCfg, _ := reg.ResolveAccount("alice-pat")
	bobCfg, _ := reg.ResolveAccount("bob-pat")
	if err := (githubauth.Store{Path: aliceCfg.LoginPath()}).Save(githubauth.Tokens{Login: "alice", ID: 1, Access: tokA}); err != nil {
		t.Fatal(err)
	}
	if err := (githubauth.Store{Path: bobCfg.LoginPath()}).Save(githubauth.Tokens{Login: "bob", ID: 2, Access: tokB}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"github":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Scoped sync (--account alice-pat) with 2 accounts defers binding org/shared.
	out, code, err := printed(t, repoCmd, append([]string{"sync", "--account", "alice-pat"}, cliFlags(e)...)...)
	if code != 0 || err != nil || !strings.Contains(out, "deferred 1") {
		t.Fatalf("repo sync --account alice-pat = %d, %v, %q", code, err, out)
	}
	if _, ok := e.findGitHubRepo("shared"); ok {
		t.Fatal("scoped sync persisted a new binding for shared repo")
	}

	// All-account sync while bob-pat fails also defers binding org/shared.
	failB = true
	if code, err := repoCmd(append([]string{"sync", "--refresh"}, cliFlags(e)...)); code != 1 || err == nil {
		t.Fatalf("repo sync with bob-pat failing = %d, %v; want error", code, err)
	}
	if _, ok := e.findGitHubRepo("shared"); ok {
		t.Fatal("partial all-account sync persisted a new binding for shared repo")
	}

	// Full healthy all-account sync now detects org/shared as ambiguous.
	failB = false
	if code, err := repoCmd(append([]string{"sync", "--refresh"}, cliFlags(e)...)); code != 0 || err != nil {
		t.Fatalf("full repo sync = %d, %v", code, err)
	}
	if ov, ok := e.findGitHubRepo("shared"); !ok || ov.Account != "" || !ov.Ambiguous || !ov.Off {
		t.Fatalf("shared after full sync = %+v, %v; want unbound, ambiguous, off", ov, ok)
	}
}
