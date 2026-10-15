package tickets

import (
	"encoding/json"
	"strings"
	"testing"
)

// mobile is a project of several repos, as a mobile team's might be.
var mobile = Project{Repos: []string{"android-app", "ios-app", "backend"}, Components: map[string]string{"Android": "android-app", "iOS": "ios-app"}}

func TestAProjectOfOneRepoReadsAndWritesAsBefore(t *testing.T) {
	var p Project
	if err := json.Unmarshal([]byte(`"kodalitywasm"`), &p); err != nil || len(p.Repos) != 1 || p.Repos[0] != "kodalitywasm" || p.Components != nil {
		t.Fatalf("Unmarshal(a name) = %+v, %v", p, err)
	}
	if b, err := json.Marshal(p); err != nil || string(b) != `"kodalitywasm"` {
		t.Fatalf("Marshal() = %s, %v; want the name alone, as the config had it", b, err)
	}
	if repo, why := p.Choose([]string{"AGY"}, nil); repo != "kodalitywasm" || why != "" {
		t.Fatalf("Choose() = %q, %q; a project of one repo takes every ticket", repo, why)
	}
}

func TestAProjectOfSeveralReposReadsAndWritesItsObject(t *testing.T) {
	raw := `{"repos":["android-app","ios-app","backend"],"components":{"Android":"android-app","iOS":"ios-app"}}`
	var p Project
	if err := json.Unmarshal([]byte(raw), &p); err != nil || len(p.Repos) != 3 || p.Components["iOS"] != "ios-app" {
		t.Fatalf("Unmarshal() = %+v, %v", p, err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var again Project
	if err := json.Unmarshal(b, &again); err != nil || len(again.Repos) != 3 || again.Components["Android"] != "android-app" {
		t.Fatalf("round trip = %s, %+v, %v", b, again, err)
	}
	// A misspelt key is an error, not a project without components.
	if err := json.Unmarshal([]byte(`{"repos":["a"],"component":{"X":"a"}}`), &p); err == nil {
		t.Fatal("Unmarshal() took an unknown key")
	}
}

func TestChooseNeverGuesses(t *testing.T) {
	single := Project{Repos: []string{"kodalitywasm"}}
	for name, c := range map[string]struct {
		p                  Project
		labels, components []string
		repo, why          string
	}{
		"a repo: label":                         {mobile, []string{"AGY", "repo:ios-app"}, nil, "ios-app", ""},
		"a repo: label, whatever its case":      {mobile, []string{"Repo:IOS-App"}, nil, "ios-app", ""},
		"a label over the components":           {mobile, []string{"repo:backend"}, []string{"Android"}, "backend", ""},
		"two labels for one repo":               {mobile, []string{"repo:ios-app", "REPO:ios-app"}, nil, "ios-app", ""},
		"labels for two repos":                  {mobile, []string{"repo:ios-app", "repo:backend"}, nil, "", "more than one repo"},
		"a label for a repo outside it":         {mobile, []string{"repo:web"}, nil, "", "isn't one of this project's"},
		"a label outside it, beside a good one": {mobile, []string{"repo:ios-app", "repo:web"}, nil, "", "isn't one of this project's"},
		"one component":                         {mobile, nil, []string{"Android"}, "android-app", ""},
		"a component, whatever its case":        {mobile, nil, []string{"ios"}, "ios-app", ""},
		"components for two repos":              {mobile, nil, []string{"Android", "iOS"}, "", "more than one repo"},
		"a component the project doesn't map":   {mobile, nil, []string{"Design"}, "", "names none"},
		"nothing to go on":                      {mobile, []string{"AGY"}, nil, "", "names none"},
		"the only repo":                         {single, []string{"AGY"}, []string{"Web"}, "kodalitywasm", ""},
		"the only repo, named":                  {single, []string{"repo:kodalitywasm"}, nil, "kodalitywasm", ""},
		"the only repo, another named":          {single, []string{"repo:web"}, nil, "", "isn't one of this project's"},
		"a label that only starts like one":     {mobile, []string{"repository:ios-app"}, nil, "", "names none"},
	} {
		repo, why := c.p.Choose(c.labels, c.components)
		if repo != c.repo || (c.why == "" && why != "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: Choose() = %q, %q; want %q, saying %q", name, repo, why, c.repo, c.why)
		}
	}
}

func TestCheckRefusesAProjectThatCantRoute(t *testing.T) {
	if err := mobile.Check(); err != nil {
		t.Fatalf("Check(mobile) = %v", err)
	}
	for name, p := range map[string]Project{
		"no repos":                      {},
		"an empty repo":                 {Repos: []string{"a", " "}},
		"a repo twice":                  {Repos: []string{"a", "A"}},
		"a component to another repo":   {Repos: []string{"a"}, Components: map[string]string{"X": "b"}},
		"a component with no name":      {Repos: []string{"a"}, Components: map[string]string{" ": "a"}},
		"two components alike but case": {Repos: []string{"a"}, Components: map[string]string{"X": "a", "x": "a"}},
	} {
		if err := p.Check(); err == nil {
			t.Errorf("%s: Check() = nil", name)
		}
	}
}

func TestJiraRoutesEachTicketToItsRepo(t *testing.T) {
	issue := func(key string, labels []string, components ...string) string {
		var cs []map[string]string
		for _, c := range components {
			cs = append(cs, map[string]string{"name": c})
		}
		ls, _ := json.Marshal(labels)
		cb, _ := json.Marshal(cs)
		return `{"key":"` + key + `","fields":{"summary":"Fix it","labels":` + string(ls) + `,"components":` + string(cb) +
			`,"updated":"2026-10-15T12:00:00.000+0000","project":{"key":"MOB"},"status":{"statusCategory":{"key":"new"}},"assignee":{"accountId":"me"}}}`
	}
	js := &jiraServer{pages: []string{`{"issues":[` +
		issue("MOB-1", []string{"AGY", "repo:ios-app"}) + `,` +
		issue("MOB-2", []string{"AGY"}, "Android") + `,` +
		issue("MOB-3", []string{"AGY", "repo:<b>evil</b>"}) + `,` +
		issue("MOB-4", []string{"AGY"}) + `],"isLast":true}`}}
	srv := js.start(t)
	j := &Jira{BaseURL: srv.URL, Auth: "Basic c2VjcmV0", Projects: map[string]Project{"MOB": mobile}, Label: "AGY"}
	got, err := j.Find(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("Find() = %+v; every qualifying ticket, routed or not", got)
	}
	if got[0].Repo != "ios-app" || got[0].Unrouted != "" || got[1].Repo != "android-app" {
		t.Fatalf("routed = %+v, %+v", got[0], got[1])
	}
	for _, u := range got[2:] {
		if u.Repo != "" || !strings.Contains(u.Unrouted, "android-app, ios-app, backend") || !strings.Contains(u.Unrouted, "Android for android-app") {
			t.Errorf("%s: Repo %q, Unrouted %q", u.Key, u.Repo, u.Unrouted)
		}
		// The ticket's own text is compared, never repeated.
		if strings.Contains(u.Unrouted, "evil") {
			t.Errorf("%s: Unrouted repeats the ticket's label: %q", u.Key, u.Unrouted)
		}
	}
	if !strings.Contains(got[2].Unrouted, "isn't one of this project's") || !strings.Contains(got[3].Unrouted, "names none") {
		t.Errorf("why: %q; %q", got[2].Unrouted, got[3].Unrouted)
	}
	// The search asks for the components.
	if !strings.Contains(js.requests[1], `"components"`) {
		t.Errorf("search request %q", js.requests[1])
	}
}
