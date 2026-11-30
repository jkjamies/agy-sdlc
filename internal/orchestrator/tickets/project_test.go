package tickets

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

var multiRepos = []string{"web-app", "cli-app", "backend"}

func TestAWorkspaceOfOneRepoTakesEveryTicket(t *testing.T) {
	repos, why := ChooseRepos([]string{"kodalitywasm"}, []string{"AGY"}, nil)
	if !slices.Equal(repos, []string{"kodalitywasm"}) || why != "" {
		t.Fatalf("ChooseRepos() = %v, %q; a workspace of one repo takes every ticket", repos, why)
	}
}

func TestChooseReposSupportsSingleAndMultiRepoRouting(t *testing.T) {
	single := []string{"kodalitywasm"}
	for name, c := range map[string]struct {
		known              []string
		labels, components []string
		repos              []string
		why                string
	}{
		"a repo: label":                         {multiRepos, []string{"AGY", "repo:cli-app"}, nil, []string{"cli-app"}, ""},
		"a repo: label, whatever its case":      {multiRepos, []string{"Repo:CLI-App"}, nil, []string{"cli-app"}, ""},
		"a label over the components":           {multiRepos, []string{"repo:backend"}, []string{"web-app"}, []string{"backend"}, ""},
		"two labels for one repo":               {multiRepos, []string{"repo:cli-app", "REPO:cli-app"}, nil, []string{"cli-app"}, ""},
		"labels for two repos":                  {multiRepos, []string{"repo:cli-app", "repo:backend"}, nil, []string{"cli-app", "backend"}, ""},
		"a label for a repo outside it":         {multiRepos, []string{"repo:docs"}, nil, nil, "isn't one of the configured repositories"},
		"a label outside it, beside a good one": {multiRepos, []string{"repo:cli-app", "repo:docs"}, nil, nil, "isn't one of the configured repositories"},
		"one component":                         {multiRepos, nil, []string{"web-app"}, []string{"web-app"}, ""},
		"a component, whatever its case":        {multiRepos, nil, []string{"CLI-APP"}, []string{"cli-app"}, ""},
		"components for two repos":              {multiRepos, nil, []string{"web-app", "cli-app"}, []string{"web-app", "cli-app"}, ""},
		"an unknown component":                  {multiRepos, nil, []string{"Design"}, nil, "names none"},
		"nothing to go on":                      {multiRepos, []string{"AGY"}, nil, nil, "names none"},
		"no repos configured":                   {nil, []string{"AGY"}, nil, nil, "no repositories are configured"},
		"the only repo":                         {single, []string{"AGY"}, []string{"Web"}, []string{"kodalitywasm"}, ""},
		"the only repo, named":                  {single, []string{"repo:kodalitywasm"}, nil, []string{"kodalitywasm"}, ""},
		"the only repo, another named":          {single, []string{"repo:docs"}, nil, nil, "isn't one of the configured repositories"},
		"a label that only starts like one":     {multiRepos, []string{"repository:cli-app"}, nil, nil, "names none"},
	} {
		repos, why := ChooseRepos(c.known, c.labels, c.components)
		if !slices.Equal(repos, c.repos) || (c.why == "" && why != "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: ChooseRepos() = %v, %q; want %v, saying %q", name, repos, why, c.repos, c.why)
		}
	}
	if !HasRepoLabel([]string{"AGY", "Repo:cli-app"}) || HasRepoLabel([]string{"AGY", "repository:cli-app"}) {
		t.Fatal("HasRepoLabel failed")
	}
	if RepoGuide(nil) != "" {
		t.Fatal("RepoGuide(nil) must be empty")
	}
}

func TestJiraRoutesEachTicketToItsRepos(t *testing.T) {
	issue := func(key string, labels []string, components ...string) string {
		var cs []map[string]string
		for _, c := range components {
			cs = append(cs, map[string]string{"name": c})
		}
		ls, _ := json.Marshal(labels)
		cb, _ := json.Marshal(cs)
		return `{"key":"` + key + `","fields":{"summary":"Fix it","labels":` + string(ls) + `,"components":` + string(cb) +
			`,"updated":"2026-10-15T12:00:00.000+0000","project":{"key":"APP"},"status":{"statusCategory":{"key":"new"}},"assignee":{"accountId":"me"}}}`
	}
	js := &jiraServer{pages: []string{`{"issues":[` +
		issue("APP-1", []string{"AGY", "repo:cli-app"}) + `,` +
		issue("APP-2", []string{"AGY"}, "web-app", "backend") + `,` +
		issue("APP-3", []string{"AGY", "repo:<b>evil</b>"}) + `,` +
		issue("APP-4", []string{"AGY"}) + `],"isLast":true}`}}
	srv := js.start(t)
	j := &Jira{BaseURL: srv.URL, Auth: "Basic c2VjcmV0", Projects: []string{"APP"}, Repos: multiRepos, Label: "AGY"}
	got, err := j.Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("Find() = %+v; every qualifying ticket, routed or not", got)
	}
	if got[0].Repo != "cli-app" || !slices.Equal(got[0].Repos, []string{"cli-app"}) || got[0].Unrouted != "" {
		t.Fatalf("APP-1 = %+v", got[0])
	}
	if got[1].Repo != "web-app" || !slices.Equal(got[1].Repos, []string{"web-app", "backend"}) || got[1].Unrouted != "" {
		t.Fatalf("APP-2 = %+v", got[1])
	}
	for _, u := range got[2:] {
		if u.Repo != "" || !strings.Contains(u.Unrouted, "web-app, cli-app, backend") {
			t.Errorf("%s: Repo %q, Unrouted %q", u.Key, u.Repo, u.Unrouted)
		}
		// The ticket's own text is compared, never repeated.
		if strings.Contains(u.Unrouted, "evil") {
			t.Errorf("%s: Unrouted repeats the ticket's label: %q", u.Key, u.Unrouted)
		}
	}
	if !strings.Contains(got[2].Unrouted, "isn't one of the configured repositories") || !strings.Contains(got[3].Unrouted, "names none") {
		t.Errorf("why: %q; %q", got[2].Unrouted, got[3].Unrouted)
	}
	// With KnownRepos broader than Repos (as in token mode), an explicit repo:
	// label resolves an unstarred configured repository while components and
	// RepoGuide stay limited to Repos.
	js2 := &jiraServer{pages: []string{`{"issues":[` +
		issue("APP-5", []string{"AGY", "repo:backend"}) + `,` +
		issue("APP-6", []string{"AGY"}, "backend") + `,` +
		issue("APP-7", []string{"AGY"}, "backend") + `],"isLast":true}`}}
	srv2 := js2.start(t)
	jToken := &Jira{
		BaseURL:    srv2.URL,
		Auth:       "Basic c2VjcmV0",
		Projects:   []string{"APP"},
		Repos:      []string{"cli-app", "web-app"},
		KnownRepos: multiRepos,
		Label:      "AGY",
	}
	gotTok2, err := jToken.Find(ctx)
	if err != nil || len(gotTok2) != 3 {
		t.Fatalf("token-mode Find(APP-5..APP-7) = %+v, %v", gotTok2, err)
	}
	if gotTok2[0].Repo != "backend" || gotTok2[0].Unrouted != "" {
		t.Fatalf("APP-5 with explicit repo:backend = %+v; want routed to backend", gotTok2[0])
	}
	if gotTok2[1].Repo != "" || strings.Contains(gotTok2[1].Unrouted, "backend") {
		t.Fatalf("APP-6 with inactive component backend = %+v; want unrouted without leaking backend in RepoGuide", gotTok2[1])
	}
	// The search asks for the components.
	if !strings.Contains(js.requests[1], `"components"`) {
		t.Errorf("search request %q", js.requests[1])
	}
}
