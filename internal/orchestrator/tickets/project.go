package tickets

import (
	"fmt"
	"slices"
	"strings"
)

// RepoLabel starts the label that names a ticket's repo, as in
// repo:web-app, matched without regard to case.
const RepoLabel = "repo:"

// HasRepoLabel reports whether labels holds any repo: label.
func HasRepoLabel(labels []string) bool {
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if len(l) >= len(RepoLabel) && strings.EqualFold(l[:len(RepoLabel)], RepoLabel) {
			return true
		}
	}
	return false
}

// ChooseRepos picks the repositories a Jira ticket is work for from the
// configured repositories known:
//  1. one or more repo: labels naming configured repos. Any repo: label
//     naming an unknown repo chooses none;
//  2. else any Jira components on the ticket whose names match configured
//     repos;
//  3. else the only configured repo, when there is just one.
//
// Labels and components are the ticket's own text, so they are only
// compared, and why, when no repo is chosen, is written from the config
// alone.
func ChooseRepos(known, labels, components []string) (repos []string, why string) {
	return ChooseReposWithKnown(known, nil, labels, components)
}

// ChooseReposWithKnown picks the repositories a Jira ticket is work for,
// matching explicit repo: labels against allKnown (or known when allKnown is
// empty) while matching Jira components and single-repo fallback strictly
// against known.
func ChooseReposWithKnown(known, allKnown, labels, components []string) (repos []string, why string) {
	labelSet := known
	if len(allKnown) > 0 {
		labelSet = allKnown
	}
	canon := func(pool []string, name string) (string, bool) {
		for _, r := range pool {
			if strings.EqualFold(strings.TrimSpace(r), name) {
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
		r, ok := canon(labelSet, strings.TrimSpace(l[len(RepoLabel):]))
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
		return nil, "a repo: label on it names a repo that isn't one of the configured repositories"
	case len(named) > 0:
		return named, ""
	}
	var matched []string
	for _, c := range components {
		if r, ok := canon(known, strings.TrimSpace(c)); ok && !slices.Contains(matched, r) {
			matched = append(matched, r)
		}
	}
	switch {
	case len(matched) > 0:
		return matched, ""
	case len(known) == 1:
		return []string{known[0]}, ""
	case len(known) == 0:
		return nil, "no repositories are configured"
	}
	return nil, "it names none of the configured repositories"
}

// RepoGuide says how to point a ticket at one or more of the configured
// repositories, from the config alone.
func RepoGuide(known []string) string {
	if len(known) == 0 {
		return ""
	}
	return fmt.Sprintf("Add a label naming its repo (or one per repo), such as %s%s, or a matching Jira component; the configured repos are %s.", RepoLabel, known[0], strings.Join(known, ", "))
}
