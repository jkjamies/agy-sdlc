package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/notify"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// setup is serve's side of the setup page: it reads and writes the
// configs, the login and the token files in ~/.agy-sdlc, and keeps nothing
// of its own but a GitHub login in progress.
type setup struct {
	e              *env
	work, settings string // where doctor looks, as serve has them
	// notifier is the config's, nil when notifications are off.
	notifier func(ctx context.Context, n notify.Notice) error
	// restart stops serve for launchd to start again; nil when nothing
	// would.
	restart func()
	// stop ends serve cleanly, which launchd doesn't start again. Under
	// launchd, job is the file it starts it from at login.
	stop        func()
	job         string
	runSchedule func(ctx context.Context, id string) (string, error)

	// saving is held across each write of a login file from the page, and
	// before mu, so a rollback or a stale device login can't overwrite a newer
	// save.
	saving      sync.Mutex
	mu          sync.Mutex
	logins      map[string]*accountLogin
	lastLogin   string
	notifySetup func()
	closed      bool // serve has stopped, so no login starts
}

// setupWait bounds the slowest setup action, every doctor check, with room
// to answer.
const setupWait = doctorPageWait + 30*time.Second

// File is a config file to edit on the page, as edit opens it.
func (s *setup) File(kind, name string) (page.FileView, error) {
	f, err := s.e.file(kind, name)
	if err != nil {
		return page.FileView{}, err
	}
	b, err := f.Read()
	if errors.Is(err, os.ErrNotExist) && kind == "orchestrator" {
		b, err = []byte("{}\n"), nil
	}
	if err != nil {
		return page.FileView{}, err
	}
	// What looks like a credential isn't shown: a secret goes in a file of
	// its own, which the config names.
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return page.FileView{}, fmt.Errorf("%s holds what looks like a credential (%s), so it isn't shown here: move it to a file of its own, with agy-orchestrator edit", f.Path, strings.Join(found, ", "))
	}
	return page.FileView{Kind: kind, Name: name, Title: f.Title(), Path: f.Path, Content: string(b)}, nil
}

// SaveFile saves an edit of a config file, as edit does.
func (s *setup) SaveFile(kind, name, content string) (string, error) {
	f, err := s.e.file(kind, name)
	if err != nil {
		return "", err
	}
	if err := f.Replace([]byte(content)); err != nil {
		return "", err
	}
	return "Saved " + f.Title() + ", " + f.Path + ".", nil
}

// AgyRules adds the rules agy needs to its settings, as agy-rules --write
// does.
func (s *setup) AgyRules() (string, error) {
	w, err := resolved(s.work)
	if err != nil {
		return "", fmt.Errorf("the work root: %w", err)
	}
	rules, _ := agyRules(s.e, w)
	return addAgyRules(s.settings, rules)
}

// page is what the setup page calls.
func (s *setup) page() *page.Setup {
	p := &page.Setup{
		State: s.State, StartLogin: s.StartLogin, Login: s.Login,
		AccountAdd: s.AccountAdd, AccountEdit: s.AccountEdit, AccountToken: s.AccountToken,
		AccountLogout: s.AccountLogout, AccountRefresh: s.AccountRefresh, AccountsSyncAll: s.AccountsSyncAll,
		AccountRemove: s.AccountRemove, Defaults: s.Defaults,
		Jira: s.Jira, JiraPreview: s.JiraPreview, JiraOn: s.JiraOn,
		Teams: s.Teams, TeamsOn: s.TeamsOn,
		Tickets: s.Tickets, ReviewProvider: s.ReviewProvider, CodeRabbit: s.CodeRabbit, CodeRabbitDeep: s.CodeRabbitDeep,
		CodeRabbitPR: s.CodeRabbitPR, CodeRabbitMinSeverity: s.CodeRabbitMinSeverity, CodeRabbitVerify: s.CodeRabbitVerify,
		Star: s.Star, Repo: s.Repo, RepoAccount: s.RepoAccount, Infer: s.Infer,
		AgentModel: s.AgentModel, Hydrator: s.Hydrator, HydratorMCP: s.HydratorMCP, HydratorMCPSync: s.HydratorMCPSync,
		Verifier: s.Verifier, RepoVerify: s.RepoVerify, AgyModels: s.AgyModels,
		ScheduleSet: s.ScheduleSet, ScheduleOn: s.ScheduleOn, ScheduleRemove: s.ScheduleRemove, ScheduleRun: s.ScheduleRun,
		File: s.File, SaveFile: s.SaveFile, AgyRules: s.AgyRules,
		Notify: s.Notify, NotifyOn: s.NotifyOn, Doctor: s.Doctor, Stop: s.Stop, Wait: setupWait,
		OnReady: s.setNotifySetup,
	}
	if s.restart != nil {
		p.Restart = s.Restart
	}
	return p
}

func (s *setup) setNotifySetup(fn func()) {
	s.mu.Lock()
	s.notifySetup = fn
	s.mu.Unlock()
}

func (s *setup) pushSetupUpdate() {
	s.mu.Lock()
	fn := s.notifySetup
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// loginWait bounds asking GitHub for a login code.
const loginWait = 30 * time.Second

// stopping reports whether serve has stopped, and Close been called.
func (s *setup) stopping() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Close ends every login in progress, and refuses any later one, as serve does
// when it stops: the device flow has no one left to save its answer for.
func (s *setup) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, entry := range s.logins {
		if entry != nil && entry.cancel != nil {
			entry.cancel()
		}
	}
}

// installedWait bounds asking GitHub for the App's repositories.
const installedWait = 30 * time.Second

// syncWait bounds a repo sync, whose first listing of a token on all of an
// organization's repositories takes minutes.
const syncWait = 15 * time.Minute

// Notify sends a test notification, as the orchestrator sends its own.
func (s *setup) Notify(ctx context.Context) (string, error) {
	s.mu.Lock()
	nf := s.notifier
	s.mu.Unlock()
	if nf == nil {
		return "", errors.New("notifications are off: they are for macOS, and the config's notify turns them off")
	}
	if err := nf(ctx, notify.Notice{Subtitle: "A test from the setup page", Message: "Notices about the agent's work reach you here.", Group: "agy-sdlc-test"}); err != nil {
		return "", fmt.Errorf("the notification didn't go. macOS may still be asking whether to allow it: allow terminal-notifier, or Script Editor where terminal-notifier isn't installed, "+
			"in System Settings, Notifications, then send another. (%w)", err)
	}
	return "Sent. If none appeared, allow notifications for terminal-notifier, or Script Editor without it, in System Settings → Notifications.", nil
}

// NotifyOn turns macOS notifications on or off, as notify on and off do.
func (s *setup) NotifyOn(on bool) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	said, err := s.e.notifyOn(on)
	if err == nil {
		if on && s.notifier == nil {
			s.notifier = (config{}).notifier()
		} else if !on {
			s.notifier = nil
		}
	}
	return said, err
}

func (e *env) notifyOn(on bool) (string, error) {
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		b, err := json.Marshal(on)
		m["notify"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return "Notifications are on from the next pass.", nil
	}
	return "Notifications are off from the next pass.", nil
}

// doctorPageWait bounds every check together, on the page.
const doctorPageWait = 2 * time.Minute

// Doctor runs every check doctor makes.
func (s *setup) Doctor(ctx context.Context) []page.Check {
	ctx, cancel := context.WithTimeout(ctx, doctorPageWait)
	defer cancel()
	var out []page.Check
	for _, r := range s.e.doctor(ctx, s.work, s.settings) {
		out = append(out, page.Check{Status: string(r.Status), Name: r.Name, Detail: r.Detail, Fix: r.Fix})
	}
	return out
}

// Restart stops serve for launchd to start again, once the configs it
// starts from are known good: one that isn't would keep it from coming
// back, and the page with it.
func (s *setup) Restart() (string, error) {
	if _, err := loadConfig(s.e.orchPath); err != nil {
		return "", fmt.Errorf("not restarted, since it wouldn't start again: %w", err)
	}
	if _, err := s.e.registry(); err != nil {
		return "", fmt.Errorf("not restarted, since it wouldn't start again: %w", err)
	}
	s.restart()
	return "Restarting. launchd starts the orchestrator again within a minute, and this page comes back with it, at a new link: agy-orchestrator page opens it.", nil
}

// Stop ends serve, as stop does. Under launchd its job's file goes first,
// so it doesn't start at the next login, and serve then ends cleanly,
// which launchd doesn't start again.
func (s *setup) Stop() (string, error) {
	if s.job == "" {
		s.stop()
		return "Stopped. agy-orchestrator serve starts it again, or start, which runs it under launchd.", nil
	}
	if !filepath.IsAbs(s.job) {
		return "", errors.New("not stopped, since with no home folder launchd's file for it can't be found, and it would start again at the next login: agy-orchestrator stop stops it")
	}
	if err := os.Remove(s.job); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("not stopped, since it would start again at the next login: %w", err)
	}
	s.stop()
	return "Stopped. It won't start at login until agy-orchestrator start, which brings this page back at a new link.", nil
}

// Hydrator saves ticket context hydrator limits while preserving MCP settings.
func (s *setup) Hydrator(f page.HydratorForm) (string, error) {
	maxFile, err := parseOptionalLimit("max file size", f.MaxFileMB)
	if err != nil {
		return "", err
	}
	maxTotal, err := parseOptionalLimit("max total size", f.MaxTotalMB)
	if err != nil {
		return "", err
	}
	maxFiles, err := parseOptionalLimit("max attachments", f.MaxFiles)
	if err != nil {
		return "", err
	}
	maxTokens, err := parseOptionalInt64Limit("max tokens", f.MaxTokens)
	if err != nil {
		return "", err
	}
	return s.e.saveHydratorLimits(ctxbundle.LimitsConfig{
		MaxFileMB:  maxFile,
		MaxTotalMB: maxTotal,
		MaxFiles:   maxFiles,
		MaxTokens:  maxTokens,
	})
}

// HydratorMCP saves the enabled exact MCP tools.
func (s *setup) HydratorMCP(f page.HydratorMCPForm) (string, error) {
	return s.e.saveHydratorMCP(f.Tools)
}

// HydratorMCPSync discovers standalone and plugin-bundled MCP tools and updates the local cache.
func (s *setup) HydratorMCPSync(ctx context.Context) (string, error) {
	cat, err := s.e.syncHydratorMCP(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Synced %d tools across %d servers (%d standalone, %d plugin, %d stale cache dirs ignored).",
		cat.ToolCount(), len(cat.Servers), cat.StandaloneCount(), cat.PluginCount(), cat.StaleCacheDirs), nil
}

func parseOptionalLimit(label, raw string) (int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%s %q must be a whole number", label, s)
	}
	return n, nil
}

func parseOptionalInt64Limit(label, raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s %q must be a whole number", label, s)
	}
	return n, nil
}
