package tickets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Project is the repos a Jira project's tickets are work for. The config
// writes one repo as its name alone, as it always has, and several as an
// object, where each ticket names its own: a repo: label, or a component
// that Components maps to one of Repos.
type Project struct {
	Repos      []string          `json:"repos"`
	Components map[string]string `json:"components,omitempty"`
}

// RepoLabel starts the label that names a ticket's repo, as in
// repo:ios-app, matched without regard to case.
const RepoLabel = "repo:"

// UnmarshalJSON reads a repo config's name, the project's one repo, or an
// object naming several.
func (p *Project) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*p = Project{Repos: []string{one}}
		return nil
	}
	type plain Project
	var q plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil {
		return fmt.Errorf(`a project is a repo config's name, or {"repos": [...], "components": {...}}: %w`, err)
	}
	*p = Project(q)
	return nil
}

// MarshalJSON writes a project of one repo, with no components, as the
// repo's name alone, as the config had it before a project could name
// several.
func (p Project) MarshalJSON() ([]byte, error) {
	if len(p.Repos) == 1 && len(p.Components) == 0 {
		return json.Marshal(p.Repos[0])
	}
	type plain Project
	return json.Marshal(plain(p))
}

// Check says what is wrong with the project, if anything: it names at
// least one repo, each once, every component has a name and names one of
// its repos, and no two components differ only in case.
func (p Project) Check() error {
	if len(p.Repos) == 0 {
		return errors.New("names no repo")
	}
	seen := map[string]bool{}
	for _, r := range p.Repos {
		if strings.TrimSpace(r) == "" {
			return errors.New("names an empty repo")
		}
		k := strings.ToLower(r)
		if seen[k] {
			return fmt.Errorf("names %s twice", r)
		}
		seen[k] = true
	}
	names := map[string]bool{}
	for c, r := range p.Components {
		k := strings.ToLower(strings.TrimSpace(c))
		if k == "" {
			return errors.New("maps a component with no name")
		}
		if names[k] {
			return fmt.Errorf("maps component %s twice", c)
		}
		names[k] = true
		if !seen[strings.ToLower(r)] {
			return fmt.Errorf("maps component %s to %s, which isn't one of its repos", c, r)
		}
	}
	return nil
}

// Choose picks the repo a ticket is work for, never guessing:
//  1. a repo: label naming one of the project's repos. Labels naming two
//     of them, or one naming a repo outside the project, choose none;
//  2. else its components, when those the project maps all name one repo;
//  3. else the project's only repo, if it has just one.
//
// Labels and components are the ticket's own text, so they are only
// compared, and why, when no repo is chosen, is written from the config
// alone.
func (p Project) Choose(labels, components []string) (repo, why string) {
	canon := func(name string) (string, bool) {
		for _, r := range p.Repos {
			if strings.EqualFold(r, name) {
				return r, true
			}
		}
		return "", false
	}
	var named []string
	outside := false
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if len(l) < len(RepoLabel) || !strings.EqualFold(l[:len(RepoLabel)], RepoLabel) {
			continue
		}
		r, ok := canon(strings.TrimSpace(l[len(RepoLabel):]))
		if !ok {
			outside = true
			continue
		}
		if !slices.Contains(named, r) {
			named = append(named, r)
		}
	}
	switch {
	case outside:
		return "", "a repo: label on it names a repo that isn't one of this project's"
	case len(named) > 1:
		return "", "its repo: labels name more than one repo"
	case len(named) == 1:
		return named[0], ""
	}
	var mapped []string
	for _, c := range components {
		for name, r := range p.Components {
			if !strings.EqualFold(strings.TrimSpace(c), strings.TrimSpace(name)) {
				continue
			}
			if r, ok := canon(r); ok && !slices.Contains(mapped, r) {
				mapped = append(mapped, r)
			}
		}
	}
	switch {
	case len(mapped) > 1:
		return "", "its components point to more than one repo"
	case len(mapped) == 1:
		return mapped[0], ""
	case len(p.Repos) == 1:
		return p.Repos[0], ""
	}
	return "", "it names none of this project's repos"
}

// Guide says how to point a ticket at one of the project's repos, from the
// config alone.
func (p Project) Guide() string {
	if len(p.Repos) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Add a label naming its repo, such as %s%s; this project's repos are %s.", RepoLabel, p.Repos[0], strings.Join(p.Repos, ", "))
	if len(p.Components) > 0 {
		names := make([]string, 0, len(p.Components))
		for c := range p.Components {
			names = append(names, c)
		}
		sort.Strings(names)
		pairs := make([]string, 0, len(names))
		for _, c := range names {
			pairs = append(pairs, c+" for "+p.Components[c])
		}
		fmt.Fprintf(&b, " Or give it one of these components: %s.", strings.Join(pairs, ", "))
	}
	return b.String()
}
