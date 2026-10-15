package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/doctor"
	"github.com/jkjamies/agy-sdlc/internal/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/gitx"
	"github.com/jkjamies/agy-sdlc/internal/models"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
	"github.com/jkjamies/agy-sdlc/internal/worker"
)

// doctorCmd checks this machine as serve --shared-user would use it, and
// says how to fix what isn't ready. It changes nothing, and exits 1 when a
// check fails.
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
// folders, the configs, the login, each repo's remote and its tools, agy's
// permissions, and Jira, the models and the webhooks where configured.
func (e *env) doctor(ctx context.Context, work, settings string) []doctor.Result {
	var rs []doctor.Result
	add := func(r ...doctor.Result) { rs = append(rs, r...) }
	add(doctor.Program("git", "install git, such as with xcode-select --install", false))
	add(doctor.Program("agy", "install Antigravity's CLI, then sign in to it", false))
	add(doctor.Program("coderabbit", "install the CodeRabbit CLI, then sign in to it", false))
	if runtime.GOOS == "darwin" {
		add(doctor.Program("terminal-notifier", "brew install terminal-notifier, so a click on a notice opens its pull request", true))
	}
	root := filepath.Dir(e.orchPath)
	for _, dir := range []string{root, filepath.Dir(app.ExpandHome(app.DefaultLogin)), e.stateRoot, e.outputs, e.queueDir, work} {
		add(doctor.Private(dir))
	}
	ac, err := app.Load(e.appPath)
	if err != nil {
		add(doctor.Result{Name: "App config", Status: doctor.Fail, Detail: err.Error(),
			Fix: "agy-orchestrator init --client-id <the App's client ID> --owner <your GitHub login>"})
	} else {
		add(doctor.Result{Name: "App config", Status: doctor.OK, Detail: "client " + ac.ClientID + ", owner " + ac.Owner})
		add(e.loginCheck(ctx, ac))
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		add(doctor.Result{Name: "orchestrator config", Status: doctor.Fail, Detail: err.Error(),
			Fix: "agy-orchestrator init --repo <a repo config's name>, or edit " + e.orchPath})
		return rs
	}
	add(doctor.Result{Name: "orchestrator config", Status: doctor.OK, Detail: e.orchPath})
	var commands [][]string
	programs := map[string]bool{}
	for _, name := range c.repoNames() {
		cfg, err := repoconfig.Load(e.configDir, name)
		if err != nil {
			add(doctor.Result{Name: "repo " + name, Status: doctor.Fail, Detail: err.Error(),
				Fix: "add " + filepath.Join(e.configDir, name+".json") + ", as config/repos/kodalitywasm.json is"})
			continue
		}
		reach, cancel := context.WithTimeout(ctx, doctorWait)
		if err := gitx.Reach(reach, cfg.CloneURL, cfg.BaseBranch); err != nil {
			add(doctor.Result{Name: "repo " + name, Status: doctor.Fail, Detail: err.Error(),
				Fix: "check that the SSH agent holds a key GitHub takes: ssh -T git@github.com"})
		} else {
			add(doctor.Result{Name: "repo " + name, Status: doctor.OK, Detail: cfg.CloneURL + " has " + cfg.BaseBranch})
		}
		cancel()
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
	add(doctor.AgyPermissions(settings, work, commands)...)
	if j := c.Jira; j != nil {
		add(jiraCheck(ctx, j))
	}
	if m := c.Models; m != nil {
		ask, cancel := context.WithTimeout(ctx, doctorWait)
		missing, err := models.Missing(ask, *m)
		cancel()
		switch {
		case err != nil:
			add(doctor.Result{Name: "models", Status: doctor.Fail, Detail: err.Error(), Fix: "start Ollama: ollama serve"})
		case len(missing) > 0:
			add(doctor.Result{Name: "models", Status: doctor.Fail, Detail: "not pulled: " + strings.Join(missing, ", "),
				Fix: "ollama pull " + strings.Join(missing, " && ollama pull ")})
		default:
			add(doctor.Result{Name: "models", Status: doctor.OK, Detail: m.Provider + ": " + m.Fast + ", " + m.Strong})
		}
	}
	if w := c.Webhooks; w != nil {
		for _, f := range []string{w.GitHubSecretFile, w.JiraSecretFile} {
			if f == "" {
				continue
			}
			secret, err := readSecret(app.ExpandHome(f))
			switch {
			case err != nil:
				add(doctor.Result{Name: "webhook secret", Status: doctor.Fail, Detail: err.Error(), Fix: "make one: openssl rand -hex 32 > " + f})
			case len(secret) < minSecret:
				add(doctor.Result{Name: "webhook secret", Status: doctor.Fail, Detail: f + " is shorter than 32 characters", Fix: "make one: openssl rand -hex 32 > " + f})
			default:
				add(doctor.Result{Name: "webhook secret", Status: doctor.OK, Detail: f})
			}
		}
	}
	return rs
}

// loginCheck checks the owner's login: there, theirs, and taken by GitHub,
// renewed first if it is due.
func (e *env) loginCheck(ctx context.Context, ac app.Config) doctor.Result {
	const name = "GitHub login"
	login := e.loginFile(ac.LoginPath())
	t, err := (githubauth.Store{Path: login}).Load()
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
	if _, err := (githubauth.Source{App: a, Store: githubauth.Store{Path: login}}).Who(ask); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "agy-orchestrator login, or check the network"}
	}
	if !t.RefreshExpires.IsZero() && time.Until(t.RefreshExpires) < 14*24*time.Hour {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: t.Login + "'s login ends " + t.RefreshExpires.Local().Format("2006-01-02"),
			Fix: "agy-orchestrator login, before then"}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: t.Login + ", taken by GitHub"}
}

// jiraCheck checks Jira's token file, and that Jira takes the token.
func jiraCheck(ctx context.Context, j *jiraConfig) doctor.Result {
	const name = "Jira"
	token, err := readSecret(app.ExpandHome(j.TokenFile))
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "put an API token of yours in " + j.TokenFile + ", mode 600"}
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+token))
	ask, cancel := context.WithTimeout(ctx, doctorWait)
	defer cancel()
	who, err := (&tickets.Jira{BaseURL: j.BaseURL, API: j.api(), Auth: auth}).Myself(ask)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: err.Error(), Fix: "check base_url and email, and make a new API token if this one was revoked"}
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
			add(c.Jira.Projects[k])
		}
	}
	return names
}
