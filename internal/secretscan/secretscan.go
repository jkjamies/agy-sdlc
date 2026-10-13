// Package secretscan finds credentials a change adds, before the change
// leaves the machine. An agent can read files outside its checkout, and the
// repo's checks run code it wrote, so a key could be copied into the working
// tree. The worker scans before CodeRabbit sees the change and the publisher
// scans again before anything reaches GitHub.
//
// The rules are few and specific, so they rarely misfire. Matches are
// compared by hash, and only rule names are ever reported, so a secret found
// here is never printed or logged.
package secretscan

import (
	"crypto/sha256"
	"regexp"
	"sort"
)

type rule struct {
	name string
	re   *regexp.Regexp
}

var rules = []rule{
	{"private key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)},
	{"GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"Google OAuth client secret", regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9_-]{28}`)},
	{"AWS access key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"Slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`)},
	{"Anthropic API key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}`)},
	{"OpenAI API key", regexp.MustCompile(`\bsk-(proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`)},
	{"Atlassian API token", regexp.MustCompile(`\bATATT3[A-Za-z0-9_=-]{20,}`)},
}

// Added returns the names of the rules that match in after but not in
// before, so a credential a file already held, such as a test fixture, does
// not count against the change. Pass a nil before for a new file.
func Added(before, after []byte) []string {
	old := map[[32]byte]bool{}
	for _, h := range matches(before) {
		old[h.sum] = true
	}
	seen := map[string]bool{}
	var names []string
	for _, h := range matches(after) {
		if !old[h.sum] && !seen[h.rule] {
			seen[h.rule] = true
			names = append(names, h.rule)
		}
	}
	sort.Strings(names)
	return names
}

type match struct {
	rule string
	sum  [32]byte
}

func matches(b []byte) []match {
	var out []match
	for _, r := range rules {
		for _, m := range r.re.FindAll(b, -1) {
			out = append(out, match{rule: r.name, sum: sha256.Sum256(m)})
		}
	}
	return out
}
