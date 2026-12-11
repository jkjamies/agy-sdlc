package page

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// everyPage renders each of the page's templates, through the handler, in
// the states that change their markup most.
func everyPage(t *testing.T) map[string]string {
	t.Helper()
	f := newFixture()
	asked := record("KW-1", store.Approval, "Add a sitemap", "waiting for the owner's approval")
	asked.AskedAt, asked.Plan = now.Add(-30*time.Minute), "1. Add lastmod\n2. Test it"
	asked.Questions = []string{"Include draft posts?"}
	asked.Discussion = []string{"Questions asked:\n1. Format?\n\nOwner's reply:\nXML."}
	found := record("KW-2", store.Found, "Triage now", "found")
	found.AddRun(store.Run{TaskID: "KW-2", FinishedAt: now, Outcome: "ok", Rounds: 1, Why: "default",
		Model: task.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)"}})
	stuck := record("KW-3", store.Waiting, "Stuck", "the checks kept failing")
	running := record("KW-5", store.Queued, "Running now", "queued for the worker")
	running.Runs = []store.Run{{TaskID: "KW-5", FinishedAt: now.Add(-time.Hour), Outcome: "needs_human", Rounds: 1}}
	f.page.Progress = func(taskID string) (RunProgress, bool, error) {
		if taskID != "KW-5" {
			return RunProgress{}, false, nil
		}
		step := 12
		return RunProgress{
			TaskID: "KW-5", Resume: true, SourceDir: "out.stage", StartedAt: now.Add(-20 * time.Minute), UpdatedAt: now.Add(-15 * time.Second),
			MaxDuration: 3 * time.Hour, Round: 2, MaxRounds: 4, ReviewsUsed: 1, CheckFixes: 1, MaxCheckFixes: 4, TotalTokens: 4200, MaxTokens: 100000, Usage: task.Usage{Input: 3500, Output: 700},
			Stage: "agent", AgentReason: `fixing check "vet"`, StepIndex: &step, StepTool: "edit_file", StepBreadcrumb: "step 12 edit_file main.go",
			ActiveLog: "logs/agent-2.steps.log", ActiveTail: "[+1.0s] step 12 edit_file main.go\n",
			Addressing: []task.ProgressItem{
				{Kind: "comment", Where: "jkjamies", Summary: "Please address:…", Detail: "Please address:\n1. First item\n2. Second item"},
				{Kind: "thread", Where: "main.go:10", Summary: "Short note"},
			},
			Rounds: []RoundSummary{{N: 1, AgentSeconds: 12, Tokens: 1000, Checks: []LeftCheck{{Name: "vet", OK: false, Took: 2 * time.Second}}, Verdict: "check vet failed"}},
		}, true, nil
	}
	f.page.Left = func(taskID string) (RunLeft, error) {
		return RunLeft{
			TaskID: taskID, Outcome: "needs_human", Reason: "check failed",
			Patch:    "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n",
			PatchCut: true, PatchAt: "/out/change.patch",
			Rounds: []RoundSummary{
				{
					N: 1, AgentSeconds: 12, Tokens: 1000,
					Checks: []LeftCheck{{Name: "vet", OK: false, Took: 2 * time.Second}},
					Failed: "vet", Tail: "vet failed", TailAt: "/out/logs/round-1-vet.log",
					Verdict: "check vet failed",
				},
				{
					N: 2, AgentSeconds: 15, Tokens: 1200,
					Checks: []LeftCheck{{Name: "vet", OK: true, Took: 1 * time.Second}},
					Review: &LeftReview{
						Seconds: 30, Blocking: 1, BySeverity: map[string]int{"major": 1},
						Findings: []LeftFinding{{Severity: "major", File: "main.go", Line: 10, Title: "fix nil"}},
					},
					Verdict: "1 blocking finding",
				},
				{
					N: 3, AgentSeconds: 10, Tokens: 900,
					Checks:  []LeftCheck{{Name: "vet", OK: true, Took: 1 * time.Second}},
					Review:  &LeftReview{Seconds: 20, Clean: true},
					Verdict: "clean",
				},
			},
		}, nil
	}
	f.page.TaskPasses = func(taskID string) ([]PassLeft, error) {
		if taskID != "KW-5" {
			return nil, nil
		}
		return []PassLeft{{
			Seq: 1,
			Left: RunLeft{
				TaskID: taskID, Mode: "implementing", Outcome: "failed",
				Rounds: []RoundSummary{
					{N: 1, Checks: []LeftCheck{{Name: "vet", OK: false, Took: 2 * time.Second}}, Failed: "vet", Tail: "old fail"},
					{N: 2, Checks: []LeftCheck{{Name: "vet", OK: true, Took: 1 * time.Second}}, Review: &LeftReview{Clean: true}},
				},
			},
		}}, nil
	}
	published := record("KW-7", store.Published, "Open", "pull request opened")
	published.PR, published.PRURL = 57, "https://github.com/jkjamies/KodalityWasm/pull/57"
	declined := record("KW-8", store.Declined, "Declined", "not workable")
	f.recs = []store.Record{asked, found, stuck, running, published, declined}
	f.snap = queue.Snapshot{Claimed: []queue.Entry{{TaskID: "kw-5", Since: now}}, Done: []queue.Entry{{TaskID: "kw-7", Since: now}}}
	f.page.Identity = func() IdentityMap {
		return IdentityMap{
			AccountOwners: map[string]string{"jkjamies-app": "jkjamies", "corp-pat": "jkjamies_corp"},
			RepoAccounts:  map[string]string{"kodalitywasm": "jkjamies-app"},
			RepoFullNames: map[string]string{"kodalitywasm": "jkjamies/KodalityWasm"},
		}
	}
	s := &setupFake{
		state: SetupState{
			Accounts: []GitHubAccountState{
				{ID: "jkjamies-app", AuthMode: "app", Login: "jkjamies", Owner: "jkjamies", ClientID: "Iv23liTEST", CommitAuthor: "bot", BoundRepos: 1, Renews: now.Add(time.Hour), Lasts: now.Add(30 * 24 * time.Hour)},
				{ID: "corp-pat", AuthMode: "token", Owner: "jkjamies_corp", BoundRepos: 0},
			},
			Defaults: GitHubDefaultsState{MaxRounds: "5", CapLabel: "needs-human", ReviewBots: "coderabbitai[bot]"},
			Jira: JiraState{
				Site:       "https://acme.atlassian.net",
				Email:      "me@acme.com",
				Projects:   "KW",
				Discovered: []tickets.JiraProject{{Key: "PROJ", Name: "Example Project"}, {Key: "KW", Name: "KodalityWasm"}},
				HasToken:   true,
			},
			Repos: []RepoState{
				{Name: "kodalitywasm", Account: "jkjamies-app", AccountOwner: "jkjamies", FullName: "jkjamies/KodalityWasm", CloneURL: "https://github.com/jkjamies/KodalityWasm.git", Base: "main",
					Checks: []string{"test: npm test"}, Tickets: true, Sandboxed: true, Problem: "a <b>problem</b>"},
				{Name: "shared-repo", FullName: "org/shared-repo", Ambiguous: true},
			},
			Schedules: []ScheduleState{{ID: "kt-to-go", Repo: "kodalitywasm", Title: "Migrate next Kotlin package to Go", Prompt: "Port next", Cadence: "daily", At: "09:00", When: "daily at 09:00", PR: true}},
			Hydrator: HydratorState{
				DefaultFileMB: 50, DefaultTotalMB: 200, DefaultFiles: 25,
				MCP: HydratorMCPState{
					Synced: true, EnabledCount: 1, TotalTools: 2, StandaloneCount: 1, PluginCount: 1, StaleCacheDirs: 1,
					Servers: []HydratorMCPServer{
						{
							Name: "google-developer-knowledge", Source: "standalone", Badge: "http · enabled", Cached: true, EnabledCount: 1, TotalCount: 2,
							ReadTools:  []HydratorMCPTool{{ID: "mcp-tool-0-0", Spec: "google-developer-knowledge/search_documents", Name: "search_documents", Description: "Search docs", ReadOnlyHint: true, Enabled: true}},
							WriteTools: []HydratorMCPTool{{ID: "mcp-tool-0-1", Spec: "google-developer-knowledge/create_doc", Name: "create_doc", Description: "Create doc"}},
						},
						{Name: "coderabbit_coderabbit", Source: "plugin", Plugin: "coderabbit", Badge: "plugin: coderabbit", NeedsAttention: true, AttentionLabel: "sign-in required / uncached"},
					},
					UnlistedEnabled: []HydratorMCPTool{{ID: "mcp-unlisted-0", Spec: "custom/read_doc", Server: "custom", Name: "custom/read_doc", Enabled: true}},
				},
			},
			Notify: true, Restart: true,
		},
		file: FileView{Title: "The orchestrator config", Path: "/home/me/.agy-sdlc/orchestrator.json", Content: `{}`},
		checks: []Check{{Status: "ok", Name: "git", Detail: "/usr/bin/git"}, {Status: "warn", Name: "login", Detail: "ends soon", Fix: "log in again"},
			{Status: "fail", Name: "agy permissions", Detail: "a trusted workspace holds the work root", Fix: "remove it"}},
	}
	f.withSetup(s, true)
	key := "/" + testKey + "/"
	pages := map[string]string{
		"status":       f.get(t, key).Body.String(),
		"archive":      f.get(t, key+"archive").Body.String(),
		"record":       f.get(t, key+"record/KW-1").Body.String(),
		"runs":         f.get(t, key+"record/KW-2").Body.String(),
		"left":         f.get(t, key+"record/KW-1/left").Body.String(),
		"left live":    f.get(t, key+"record/KW-5/left").Body.String(),
		"left pr":      f.get(t, key+"record/KW-7/left").Body.String(),
		"usage":        f.get(t, key+"usage").Body.String(),
		"setup":        f.get(t, key+"setup").Body.String(),
		"hydrator-mcp": f.get(t, key+"setup/hydrator/mcp").Body.String(),
		"models":       f.get(t, key+"setup/models").Body.String(),
		"doctor":       f.post(t, key+"setup/doctor", nil, nil).Body.String(),
		"edit":         f.get(t, key+"setup/edit?kind=orchestrator").Body.String(),
		"schedule":     f.get(t, key+"setup/schedule").Body.String(),
	}
	pages["setup needs-account"] = f.get(t, key+"setup?account="+AccountFilterNeeds).Body.String()
	for _, l := range []LoginState{
		{AccountID: "jkjamies-app", Owner: "jkjamies", Status: "waiting", Code: "WDJB-MJHT", URL: "https://github.com/login/device", Expires: now},
		{AccountID: "jkjamies-app", Owner: "jkjamies", Status: "done", Login: "jkjamies"},
		{AccountID: "jkjamies-app", Owner: "jkjamies", Status: "failed", Problem: "expired"},
		{AccountID: "jkjamies-app", Owner: "jkjamies"},
	} {
		s.login = l
		pages["login "+l.Status] = f.get(t, key+"setup/login?account=jkjamies-app").Body.String()
	}
	pages["restart"] = f.post(t, key+"setup/restart", nil, nil).Body.String()
	pages["stop"] = f.post(t, key+"setup/stop", nil, nil).Body.String()
	f.page.Passes = func() Passes {
		return Passes{Every: 2 * time.Minute, Untaken: "Nothing is taking tasks: <b>start</b> one."}
	}
	f.snap.Pending, f.snap.Claimed = []queue.Entry{{TaskID: "kw-6", Since: now}}, nil
	pages["status untaken"] = f.get(t, key).Body.String()
	f.snap.Paused = true
	pages["status paused"] = f.get(t, key).Body.String()
	f.err = errors.New("KW-7 is published")
	pages["refused"] = f.post(t, key+"retry", url.Values{"id": {"KW-7"}}, nil).Body.String()
	for name, body := range pages {
		if !strings.Contains(body, "</html>") {
			t.Fatalf("%s didn't render:\n%s", name, body)
		}
	}
	return pages
}

var (
	tagRE     = regexp.MustCompile(`<[a-zA-Z][^>]*>`)
	handlerRE = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	styleRE   = regexp.MustCompile(`(?i)\sstyle\s*=`)
	linkRE    = regexp.MustCompile(`(?i)\s(?:href|src)\s*=\s*"([^"]*)"`)
	idRE      = regexp.MustCompile(`\sid="([^"]*)"`)
)

func TestNoPageSetsAReferrerPolicyOfItsOwn(t *testing.T) {
	t.Parallel()
	// The header alone sets it. A <meta name="referrer"> takes the header's
	// place in a browser, and one saying no-referrer had every form posted
	// with Origin: null, which the page refuses as another page's.
	for name, body := range everyPage(t) {
		if set := metaReferrers(body); len(set) > 0 {
			t.Errorf("%s sets its own referrer policy: %q", name, set)
		}
	}
}

func TestNoPageRunsAScriptOrLoadsAnything(t *testing.T) {
	t.Parallel()
	ownScript := `<script type="module">` + pageJS + "</script>"
	for name, body := range everyPage(t) {
		withoutOwn := strings.Replace(body, ownScript, "", 1)
		if strings.Contains(strings.ToLower(withoutOwn), "<script") {
			t.Errorf("%s has an unapproved script", name)
		}
		// Text a ticket wrote is escaped, so only the page's own markup
		// makes tags.
		for _, tag := range tagRE.FindAllString(body, -1) {
			if handlerRE.MatchString(tag) {
				t.Errorf("%s has an event handler: %s", name, tag)
			}
			// The policy lets the page's own stylesheet in by its hash, and
			// no style attribute.
			if styleRE.MatchString(tag) {
				t.Errorf("%s has a style attribute: %s", name, tag)
			}
			for _, m := range linkRE.FindAllStringSubmatch(tag, -1) {
				if v := m[1]; !strings.HasPrefix(v, "#") && !strings.HasPrefix(v, "/"+testKey+"/") && !strings.HasPrefix(v, "https://") {
					t.Errorf("%s links to %q, which is neither on the page, nor the page's own, nor https", name, v)
				}
			}
		}
	}
}

func TestEveryFieldHasItsLabel(t *testing.T) {
	t.Parallel()
	for name, body := range everyPage(t) {
		for _, tag := range tagRE.FindAllString(body, -1) {
			lower := strings.ToLower(tag)
			field := strings.HasPrefix(lower, "<input") || strings.HasPrefix(lower, "<textarea") || strings.HasPrefix(lower, "<select")
			if !field || strings.Contains(lower, `type="hidden"`) {
				continue
			}
			m := idRE.FindStringSubmatch(tag)
			if m == nil {
				t.Errorf("%s has a field with no id, so no label can name it: %s", name, tag)
				continue
			}
			if !strings.Contains(body, `<label for="`+m[1]+`"`) {
				t.Errorf("%s has no label for %q", name, m[1])
			}
			if !strings.Contains(tag, "aria-describedby=") {
				t.Errorf("%s: %q has no help text tied to it", name, m[1])
			}
		}
	}
}

func TestEveryPageCanBeUsedWithoutAMouse(t *testing.T) {
	t.Parallel()
	for name, body := range everyPage(t) {
		if !strings.Contains(body, `<meta name="color-scheme" content="dark light">`) {
			t.Errorf("%s lacks dark light color-scheme meta", name)
		}
		if strings.Contains(body, "<h1>") && !strings.Contains(body, `<main id="content"`) {
			t.Errorf("%s has no main landmark", name)
		}
		// The pages with a bar of links let a keyboard skip past it, and
		// carry an accessible theme toggle with sun and moon sprite icons.
		if strings.Contains(body, `class="bar"`) {
			if !strings.Contains(body, `href="#content"`) {
				t.Errorf("%s has no skip link", name)
			}
			for _, want := range []string{`<symbol id="i-sun"`, `<symbol id="i-moon"`, `<use href="#i-sun"/>`, `<use href="#i-moon"/>`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s lacks %s", name, want)
				}
			}
		}
		current, toggles := 0, 0
		ids := map[string]bool{}
		for _, tag := range tagRE.FindAllString(body, -1) {
			if m := idRE.FindStringSubmatch(tag); m != nil {
				if ids[m[1]] {
					t.Errorf("%s repeats id %q", name, m[1])
				}
				ids[m[1]] = true
			}
			if strings.Contains(tag, `aria-current="page"`) {
				current++
			}
			lower := strings.ToLower(tag)
			if strings.HasPrefix(lower, "<button") && strings.Contains(tag, `role="switch"`) {
				if !strings.Contains(tag, `aria-checked="true"`) && !strings.Contains(tag, `aria-checked="false"`) {
					t.Errorf("%s has a switch button without aria-checked: %s", name, tag)
				}
			}
			if strings.HasPrefix(lower, "<button") && strings.Contains(tag, "theme-toggle") {
				toggles++
				accessible := strings.Contains(tag, `type="button"`) && strings.Contains(tag, `aria-label="Light mode"`) && strings.Contains(tag, `aria-pressed="false"`)
				if !accessible {
					t.Errorf("%s has an inaccessible theme toggle: %s", name, tag)
				}
			}
		}
		if strings.Contains(body, `class="bar"`) && toggles != 1 {
			t.Errorf("%s has %d theme toggles; want 1", name, toggles)
		}
		if current > 1 {
			t.Errorf("%s marks more than one view as current", name)
		}
		for _, a := range regexp.MustCompile(`(?s)<a\b[^>]*target="_blank"[^>]*>.*?</a>`).FindAllString(body, -1) {
			if !strings.Contains(a, "opens on GitHub") && !strings.Contains(a, "opens in a new tab") {
				t.Errorf("%s has a target=_blank link that doesn't say it opens elsewhere: %s", name, a)
			}
		}
	}
	pages := everyPage(t)
	for name, want := range map[string]string{
		"status":  `href="/` + testKey + `/" aria-current="page"`,
		"archive": `/archive" aria-current="page"`,
		"setup":   `/setup" aria-current="page"`,
	} {
		if !strings.Contains(pages[name], want) {
			t.Errorf("%s doesn't mark itself as the current view", name)
		}
	}
	if !strings.Contains(pages["status"], "prefers-reduced-motion") {
		t.Error("the stylesheet doesn't honour reduced motion")
	}
	for _, want := range []string{
		`color-scheme:dark`, `html[data-theme="dark"]`, `html[data-theme="light"]`, `@media (prefers-color-scheme:light)`,
		`html:not([data-theme="dark"])`, `color-scheme:light`, `--bg:#f6f8fa`, `--surface:#ffffff`, `--fg:#111827`,
		`--brand:#38bdf8`, `--brand-ink:#38bdf8`, `--accent:#0ea5e9`,
		`--brand:#1d4ed8`, `--brand-ink:#1d4ed8`, `--accent:#2563eb`, `--banner-shadow:0 6px 20px rgba(15,23,42,.12)`,
		`.logo-bg{fill:var(--brand)}`, `.logo-mark{fill:none;stroke:var(--on-brand)`, `class="logo-mark"`,
		`.panel>p+.repos`, `button.switch.on .track,.switch-control input:checked~.track{background:var(--brand)`,
		`.split>div{display:grid;grid-template-columns:minmax(0,1fr);gap:1rem;min-width:0}`,
		`.runs td.model{min-width:14rem;overflow-wrap:break-word}`, `td.num{white-space:nowrap}`,
		`.title .record-link`, `#plan{scroll-margin-top:4.5rem}`, `#live-addressing .addr-list`, `#live-addressing .addr-item`, `#live-addressing .addr-head`, `#live-addressing .addr-where`, `#live-addressing .addr-body`,
		`.wf-panel`, `.wf-arc.wf-c-active`, `@keyframes wf-dash`,
		`.wf-module`, `.wf-mod-triage`, `.wf-mod-worker`, `.wf-mod-validator`, `.wf-mod-publisher`,
		`.wf-hydrator`, `.wf-hyd-active`, `.wf-hyd-warn`, `.wf-conn`, `.wf-hyd-cards`, `.wf-hydrator .wf-stage{grid-row:auto`,
		`.wf-mod-active`, `.wf-mod-fail`, `.wf-legend`, `.wf-swatch`,
		`--kind-llm`, `--kind-go`, `--kind-cli`, `--kind-human`,
		`.wf-kind-llm`, `.wf-kind-go`, `.wf-kind-cli`, `.wf-kind-human`,
		`details.done-group>summary.group-head`, `details.discussion-group>summary.discussion-head`, `.rows.compact .row`,
		`.round-history`, `.round-latest`, `.pass-group+.round-latest`, `.round-empty`,
		`#review,#patch{scroll-margin-top:4.5rem}`, `.patch-add{color:var(--done);font-weight:600}`, `.patch-del{color:var(--fail);font-weight:600}`,
		`.tag.brand{`, `.repo-tabs{`, `html:not(.js) .repo-tabs{display:none}`, `.repo-switch-card{`, `.repo-cr-limits.is-dimmed{`, `.repo-drawer-foot{`,
	} {
		if !strings.Contains(pages["status"], want) {
			t.Errorf("the stylesheet lacks %q", want)
		}
	}
	if !strings.Contains(pages["status"], `href="/`+testKey+`/record/KW-1#plan">View plan</a>`) {
		t.Error("status lacks View plan link to #plan")
	}
	if !strings.Contains(pages["record"], `<section class="panel" id="plan" aria-label="Plan">`) {
		t.Error("record lacks #plan section")
	}
	if code := newFixture().get(t, "/"+testKey+"/").Code; code != http.StatusOK {
		t.Fatalf("the page = %d", code)
	}
}

func TestNoPageNestsFormsAndRepoTabsAreAccessible(t *testing.T) {
	t.Parallel()
	stripBlocks := regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)>`)
	formTagRE := regexp.MustCompile(`(?i)</?form\b[^>]*>`)
	pages := everyPage(t)
	for name, body := range pages {
		markup := stripBlocks.ReplaceAllString(body, "")
		depth := 0
		for _, tok := range formTagRE.FindAllString(markup, -1) {
			if strings.HasPrefix(strings.ToLower(tok), "</form") {
				depth--
				if depth < 0 {
					t.Errorf("%s has an unexpected closing form tag: %s", name, tok)
				}
				continue
			}
			depth++
			if depth > 1 {
				t.Errorf("%s has nested <form> tags: %s", name, tok)
			}
		}
		if depth != 0 {
			t.Errorf("%s has %d unclosed <form> tag(s)", name, depth)
		}
	}
	setup := pages["setup"]
	for _, want := range []string{
		`data-disclosure="repo-settings-kodalitywasm"`,
		`class="repo-tabs" role="tablist" aria-label="Settings for kodalitywasm"`,
		`role="tab" id="repo-tab-general-kodalitywasm" aria-selected="true" aria-controls="repo-panel-general-kodalitywasm" data-repo-tab="general" tabindex="0"`,
		`role="tab" id="repo-tab-coderabbit-kodalitywasm" aria-selected="false" aria-controls="repo-panel-coderabbit-kodalitywasm" data-repo-tab="coderabbit" tabindex="-1"`,
		`role="tab" id="repo-tab-limits-kodalitywasm" aria-selected="false" aria-controls="repo-panel-limits-kodalitywasm" data-repo-tab="limits" tabindex="-1"`,
		`role="tabpanel" id="repo-panel-general-kodalitywasm" aria-labelledby="repo-tab-general-kodalitywasm" data-repo-panel="general"`,
		`role="tabpanel" id="repo-panel-coderabbit-kodalitywasm" aria-labelledby="repo-tab-coderabbit-kodalitywasm" data-repo-panel="coderabbit"`,
		`role="tabpanel" id="repo-panel-limits-kodalitywasm" aria-labelledby="repo-tab-limits-kodalitywasm" data-repo-panel="limits"`,
		`id="repo-settings-kodalitywasm"`,
		`form="repo-settings-kodalitywasm"`,
	} {
		if !strings.Contains(setup, want) {
			t.Errorf("setup lacks accessible repo tab/form markup %q", want)
		}
	}
}

func TestEveryIconThePageNamesIsDrawn(t *testing.T) {
	t.Parallel()
	files, err := fs.Glob(templatesFS, "templates/*.html")
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("templatesFS matched no template files")
	}
	var all strings.Builder
	for _, name := range files {
		raw, rerr := fs.ReadFile(templatesFS, name)
		if rerr != nil {
			t.Fatalf("read %s: %v", name, rerr)
		}
		all.Write(raw)
	}
	templates := all.String()
	for _, m := range regexp.MustCompile(`icon "([a-z-]+)"`).FindAllStringSubmatch(templates, -1) {
		if !icons[m[1]] {
			t.Errorf("the page names icon %q, which icon draws as nothing", m[1])
		}
		if !strings.Contains(templates, `<symbol id="i-`+m[1]+`"`) {
			t.Errorf("the page names icon %q, which has no symbol", m[1])
		}
	}
}

func TestEmbeddedStylesAndTemplatesLoadCleanly(t *testing.T) {
	t.Parallel()
	embedded, err := fs.Glob(stylesFS, "styles/*.css")
	if err != nil {
		t.Fatalf("glob styles: %v", err)
	}
	wantSorted := slices.Clone(styleFiles)
	slices.Sort(wantSorted)
	if !slices.Equal(embedded, wantSorted) {
		t.Fatalf("embedded styles = %v, want %v", embedded, wantSorted)
	}
	if pageCSSErr != nil {
		t.Fatalf("pageCSSErr = %v, want nil", pageCSSErr)
	}
	loaded, err := loadPageCSS(stylesFS, styleFiles)
	if err != nil {
		t.Fatalf("loadPageCSS(stylesFS) = %v", err)
	}
	if loaded == "" || loaded != pageCSS {
		t.Fatalf("loaded CSS mismatch: len=%d, pageCSS len=%d", len(loaded), len(pageCSS))
	}
	if got := cspHash(pageCSS); got != styleHash {
		t.Errorf("cspHash(pageCSS) = %q, want styleHash %q", got, styleHash)
	}
	if _, err := loadPageCSS(fstest.MapFS{}, []string{"styles/missing.css"}); err == nil {
		t.Error("loadPageCSS with missing file succeeded; want error")
	}
	fakeCSS := fstest.MapFS{
		"a.css": {Data: []byte("body{margin:0}")},
		"b.css": {Data: nil},
		"c.css": {Data: []byte("a{color:red}\n")},
	}
	got, err := loadPageCSS(fakeCSS, []string{"a.css", "b.css", "c.css"})
	if err != nil || got != "body{margin:0}\na{color:red}\n" {
		t.Errorf("loadPageCSS(fakeCSS) = %q, %v; want joined CSS with newline", got, err)
	}
	wantErr := errors.New("css failed")
	if _, err := parseTemplates(templatesFS, wantErr); !errors.Is(err, wantErr) {
		t.Errorf("parseTemplates(cssErr) = %v, want %v", err, wantErr)
	}
	if _, err := parseTemplates(fstest.MapFS{}, nil); err == nil {
		t.Error("parseTemplates(empty FS) succeeded; want error")
	}
}
