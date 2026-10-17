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
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/gitx"
	"github.com/jkjamies/agy-sdlc/internal/launchd"
	"github.com/jkjamies/agy-sdlc/internal/models"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
	"github.com/jkjamies/agy-sdlc/internal/worker"
)

// doctorCmd checks this machine as serve --shared-user would use it, and
// says how to fix what isn't ready, and exits 1 when a check fails. It
// changes nothing but the login, which it renews when that is due, as
// every command that uses it does.
func doctorCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("doctor")
	work := fs.String("work", filepath.Join(home, ".agy-sdlc", "work"), "the work root agy may write, as serve --shared-user has it")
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

// configsCheck says whether the repo configs' folder is there, and how
// many configs it holds.
func (e *env) configsCheck() doctor.Result {
	entries, err := os.ReadDir(e.configDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return doctor.Result{Name: "repo configs", Status: doctor.Fail, Detail: e.configDir + " doesn't exist",
			Fix: "agy-orchestrator init makes it; then add one JSON file per target repo, " + configExample}
	case err != nil:
		return doctor.Result{Name: "repo configs", Status: doctor.Fail, Detail: err.Error(), Fix: "give --config the folder of repo configs"}
	}
	n := 0
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".json") {
			n++
		}
	}
	return doctor.Result{Name: "repo configs", Status: doctor.OK, Detail: fmt.Sprintf("%s: %d", e.configDir, n)}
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
	add(e.configsCheck())
	ac, err := app.Load(e.appPath)
	if err != nil {
		add(doctor.Result{Name: "App config", Status: doctor.Fail, Detail: err.Error(),
			Fix: "agy-orchestrator init --client-id <the App's client ID> --owner <your GitHub login>"})
	} else {
		add(doctor.Result{Name: "App config", Status: doctor.OK, Detail: "client " + ac.ClientID + ", owner " + ac.Owner})
		login := e.loginCheck(ctx, ac)
		add(login)
		if login.Status != doctor.Fail {
			ac.Login = e.loginFile(ac.LoginPath())
			add(e.permissionsCheck(ctx, ac))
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
	case len(c.GitHub) == 0 && c.Jira == nil:
		add(doctor.Result{Name: "ticket sources", Status: doctor.Fail, Detail: "none yet: serve runs, and takes no tickets",
			Fix: "agy-orchestrator repo add OWNER/REPO --issues, or agy-orchestrator jira set"})
	case !c.taking():
		add(doctor.Result{Name: "ticket sources", Status: doctor.Warn, Detail: "every one is off: no new tickets are taken, and those already taken go on",
			Fix: "agy-orchestrator repo issues NAME on, or agy-orchestrator jira on"})
	}
	var commands [][]string
	programs := map[string]bool{}
	for _, name := range c.repoNames() {
		cfg, err := repoconfig.Load(e.configDir, name)
		if err != nil {
			add(doctor.Result{Name: "repo " + name, Status: doctor.Fail, Detail: err.Error(),
				Fix: "add " + filepath.Join(e.configDir, name+".json") + ", " + configExample})
			continue
		}
		add(reachCheck(ctx, name, cfg)...)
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
	add(doctor.AgyPermissions(settings, w, root, commands)...)
	if c.Jira != nil {
		add(e.jiraCheck(ctx))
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
// wherever a repo config has its review on, as each does unless turned off.
// A review that can't run leaves the change a draft for the owner, so a CLI
// missing or signed out fails here, where it shows, rather than at each run.
func (e *env) codeRabbitChecks(ctx context.Context) []doctor.Result {
	const name, fix = "coderabbit", "install the CodeRabbit CLI, then sign in to it with coderabbit auth login"
	if names, err := e.repoConfigNames(); err == nil && len(names) > 0 && !slices.ContainsFunc(names, e.reviewedByCodeRabbit) {
		return []doctor.Result{{Name: name, Status: doctor.OK, Detail: "off for every repo config: their changes go up as drafts for you"}}
	}
	found := doctor.Program(name, fix, false)
	if found.Status != doctor.OK {
		return []doctor.Result{found}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	const signIn = "coderabbit sign-in"
	in, err := (coderabbit.Runner{Bin: name, Env: []string{"CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true"}}).SignedIn(ask)
	switch {
	case err != nil:
		return []doctor.Result{found, {Name: signIn, Status: doctor.Fail, Detail: err.Error(), Fix: "coderabbit auth login"}}
	case !in:
		return []doctor.Result{found, {Name: signIn, Status: doctor.Fail, Fix: "coderabbit auth login",
			Detail: "the CLI isn't signed in, so its reviews fail, and each change goes up as a draft for you"}}
	}
	return []doctor.Result{found, {Name: signIn, Status: doctor.OK, Detail: "signed in"}}
}

// reviewedByCodeRabbit reports whether the repo config name has the
// CodeRabbit review on: one that can't be read may, so it counts as on.
func (e *env) reviewedByCodeRabbit(name string) bool {
	cfg, err := repoconfig.Load(e.configDir, name)
	return err != nil || !cfg.CodeRabbitOff
}

// permissionsCheck checks that each of the App's installations the login
// reaches lets it read a pull request's checks and commit statuses: an App
// made before the resolver read them has neither, and then a draft goes
// ready without waiting for its checks.
func (e *env) permissionsCheck(ctx context.Context, ac app.Config) doctor.Result {
	const name = "App permissions"
	const fix = "in the App's settings, under Permissions, set Checks and Commit statuses to Read-only, then approve the change on each installation"
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	client, _, err := app.NewSession(ac).Client(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator login"}
	}
	var lacking []string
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
				lacking = append(lacking, in.Account.Login)
			}
		}
		if len(installs.Installations) < 100 {
			break
		}
	}
	switch {
	case n == 0:
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "the App has no installation the login reaches", Fix: "install the App on the repositories it works on"}
	case len(lacking) > 0:
		return doctor.Result{Name: name, Status: doctor.Warn, Fix: fix,
			Detail: "the App can't read checks and commit statuses on " + strings.Join(lacking, ", ") + ", so a draft there goes ready without waiting for its checks"}
	}
	where := "its installation"
	if n > 1 {
		where = fmt.Sprintf("all %d of its installations", n)
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: "checks and commit statuses readable on " + where}
}

// reads reports whether a permission's level, as GitHub gives it, lets the
// App read.
func reads(level string) bool { return level == "read" || level == "write" }

// loginCheck checks the owner's login: there, theirs, and taken by GitHub
// as theirs, renewed first if it is due.
func (e *env) loginCheck(ctx context.Context, ac app.Config) doctor.Result {
	const name = "GitHub login"
	login := e.loginFile(ac.LoginPath())
	store := githubauth.Store{Path: login}
	t, err := store.Load()
	if errors.Is(err, githubauth.ErrLoginNeeded) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "no login at " + login, Fix: "agy-orchestrator login"}
	} else if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator login"}
	}
	if !strings.EqualFold(t.Login, ac.Owner) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "the login is " + t.Login + "'s, and the App config's owner is " + ac.Owner,
			Fix: "agy-orchestrator login, as " + ac.Owner}
	}
	a, _, err := app.LoginApp(e.appPath)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error()}
	}
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	who, err := (githubauth.Source{App: a, Store: store}).Who(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator login, or check the network"}
	}
	if !strings.EqualFold(who, ac.Owner) {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "GitHub takes the login as " + who + "'s, and the App config's owner is " + ac.Owner,
			Fix: "agy-orchestrator login, as " + ac.Owner}
	}
	// Who renews a login that is due, and saves it: the one that lasts is
	// the new one.
	if t, err = store.Load(); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator login"}
	}
	if !t.RefreshExpires.IsZero() && time.Until(t.RefreshExpires) < 14*24*time.Hour {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: who + "'s login ends " + t.RefreshExpires.Local().Format("2006-01-02"),
			Fix: "agy-orchestrator login, before then"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: who + ", taken by GitHub"}
}

// reachCheck checks that a repo's clone URL names a repo on GitHub, where
// the orchestrator finds tickets and publishes, and that git reaches it and
// its base branch as the worker's clone does.
func reachCheck(ctx context.Context, repo string, cfg repoconfig.Config) []doctor.Result {
	name, url := "repo "+repo, gitx.Redacted(cfg.CloneURL)
	var rs []doctor.Result
	if _, _, err := app.GitHubRepo(cfg.CloneURL); err != nil {
		rs = append(rs, doctor.Result{Name: name, Status: doctor.Fail, Detail: url + " is not a repo on github.com, where tickets are found and published",
			Fix: "set clone_url to the repo's SSH URL, such as git@github.com:owner/repo.git"})
	}
	ctx, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	err := gitx.Reach(ctx, cfg.CloneURL, cfg.BaseBranch)
	fix := "check that the SSH agent holds a key GitHub takes: ssh -T git@github.com"
	switch {
	case err == nil:
		return append(rs, doctor.Result{Name: name, Status: doctor.OK, Detail: url + " has " + cfg.BaseBranch})
	case errors.Is(err, gitx.ErrNoBranch):
		fix = "set base_branch to a branch the repo has"
	case !strings.HasPrefix(cfg.CloneURL, "git@") && !strings.HasPrefix(cfg.CloneURL, "ssh://"):
		fix = "clone over SSH, as git@github.com:owner/repo.git does: git has no login for other URLs, so only a public repo is read"
	}
	return append(rs, doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: fix})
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
	return doctor.Result{Name: name, Status: doctor.OK, Detail: j.BaseURL + ", as " + who}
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
	if c.Jira != nil {
		keys := make([]string, 0, len(c.Jira.Projects))
		for k := range c.Jira.Projects {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			for _, r := range c.Jira.Projects[k].Repos {
				add(r)
			}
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
	for _, d := range []string{filepath.Dir(e.orchPath), filepath.Dir(e.appPath), filepath.Dir(e.login()), e.stateRoot, e.outputs, e.queueDir, work} {
		if a, err := filepath.Abs(d); err == nil && !seen[a] {
			seen[a] = true
			dirs = append(dirs, a)
		}
	}
	return dirs
}

// apart refuses a work root from which agy could reach what the
// orchestrator trusts, as serve --shared-user does: its state, the
// worker's results, the queue and the repo configs, none of which may hold
// the work root or sit in it; the other configs, the login, and agy's own
// settings; or the owner's home folder, all of which it could then write.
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
	for _, d := range []struct{ flag, dir string }{{"--state", e.stateRoot}, {"--outputs", e.outputs}, {"--queue", e.queueDir}, {"--config", e.configDir}} {
		for _, p := range [][2]string{{d.dir, work}, {work, d.dir}} {
			switch in, err := within(p[0], p[1]); {
			case err != nil:
				return err
			case in:
				return fmt.Errorf("%s %s and --work %s must be separate: agy can write the work root", d.flag, d.dir, work)
			}
		}
	}
	for _, f := range []struct{ what, path string }{{"--orchestrator", e.orchPath}, {"--app", e.appPath}, {"the login", e.login()}, {"agy's settings", settings}} {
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
// resolved, and where dir exists by what the two name, as run.Within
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
	return run.Within(p, d)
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
