package page

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const (
	testKey  = "k3y-0123456789abcdefghijklmnopqrstuvwxyzABCD"
	testAddr = "127.0.0.1:8249"
)

var now = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

func record(id string, state store.State, title, reason string) store.Record {
	return store.Record{
		ID: id, State: state, Reason: reason,
		Ticket:  tickets.Ticket{Key: id, Title: title, Repo: "kodalitywasm", URL: "https://example.atlassian.net/browse/" + id},
		Task:    task.Task{ID: id},
		Created: now.Add(-2 * time.Hour), Updated: now.Add(-time.Hour),
		History: []store.Event{{At: now.Add(-2 * time.Hour), To: store.Found, Why: "found"}, {At: now.Add(-time.Hour), From: store.Found, To: state, Why: reason}},
	}
}

type fixture struct {
	mu    sync.Mutex
	page  *Page
	recs  []store.Record
	snap  queue.Snapshot
	acted []Action
	said  string
	err   error
}

func (f *fixture) actions() []Action {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.acted)
}

func newFixture() *fixture {
	f := &fixture{said: "done"}
	f.page = &Page{
		Key: testKey, Addr: testAddr,
		Records: func() ([]store.Record, error) { return f.recs, nil },
		Queue:   func() (queue.Snapshot, error) { return f.snap, nil },
		Passes: func() Passes {
			return Passes{Every: 2 * time.Minute, Last: now.Add(-3 * time.Minute), Took: 14 * time.Second}
		},
		Act: func(_ context.Context, a Action) (string, error) {
			f.mu.Lock()
			f.acted = append(f.acted, a)
			said, err := f.said, f.err
			f.mu.Unlock()
			return said, err
		},
		Now: func() time.Time { return now },
	}
	return f
}

func (f *fixture) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://"+testAddr+path, nil)
	w := httptest.NewRecorder()
	f.page.ServeHTTP(w, r)
	return w
}

type setupFake struct {
	stars          []string
	inferred       []string
	state          SetupState
	login          LoginState
	started        []string
	jira           []JiraForm
	jiraPreview    map[string][2][]tickets.JiraProject
	saved          []bool
	tickets        []string
	reviews        []string
	deeps          []string
	verifies       []string
	repos          []RepoForm
	repoBindings   []string
	agents         []AgentModelForm
	hydrators      []HydratorForm
	hydratorMCP    []HydratorMCPForm
	hydratorSync   int
	listed         []AgyModel
	notified       int
	accountAdds    []AccountForm
	accountEdits   []AccountForm
	accountTokens  []string
	accountLogouts []string
	accountRefresh []string
	accountsSync   int
	accountRemoves []string
	defaults       []DefaultsForm
	file           FileView
	edits          []string
	agy            int
	jiraOn         []bool
	teams          []string
	teamsSaved     []bool
	teamsOn        []bool
	notifyOn       []bool
	schedules      []ScheduleForm
	scheduleOn     []string
	scheduleRuns   []string
	scheduleRem    []string
	doctors        int
	checks         []Check
	restarts       int
	stops          int
	err            error
}

func (f *fixture) withSetup(s *setupFake, restart bool) {
	f.page.Setup = &Setup{
		State: func() SetupState { return s.state },
		StartLogin: func(_ context.Context, accountID string) error {
			s.started = append(s.started, accountID)
			return s.err
		},
		Login: func(accountID string) LoginState {
			l := s.login
			if l.AccountID == "" {
				l.AccountID = accountID
			}
			return l
		},
		AccountAdd: func(_ context.Context, af AccountForm) (string, error) {
			s.accountAdds = append(s.accountAdds, af)
			if s.err != nil {
				return "", s.err
			}
			id := af.ID
			if id == "" {
				id = strings.ToLower(af.Owner) + "-" + af.AuthMode
			}
			s.state.Accounts = append(s.state.Accounts, GitHubAccountState{
				ID: id, AuthMode: af.AuthMode, Owner: af.Owner, ClientID: af.ClientID, CommitAuthor: af.CommitAuthor, API: af.API, Web: af.Web,
			})
			return "Saved account " + id + ".", nil
		},
		AccountEdit: func(_ context.Context, af AccountForm) (string, error) {
			s.accountEdits = append(s.accountEdits, af)
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Accounts {
				if s.state.Accounts[i].ID == af.ID {
					s.state.Accounts[i].AuthMode = af.AuthMode
					s.state.Accounts[i].Owner = af.Owner
					s.state.Accounts[i].ClientID = af.ClientID
					s.state.Accounts[i].CommitAuthor = af.CommitAuthor
					s.state.Accounts[i].API = af.API
					s.state.Accounts[i].Web = af.Web
					s.state.Accounts[i].MaxRounds = af.MaxRounds
					s.state.Accounts[i].CapLabel = af.CapLabel
					s.state.Accounts[i].ReviewBots = af.ReviewBots
				}
			}
			return "Saved account " + af.ID + ".", nil
		},
		AccountToken: func(_ context.Context, accountID, token string) (string, error) {
			s.accountTokens = append(s.accountTokens, accountID+":"+token)
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Accounts {
				if s.state.Accounts[i].ID == accountID {
					s.state.Accounts[i].Login = s.state.Accounts[i].Owner
					s.state.Accounts[i].Expired = false
				}
			}
			return "Verified token for " + accountID + ".", nil
		},
		AccountLogout: func(accountID string) (string, error) {
			s.accountLogouts = append(s.accountLogouts, accountID)
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Accounts {
				if s.state.Accounts[i].ID == accountID {
					s.state.Accounts[i].Login = ""
				}
			}
			return "Logged out " + accountID + ".", nil
		},
		AccountRefresh: func(_ context.Context, accountID string) (string, error) {
			s.accountRefresh = append(s.accountRefresh, accountID)
			return "Refreshed " + accountID + ".", s.err
		},
		AccountsSyncAll: func(context.Context) (string, error) {
			s.accountsSync++
			return "Synced all accounts.", s.err
		},
		AccountRemove: func(accountID string, force, deleteSecrets bool) (string, error) {
			flag := ""
			if force {
				flag += "+force"
			}
			if deleteSecrets {
				flag += "+secrets"
			}
			s.accountRemoves = append(s.accountRemoves, accountID+flag)
			if s.err != nil {
				return "", s.err
			}
			kept := s.state.Accounts[:0]
			for _, a := range s.state.Accounts {
				if a.ID != accountID {
					kept = append(kept, a)
				}
			}
			s.state.Accounts = kept
			return "Removed account " + accountID + ".", nil
		},
		Defaults: func(df DefaultsForm) (string, error) {
			s.defaults = append(s.defaults, df)
			if s.err != nil {
				return "", s.err
			}
			s.state.Defaults.MaxRounds = df.MaxRounds
			s.state.Defaults.CapLabel = df.CapLabel
			s.state.Defaults.ReviewBots = df.ReviewBots
			return "Saved GitHub defaults.", nil
		},
		Jira: func(_ context.Context, j JiraForm, save bool) (string, error) {
			s.jira, s.saved = append(s.jira, j), append(s.saved, save)
			return "Jira answers as Ada.", s.err
		},
		JiraPreview: func(id, _ string) (discovered, manual []tickets.JiraProject, ok bool) {
			pair, ok := s.jiraPreview[id]
			return pair[0], pair[1], ok
		},
		Tickets: func(repo string, on bool) (string, error) {
			s.tickets = append(s.tickets, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].Tickets = on
				}
			}
			return "done", s.err
		},
		CodeRabbit: func(repo string, on bool) (string, error) {
			s.reviews = append(s.reviews, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].CodeRabbitOff = !on
				}
			}
			return "done", s.err
		},
		CodeRabbitDeep: func(repo string, on bool) (string, error) {
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					if s.state.Repos[i].CodeRabbitOff {
						return "", errors.New("CodeRabbit review is off for " + repo + ": enable it before changing deep review")
					}
					s.deeps = append(s.deeps, repo+map[bool]string{true: "+", false: "-"}[on])
					s.state.Repos[i].CodeRabbitDeepOff = !on
					return "done", nil
				}
			}
			s.deeps = append(s.deeps, repo+map[bool]string{true: "+", false: "-"}[on])
			return "done", nil
		},
		CodeRabbitVerify: func(repo string, on bool) (string, error) {
			s.verifies = append(s.verifies, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].CodeRabbitVerify = on
				}
			}
			return "done", s.err
		},
		Star: func(repo string, on bool) (string, error) {
			s.stars = append(s.stars, repo+map[bool]string{true: "+", false: "-"}[on])
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].Starred = on
				}
			}
			return "done", s.err
		},
		Repo: func(rf RepoForm) (string, error) {
			s.repos = append(s.repos, rf)
			if s.err != nil {
				return "", s.err
			}
			for i := range s.state.Repos {
				if s.state.Repos[i].Name != rf.Repo {
					continue
				}
				if rf.AccountSet && rf.Account == "" && s.state.Repos[i].Account != "" {
					return "", errors.New("choose a GitHub account for " + rf.Repo + ": an existing account binding cannot be cleared from settings")
				}
				if rf.Account != "" {
					owner := ""
					for _, a := range s.state.Accounts {
						if a.ID == rf.Account {
							owner = a.Owner
						}
					}
					s.state.Repos[i].Account = rf.Account
					s.state.Repos[i].AccountOwner = owner
					s.state.Repos[i].Ambiguous = false
				}
			}
			return "Saved repo.", nil
		},
		RepoAccount: func(_ context.Context, repo, accountID string) (string, error) {
			s.repoBindings = append(s.repoBindings, repo+"="+accountID)
			if s.err != nil {
				return "", s.err
			}
			owner := ""
			for _, a := range s.state.Accounts {
				if a.ID == accountID {
					owner = a.Owner
				}
			}
			for i := range s.state.Repos {
				if s.state.Repos[i].Name == repo {
					s.state.Repos[i].Account = accountID
					s.state.Repos[i].AccountOwner = owner
					s.state.Repos[i].Ambiguous = false
					s.state.Repos[i].Problem = ""
				}
			}
			return "Bound " + repo + " to " + accountID + ".", nil
		},
		Infer: func(_ context.Context, repo string) (string, error) {
			s.inferred = append(s.inferred, repo)
			return "Inferred " + repo + "'s toolchain (vet, test).", s.err
		},
		AgentModel: func(af AgentModelForm) (string, error) {
			s.agents = append(s.agents, af)
			return "Saved how models are chosen.", s.err
		},
		Hydrator: func(hf HydratorForm) (string, error) {
			s.hydrators = append(s.hydrators, hf)
			return "Saved context hydrator settings.", s.err
		},
		HydratorMCP: func(hf HydratorMCPForm) (string, error) {
			s.hydratorMCP = append(s.hydratorMCP, hf)
			return "Saved hydrator MCP tools.", s.err
		},
		HydratorMCPSync: func(context.Context) (string, error) {
			s.hydratorSync++
			return "Synced MCP tools.", s.err
		},
		AgyModels: func(context.Context) ([]AgyModel, error) { return s.listed, s.err },
		File: func(kind, name string) (FileView, error) {
			v := s.file
			v.Kind, v.Name = kind, name
			return v, nil
		},
		SaveFile: func(kind, name, content string) (string, error) {
			s.edits = append(s.edits, kind+" "+name+": "+content)
			return "Saved it.", s.err
		},
		AgyRules: func() (string, error) { s.agy++; return "Added them.", s.err },
		JiraOn:   func(on bool) (string, error) { s.jiraOn = append(s.jiraOn, on); return "Done.", s.err },
		Teams: func(_ context.Context, webhookURL string, save bool) (string, error) {
			s.teams, s.teamsSaved = append(s.teams, webhookURL), append(s.teamsSaved, save)
			return "Posted a test card to Teams.", s.err
		},
		TeamsOn: func(on bool) (string, error) { s.teamsOn = append(s.teamsOn, on); return "Done.", s.err },
		ScheduleSet: func(sf ScheduleForm) (string, error) {
			s.schedules = append(s.schedules, sf)
			return "Saved schedule.", s.err
		},
		ScheduleOn: func(id string, on bool) (string, error) {
			s.scheduleOn = append(s.scheduleOn, id+map[bool]string{true: "+", false: "-"}[on])
			return "Done.", s.err
		},
		ScheduleRun: func(_ context.Context, id string) (string, error) {
			s.scheduleRuns = append(s.scheduleRuns, id)
			return "Queued.", s.err
		},
		ScheduleRemove: func(id string) (string, error) {
			s.scheduleRem = append(s.scheduleRem, id)
			return "Removed.", s.err
		},
		Notify:   func(context.Context) (string, error) { s.notified++; return "Sent.", s.err },
		NotifyOn: func(on bool) (string, error) { s.notifyOn = append(s.notifyOn, on); return "Done.", s.err },
		Doctor:   func(context.Context) []Check { s.doctors++; return s.checks },
		Stop:     func() (string, error) { s.stops++; return "Stopped.", s.err },
	}
	if restart {
		f.page.Setup.Restart = func() (string, error) { s.restarts++; return "Restarting.", nil }
	}
}
