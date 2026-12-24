package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/planner/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
)

// doctorCmd checks this machine as serve --shared-user would use it, and
// says how to fix what isn't ready, and exits 1 when a check fails. It
// changes nothing but the login, which it renews when that is due, as
// every command that uses it does.
func doctorCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("doctor")
	work := fs.String("work", filepath.Join(home, layout.HomeDirName, "work"), "the work root agy may write, as serve --shared-user has it")
	settings := fs.String("agy-settings", doctor.AgySettings(home), "agy's settings, where its permissions are")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), worker.StopSignals()...)
	defer stop()
	results := e.doctor(ctx, *work, *settings)
	report(os.Stdout, results)
	if doctor.Failed(results) {
		return 1, nil
	}
	return 0, nil
}

// report prints each result on a line, and how to fix it on the next.
func report(w io.Writer, results []doctor.Result) {
	for _, r := range results {
		fmt.Fprintf(w, "%-5s %-24s %s\n", r.Status, printable(r.Name), printable(r.Detail))
		if r.Fix != "" {
			fmt.Fprintf(w, "      fix: %s\n", printable(r.Fix))
		}
	}
}

// doctorWait bounds each check that asks the network: GitHub, Jira, Ollama
// and each repo's remote.
const doctorWait = 30 * time.Second

// doctor checks everything serve --shared-user needs: the programs, the
// work root and the folders, the configs, the login, each repo's remote
// and its tools, agy's permissions, and Jira, the models and the webhooks
// where configured.
func (e *env) doctor(ctx context.Context, work, settings string) []doctor.Result {
	var rs []doctor.Result
	add := func(r ...doctor.Result) { rs = append(rs, r...) }
	add(doctor.Program("git", "install git, such as with xcode-select --install", false))
	add(doctor.Program("agy", "install Antigravity's CLI, then sign in to it", false))
	add(e.codeRabbitChecks(ctx)...)
	if runtime.GOOS == "darwin" {
		add(doctor.Program("terminal-notifier", "brew install terminal-notifier, so a click on a notice opens its pull request", true))
		if home, err := os.UserHomeDir(); err == nil {
			add(jobCheck(home, self()))
		}
	}
	// The work root as serve resolves it, which agy's rule must name.
	w, err := resolved(work)
	if err != nil {
		add(doctor.Result{Name: "work root", Status: doctor.Fail, Detail: err.Error(), Fix: "give --work a folder of its own"})
		w = filepath.Clean(work)
	} else if err := e.apart(w, settings); err != nil {
		add(doctor.Result{Name: "work root", Status: doctor.Fail, Detail: err.Error(),
			Fix: "give --work a folder of its own, such as ~/.agy-sdlc/work, apart from the orchestrator's folders and files"})
	} else {
		add(doctor.Result{Name: "work root", Status: doctor.OK, Detail: w + ": apart from what the orchestrator trusts"})
	}
	for _, dir := range e.folders(w) {
		if err := notHome(dir); err != nil {
			add(doctor.Result{Name: "folder", Status: doctor.Fail, Detail: err.Error(), Fix: "point the flags at a folder of the framework's own"})
		} else {
			add(doctor.Private(dir))
		}
	}
	if _, defErr := app.LoadDefaults(e.appPath); defErr != nil {
		add(doctor.Result{Name: "GitHub defaults", Status: doctor.Fail, Detail: defErr.Error(),
			Fix: "agy-orchestrator init --client-id <the App's client ID> --owner <your GitHub login>"})
	} else {
		add(doctor.Result{Name: "GitHub defaults", Status: doctor.OK, Detail: e.appPath})
	}
	reg, regErr := e.registry()
	switch {
	case regErr != nil:
		add(doctor.Result{Name: "GitHub accounts", Status: doctor.Fail, Detail: regErr.Error(),
			Fix: "fix the files under " + app.AccountsDir(e.appPath) + " or run agy-orchestrator account list"})
	case len(reg.Order) == 0:
		add(doctor.Result{Name: "GitHub accounts", Status: doctor.Fail, Detail: "no GitHub accounts configured under " + app.AccountsDir(e.appPath),
			Fix: "agy-orchestrator init --client-id <the App's client ID> --owner <your GitHub login>, or agy-orchestrator account add"})
	default:
		for _, id := range reg.Order {
			ac, _ := reg.ResolveAccount(id)
			ac = e.applySingleLoginOverride(ac, len(reg.Order))
			detail := "client " + ac.ClientID + ", owner " + ac.Owner
			if ac.IsTokenAuth() {
				detail = "personal access token, owner " + ac.Owner
			}
			add(doctor.Result{Name: "account " + id, Status: doctor.OK, Detail: detail})
			login := e.loginCheck(ctx, ac, len(reg.Order))
			add(login)
			if login.Status != doctor.Fail {
				add(e.permissionsCheck(ctx, ac, len(reg.Order)))
			}
		}
	}
	root := filepath.Dir(e.orchPath)
	if r, err := resolved(root); err == nil {
		root = r
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		add(doctor.Result{Name: "orchestrator config", Status: doctor.Fail, Detail: err.Error(),
			Fix: "agy-orchestrator init, or edit " + e.orchPath})
		// agy's settings are agy's: they can still let it do too much.
		return append(rs, doctor.AgyPermissions(settings, w, root, nil)...)
	}
	add(doctor.Result{Name: "orchestrator config", Status: doctor.OK, Detail: e.orchPath})
	switch {
	case len(c.GitHub) == 0 && c.Jira == nil && len(c.Schedules) == 0:
		add(doctor.Result{Name: "ticket sources", Status: doctor.Fail, Detail: "none yet: serve runs, and takes no tickets",
			Fix: "agy-orchestrator repo issues NAME on, or agy-orchestrator jira set"})
	case !c.taking() && c.Jira != nil && !c.Jira.Off && len(c.Jira.Projects) == 0:
		add(doctor.Result{Name: "ticket sources", Status: doctor.Warn, Detail: "Jira has no projects selected: no new tickets are taken, and those already taken go on",
			Fix: "select a project on the Setup page, or run agy-orchestrator jira set --project KEY"})
	case !c.taking():
		add(doctor.Result{Name: "ticket sources", Status: doctor.Warn, Detail: "every one is off: no new tickets are taken, and those already taken go on",
			Fix: "agy-orchestrator repo issues NAME on, or agy-orchestrator jira on"})
	}
	var commands [][]string
	programs := map[string]bool{}
	jiraActive := c.Jira != nil && !c.Jira.Off && len(c.Jira.Projects) > 0
	activeRepos := c.activeRepoSet()
	repoNames := c.repoNames()
	overrides := e.readGitHubRepos()
	byName := make(map[string]githubRepo, len(overrides))
	for _, g := range overrides {
		byName[g.Repo] = g
	}
	type repoCheck struct {
		cfg     repoconfig.Config
		err     error
		results []doctor.Result
		skipped bool
	}
	checked := make([]repoCheck, len(repoNames))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, name := range repoNames {
		if ov, hasOv := byName[name]; hasOv {
			switch {
			case ov.Ambiguous:
				checked[i] = repoCheck{results: []doctor.Result{{
					Name:   "repo " + name,
					Status: doctor.Warn,
					Detail: "visible to multiple GitHub accounts; disabled until bound to one account",
					Fix:    "agy-orchestrator repo set " + name + " --account ID",
				}}}
				continue
			case ov.Account == "":
				checked[i] = repoCheck{results: []doctor.Result{{
					Name:   "repo " + name,
					Status: doctor.Warn,
					Detail: "not bound to any GitHub account; operations against it fail closed",
					Fix:    "agy-orchestrator repo set " + name + " --account ID",
				}}}
				continue
			case regErr == nil && reg.Accounts[ov.Account].ID == "":
				checked[i] = repoCheck{results: []doctor.Result{{
					Name:   "repo " + name,
					Status: doctor.Fail,
					Detail: "bound to unknown GitHub account " + ov.Account,
					Fix:    "agy-orchestrator repo set " + name + " --account ID",
				}}}
				continue
			}
		}
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cfg, err := e.resolveFromIndex(ctx, doctorWait, name, overrides, byName)
			if err != nil {
				checked[i] = repoCheck{err: err}
				return
			}
			var results []doctor.Result
			skipped := false
			tokenAuth := false
			if ov, hasOv := byName[name]; hasOv && regErr == nil {
				if rac, rerr := reg.ResolveForRepo(ov); rerr == nil && rac.IsTokenAuth() {
					tokenAuth = true
				}
			}
			if !tokenAuth || activeRepos[name] {
				results = e.reachCheck(ctx, name, cfg)
			} else {
				skipped = true
			}
			checked[i] = repoCheck{cfg: cfg, results: results, skipped: skipped}
		}(i, name)
	}
	wg.Wait()
	skippedReach := 0
	for i, name := range repoNames {
		rc := checked[i]
		if rc.err != nil {
			add(doctor.Result{Name: "repo " + name, Status: doctor.Fail, Detail: rc.err.Error(),
				Fix: "install the GitHub App on " + name + ", or set its clone URL and base branch with agy-orchestrator repo set " + name + " --clone-url URL --base BRANCH"})
			continue
		}
		if rc.skipped {
			skippedReach++
		}
		cfg := rc.cfg
		add(rc.results...)
		// The worker finds a command's program on its own path, as
		// this does; a repo's env reaches what the program starts.
		for _, argv := range append(append([]repoconfig.Command{}, cfg.Setup...), checkCommands(cfg)...) {
			if len(argv) > 0 && !strings.ContainsRune(argv[0], '/') && !programs[argv[0]] {
				programs[argv[0]] = true
				add(doctor.Program(argv[0], "install what "+name+"'s setup and checks run, such as Node for npm", false))
			}
		}
		for _, ch := range cfg.Checks {
			if ch.AgentMayRun {
				commands = append(commands, ch.Command)
			}
		}
	}
	if jiraActive && skippedReach > 0 {
		add(doctor.Result{Name: "repos", Status: doctor.Warn,
			Detail: fmt.Sprintf("skipped remote reachability on %d unstarred synced repositories with no checks or settings", skippedReach),
			Fix:    "star or configure the repositories Jira routes tickets to so doctor checks their SSH remotes and base branches"})
	}
	var uiVerifyRepos []repoconfig.Config
	for _, rc := range checked {
		if rc.err == nil && rc.cfg.UIVerify != nil && rc.cfg.UIVerify.Enabled() {
			uiVerifyRepos = append(uiVerifyRepos, rc.cfg)
		}
	}
	add(verifierChecks(ctx, c.Verifier, uiVerifyRepos)...)
	add(doctor.AgyPermissions(settings, w, root, commands)...)
	if c.Jira != nil {
		add(e.jiraCheck(ctx))
	}
	if c.Teams != nil {
		add(e.teamsCheck())
	}
	if m := c.Models; m != nil {
		add(modelsCheck(ctx, *m, e.orchPath))
	}
	if w := c.Webhooks; w != nil {
		for _, f := range []string{w.GitHubSecretFile, w.JiraSecretFile} {
			if f == "" {
				continue
			}
			// Made private, which readSecret wants.
			fix := "make one: (umask 077; openssl rand -hex 32 > " + f + ")"
			secret, err := readSecret(app.ExpandHome(f))
			switch {
			case err != nil:
				add(doctor.Result{Name: "webhook secret", Status: doctor.Fail, Detail: err.Error(), Fix: fix})
			case len(secret) < minSecret:
				add(doctor.Result{Name: "webhook secret", Status: doctor.Fail, Detail: f + " is shorter than 32 characters", Fix: fix})
			default:
				add(doctor.Result{Name: "webhook secret", Status: doctor.OK, Detail: f})
			}
		}
	}
	return rs
}

// codeRabbitChecks check the CodeRabbit CLI, on the path and signed in,
// wherever a repo config has its review on. A review that can't run leaves the
// change a draft for the owner, so a CLI missing or signed out fails here,
// where it shows, rather than at each run.
func (e *env) codeRabbitChecks(ctx context.Context) []doctor.Result {
	const name, fix = "coderabbit", "install the CodeRabbit CLI, then sign in to it with coderabbit auth login"
	if c, err := loadConfig(e.orchPath); err == nil {
		names := c.repoNames()
		resolve := e.passRepoResolver(ctx, c.GitHub)
		anyOn := false
		for _, repo := range names {
			if ctx.Err() != nil {
				anyOn = true
				break
			}
			cfg, rerr := resolve(repo)
			if rerr != nil {
				anyOn = true
				break
			}
			if cfg.EffectiveReviewProvider() == repoconfig.ReviewProviderCodeRabbit {
				anyOn = true
				break
			}
		}
		if ctx.Err() == nil && len(names) > 0 && !anyOn {
			return []doctor.Result{{Name: name, Status: doctor.OK, Detail: "off for every repo (all use agy or off)"}}
		}
	}
	found := doctor.Program(name, fix, false)
	if found.Status != doctor.OK {
		return []doctor.Result{found}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	const signIn = "coderabbit sign-in"
	runner := coderabbit.Runner{Bin: name, Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"}}
	in, err := runner.SignedIn(ask)
	switch {
	case err != nil:
		return []doctor.Result{found, {Name: signIn, Status: doctor.Fail, Detail: err.Error(), Fix: "coderabbit auth login"}}
	case !in:
		return []doctor.Result{found, {Name: signIn, Status: doctor.Fail, Fix: "coderabbit auth login",
			Detail: "the CLI isn't signed in, so its reviews fail, and each change goes up as a draft for you"}}
	}
	return []doctor.Result{found, {Name: signIn, Status: doctor.OK, Detail: "signed in"}}
}

// maxPages bounds each listing GitHub pages: a hundred a page.
const maxPages = 10

// permissionsCheck checks that each of the App's installations the login
// reaches lets it read a pull request's checks, commit statuses, and Actions
// job logs: an App made before the resolver read them lacks them, and then a
// draft goes ready without waiting for its checks or fix rounds see only
// check summaries.
func accountCheckName(base, accountID string, total int) string {
	if total > 1 && accountID != "" {
		return base + " (" + accountID + ")"
	}
	return base
}

func accountLoginHint(accountID string, total int, token bool) string {
	cmd := "agy-orchestrator login"
	if total > 1 && accountID != "" {
		cmd += " --account " + accountID
	}
	if token {
		cmd += " --token"
	}
	return cmd
}

func (e *env) permissionsCheck(ctx context.Context, ac app.Config, total int) doctor.Result {
	name := accountCheckName("App permissions", ac.AccountID, total)
	const fix = "in the App's settings, under Permissions, set Actions, Checks and Commit statuses to Read-only, then approve the change on each installation"
	const actionsFix = "in the App's settings, under Permissions, set Actions to Read-only, then approve the change on each installation"
	if ac.IsTokenAuth() {
		return doctor.Result{Name: name, Status: doctor.Warn,
			Detail: "not checked in personal access token mode (fine-grained tokens have no Checks permission, so GitHub Check Runs can go unread and drafts can go ready before CI finishes)",
			Fix:    "check on GitHub that this fine-grained token has Contents, Issues and Pull requests read and write, Actions and Commit statuses read-only, and no Workflows permission, on only your target repositories"}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	client, _, err := app.NewSession(ac).Client(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: accountLoginHint(ac.AccountID, total, false)}
	}
	var lackingChecks, lackingActions []string
	n := 0
	for page := 1; page <= maxPages; page++ {
		var installs struct {
			Installations []struct {
				Account struct {
					Login string `json:"login"`
				} `json:"account"`
				Permissions map[string]string `json:"permissions"`
			} `json:"installations"`
		}
		if err := client.Do(ask, http.MethodGet, fmt.Sprintf("/user/installations?per_page=100&page=%d", page), nil, &installs); err != nil {
			return doctor.Result{Name: name, Status: doctor.Warn, Detail: "the App's installations can't be read: " + err.Error()}
		}
		for _, in := range installs.Installations {
			n++
			if !reads(in.Permissions["checks"]) || !reads(in.Permissions["statuses"]) {
				lackingChecks = append(lackingChecks, in.Account.Login)
			}
			if !reads(in.Permissions["actions"]) {
				lackingActions = append(lackingActions, in.Account.Login)
			}
		}
		if len(installs.Installations) < 100 {
			break
		}
	}
	switch {
	case n == 0:
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "the App has no installation the login reaches", Fix: "install the App on the repositories it works on"}
	case len(lackingChecks) > 0:
		return doctor.Result{Name: name, Status: doctor.Warn, Fix: fix,
			Detail: "the App can't read checks and commit statuses on " + strings.Join(lackingChecks, ", ") + ", so a draft there goes ready without waiting for its checks"}
	case len(lackingActions) > 0:
		return doctor.Result{Name: name, Status: doctor.Warn, Fix: actionsFix,
			Detail: "the App can't read Actions job logs on " + strings.Join(lackingActions, ", ") + ", so fix rounds only see check summaries"}
	}
	where := "its installation"
	if n > 1 {
		where = fmt.Sprintf("all %d of its installations", n)
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: "actions, checks and commit statuses readable on " + where}
}

// reads reports whether a permission's level, as GitHub gives it, lets the
// App read.
func reads(level string) bool { return level == "read" || level == "write" }

// loginCheck checks the owner's login: there, theirs, and taken by GitHub
// as theirs, renewed first if it is due.
func (e *env) loginCheck(ctx context.Context, ac app.Config, total int) doctor.Result {
	name := accountCheckName("GitHub login", ac.AccountID, total)
	loginHint := accountLoginHint(ac.AccountID, total, ac.IsTokenAuth())
	login := ac.LoginPath()
	store := githubauth.Store{Path: login}
	t, err := store.Load()
	if errors.Is(err, githubauth.ErrLoginNeeded) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "no login at " + login, Fix: loginHint}
	} else if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: loginHint}
	}
	if !strings.EqualFold(t.Login, ac.Owner) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "the login is " + t.Login + "'s, and account " + ac.AccountID + "'s owner is " + ac.Owner,
			Fix: loginHint + ", as " + ac.Owner}
	}
	if ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(t.Access) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "token mode requires a fine-grained personal access token (github_pat_...)",
			Fix: accountLoginHint(ac.AccountID, total, true)}
	}
	if !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(t.Access) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "the login is a personal access token, which app mode refuses",
			Fix: accountLoginHint(ac.AccountID, total, false) + ", or agy-orchestrator account set " + ac.AccountID + " --mode token"}
	}
	a := ac.GitHubApp()
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	who, err := (githubauth.Source{App: a, Store: store}).Who(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: loginHint + ", or check the network"}
	}
	if !strings.EqualFold(who, ac.Owner) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "GitHub takes the login as " + who + "'s, and account " + ac.AccountID + "'s owner is " + ac.Owner,
			Fix: loginHint + ", as " + ac.Owner}
	}
	// Who renews a login that is due, and saves it: the one that lasts is
	// the new one.
	if t, err = store.Load(); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: loginHint}
	}
	if !t.RefreshExpires.IsZero() && time.Until(t.RefreshExpires) < 14*24*time.Hour {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: who + "'s login ends " + t.RefreshExpires.Local().Format("2006-01-02"),
			Fix: loginHint + ", before then"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: who + ", taken by GitHub"}
}

// reachCheck checks that a repo's clone URL names a repo on GitHub, where
// the orchestrator finds tickets and publishes, and that git reaches it and
// its base branch over HTTPS with the bound account token (or SSH when
// explicitly configured with an SSH clone_url).
func (e *env) reachCheck(ctx context.Context, repo string, cfg repoconfig.Config) []doctor.Result {
	name, url := "repo "+repo, gitx.Redacted(cfg.CloneURL)
	var rs []doctor.Result
	web := ""
	if ac, err := e.resolveAccountConfig(cfg.Account, cfg); err == nil {
		web = ac.Web
	}
	if _, _, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, web); err != nil {
		rs = append(rs, doctor.Result{Name: name, Status: doctor.Fail, Detail: url + " is not a repo on GitHub, where tickets are found and published",
			Fix: "set clone_url to the repo's HTTPS or SSH URL, such as https://github.com/owner/repo.git"})
	}
	ctx, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	if e.reach != nil {
		err := e.reach(ctx, cfg.CloneURL, cfg.BaseBranch)
		return append(rs, reachResult(name, url, cfg, err, false))
	}
	if gitx.IsHTTPSURL(cfg.CloneURL) {
		auth, _, err := e.httpsAuthFor(ctx, cfg.Account, cfg)
		if err != nil {
			return append(rs, doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(),
				Fix: "bind a logged-in GitHub account with agy-orchestrator repo set " + repo + " --account ID"})
		}
		err = gitx.ReachHTTPS(ctx, cfg.CloneURL, cfg.BaseBranch, auth)
		return append(rs, reachResult(name, url, cfg, err, true))
	}
	err := gitx.Reach(ctx, cfg.CloneURL, cfg.BaseBranch)
	return append(rs, reachResult(name, url, cfg, err, false))
}

func reachResult(name, url string, cfg repoconfig.Config, err error, httpsMode bool) doctor.Result {
	if err == nil {
		return doctor.Result{Name: name, Status: doctor.OK, Detail: url + " has " + cfg.BaseBranch}
	}
	fix := "check that the SSH agent holds a key GitHub takes: ssh -T git@github.com"
	switch {
	case errors.Is(err, gitx.ErrNoBranch):
		fix = "set base_branch to a branch the repo has"
	case httpsMode:
		fix = "check the bound GitHub account login and repository access: agy-orchestrator doctor"
	case !strings.HasPrefix(cfg.CloneURL, "git@") && !strings.HasPrefix(cfg.CloneURL, "ssh://"):
		fix = "set clone_url to an HTTPS URL (https://github.com/owner/repo.git) or an SSH override (git@github.com:owner/repo.git)"
	}
	return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: fix}
}

// modelsCheck checks the models as serve takes them, and that Ollama has
// pulled them.
func modelsCheck(ctx context.Context, m models.Config, orchPath string) doctor.Result {
	const name = "models"
	if err := m.Validate(); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "fix models in " + orchPath + ": serve refuses them"}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	missing, err := models.Missing(ask, m)
	switch {
	case err != nil:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "start Ollama: ollama serve"}
	case len(missing) > 0:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "not pulled: " + strings.Join(missing, ", "),
			Fix: "ollama pull " + strings.Join(missing, " && ollama pull ")}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: m.Provider + ": " + m.Fast + ", " + m.Strong}
}

// jiraCheck checks Jira's token file, and that Jira takes the token.
func (e *env) jiraCheck(ctx context.Context) doctor.Result {
	const name = "Jira"
	// The config and the token are read together, under the lock a save on
	// the page holds while it writes the two, as serve reads them.
	edits.Lock()
	c, err := loadConfig(e.orchPath)
	var token string
	if err == nil && c.Jira != nil {
		token, err = readSecret(app.ExpandHome(c.Jira.TokenFile))
	}
	edits.Unlock()
	j := c.Jira
	switch {
	case err != nil && j != nil:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "put an API token of yours in " + j.TokenFile + ", mode 600"}
	case err != nil:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "fix " + e.orchPath}
	case j == nil:
		return doctor.Result{Name: name, Status: doctor.OK, Detail: "not set up"}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	unsure, err := jiraSite(ask, e.jiraHTTP, *j)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "set cloud_id to the one " + j.BaseURL + "/_edge/tenant_info names"}
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+token))
	who, err := (&tickets.Jira{BaseURL: j.BaseURL, API: j.api(), Auth: auth, HTTP: e.jiraHTTP}).Myself(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: j.hint()}
	}
	if unsure != "" {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: j.BaseURL + ", as " + who + "; the site couldn't say the cloud ID is its own: " + unsure,
			Fix: "check that cloud_id is the one " + j.BaseURL + "/_edge/tenant_info names"}
	}
	if len(j.Projects) == 0 {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: j.BaseURL + ", as " + who + "; no projects selected",
			Fix: "select a project on the Setup page, or run agy-orchestrator jira set --project KEY"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: j.BaseURL + ", as " + who}
}

// teamsCheck checks Teams's webhook file, and that it holds an https
// webhook URL.
func (e *env) teamsCheck() doctor.Result {
	const name = "Teams"
	edits.Lock()
	c, err := loadConfig(e.orchPath)
	var raw string
	if err == nil && c.Teams != nil {
		raw, err = readSecret(app.ExpandHome(c.Teams.WebhookFile))
	}
	edits.Unlock()
	t := c.Teams
	switch {
	case err != nil && t != nil:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator teams set, or put the webhook URL in " + t.WebhookFile + ", mode 600"}
	case err != nil:
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "fix " + e.orchPath}
	case t == nil:
		return doctor.Result{Name: name, Status: doctor.OK, Detail: "not set up"}
	}
	if _, err := notify.CheckTeamsURL(raw); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator teams set"}
	}
	if t.Off {
		return doctor.Result{Name: name, Status: doctor.OK, Detail: t.WebhookFile + " (off)"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: t.WebhookFile}
}

// checkCommands are a repo config's checks' commands.
func checkCommands(cfg repoconfig.Config) []repoconfig.Command {
	var out []repoconfig.Command
	for _, ch := range cfg.Checks {
		out = append(out, ch.Command)
	}
	return out
}

// repoNames are the repo configs the orchestrator's sources name, each once.
func (c config) repoNames() []string {
	var names []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, g := range c.GitHub {
		add(g.Repo)
	}
	for _, s := range c.Schedules {
		add(s.Repo)
	}
	return names
}

// activeRepoSet reports which repositories in c are active, starred, set up,
// or named by an enabled schedule.
func (c config) activeRepoSet() map[string]bool {
	active := map[string]bool{}
	for _, g := range c.GitHub {
		if !g.Off || g.Starred || g.IsSetUp() {
			active[g.Repo] = true
		}
	}
	for _, s := range c.Schedules {
		if !s.Off && s.Repo != "" {
			active[s.Repo] = true
		}
	}
	return active
}

// activeRepoNames are the active, starred, set-up, or scheduled repositories
// in c, each once in config order.
func (c config) activeRepoNames() []string {
	active := c.activeRepoSet()
	var names []string
	for _, name := range c.repoNames() {
		if active[name] {
			names = append(names, name)
		}
	}
	return names
}

// folders are the framework's folders on this machine, each once: the
// configs', the login's, the orchestrator's state, the worker's results,
// the queue and the work root.
func (e *env) folders(work string) []string {
	var dirs []string
	seen := map[string]bool{}
	candidates := []string{filepath.Dir(e.orchPath), filepath.Dir(e.appPath), app.AccountsDir(e.appPath)}
	for _, p := range e.accountLoginPaths() {
		candidates = append(candidates, filepath.Dir(p))
	}
	candidates = append(candidates, e.stateRoot, e.outputs, e.queueDir, work)
	for _, d := range candidates {
		if a, err := filepath.Abs(d); err == nil && !seen[a] {
			seen[a] = true
			dirs = append(dirs, a)
		}
	}
	return dirs
}

// apart refuses a work root from which agy could reach what the
// orchestrator trusts, as serve --shared-user does: its state, the
// worker's results and the queue, none of which may hold the work root or
// sit in it; the configs, the login, and agy's own settings; or the
// owner's home folder, all of which it could then write.
// work is resolved.
func (e *env) apart(work, settings string) error {
	if home, err := os.UserHomeDir(); err == nil {
		switch in, err := within(home, work); {
		case err != nil:
			return err
		case in:
			return fmt.Errorf("--work %s holds your home folder, all of which agy could then write", work)
		}
	}
	for _, d := range []struct{ flag, dir string }{{"--state", e.stateRoot}, {"--outputs", e.outputs}, {"--queue", e.queueDir}} {
		for _, p := range [][2]string{{d.dir, work}, {work, d.dir}} {
			switch in, err := within(p[0], p[1]); {
			case err != nil:
				return err
			case in:
				return fmt.Errorf("%s %s and --work %s must be separate: agy can write the work root", d.flag, d.dir, work)
			}
		}
	}
	checkFiles := []struct{ what, path string }{
		{"--orchestrator", e.orchPath},
		{"--app", e.appPath},
		{"accounts directory", app.AccountsDir(e.appPath)},
		{"agy's settings", settings},
	}
	for _, p := range e.accountLoginPaths() {
		checkFiles = append(checkFiles, struct{ what, path string }{"the login", p})
	}
	for _, f := range checkFiles {
		switch in, err := within(f.path, work); {
		case err != nil:
			return err
		case in:
			return fmt.Errorf("%s %s is inside --work %s, which agy can write", f.what, f.path, work)
		}
	}
	return nil
}

// within reports whether path is dir or inside it: as spelled, links
// resolved, and where dir exists by what the two name, as layout.Within
// judges, so no link, firmlink or difference of case hides one in the
// other. Neither need exist.
func within(path, dir string) (bool, error) {
	p, err := resolved(path)
	if err != nil {
		return false, err
	}
	d, err := resolved(dir)
	if err != nil {
		return false, err
	}
	if doctor.Inside(p, d) {
		return true, nil
	}
	switch _, err := os.Stat(d); {
	case errors.Is(err, os.ErrNotExist):
		// Nothing is in a folder yet to be made, but by its name.
		return false, nil
	case err != nil:
		return false, err
	}
	return layout.Within(p, d)
}

// resolved is path made absolute, with the links in the part of it that
// exists resolved, as serve resolves the work root once it is made.
func resolved(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for p, rest := abs, ""; ; {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(resolved, rest), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// self is this binary's path, its links resolved, as start records it.
func self() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

// jobCheck says whether the background job start installs runs the binary
// at me. One installed from another build, such as a checkout's before an
// install from a release, runs that one still, and fails at every login
// once it is gone.
func jobCheck(home, me string) doctor.Result {
	const name = "background job"
	plist, err := os.ReadFile(launchd.Path(home, jobLabel))
	if errors.Is(err, os.ErrNotExist) {
		return doctor.Result{Name: name, Status: doctor.OK, Detail: "none installed; agy-orchestrator start installs it"}
	}
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator stop, then agy-orchestrator start"}
	}
	prog, err := launchd.Program(plist)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator start, which writes the job again"}
	}
	if _, err := os.Stat(prog); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "it runs " + prog + ", which is gone, so it fails at every login",
			Fix: "agy-orchestrator start, with this binary, which switches the job to it"}
	}
	if resolved, err := filepath.EvalSymlinks(prog); err == nil {
		prog = resolved
	}
	if prog != me {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "it runs " + prog + ", not this binary, " + me,
			Fix: "agy-orchestrator start, with this binary, which switches the job to it"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: "runs this binary"}
}
