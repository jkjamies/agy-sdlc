// Package secretscan finds credentials before they leave the machine. An
// agent can read files outside its checkout, and the repo's checks run code
// it wrote, so a key could be copied into the working tree or into the
// agent's own report. The worker scans the change before CodeRabbit sees it;
// the publisher scans the change and every text it posts before anything
// reaches GitHub.
//
// The rules are few and specific, so they rarely misfire. A private key is
// matched as its whole PEM block and as its base64 body, so a key pasted
// without its header lines is still found, and one key can't hide behind
// another's identical header. Matches are compared by hash, and only rule
// names are ever reported, so a secret found here is never printed or logged.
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

const privateKey = "private key"

var rules = []rule{
	{privateKey, regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)},
	{privateKey, regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`)},
	// The base64 bodies of RSA (PKCS#1 and PKCS#8), EC (SEC1 and PKCS#8),
	// Ed25519 and OpenSSH private keys, matched to the end of the base64 run.
	{privateKey, regexp.MustCompile(`(MII[A-Za-z0-9+/]{3}IBA(AK|DANBgkqhkiG9w0BAQEFAAS)|MHcCAQEEI|MIGkAgEBBD|MIG[A-Za-z0-9+/]AgEAMB[A-Za-z0-9+/]GByqGSM49AgE|MC4CAQAwBQYDK2VwBCIEI|b3BlbnNzaC1rZXktdjE)[A-Za-z0-9+/=\r\n]{20,}`)},
	{"GitHub token", regexp.MustCompile(`(gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{22,})`)},
	{"Google API key", regexp.MustCompile(`AIza[0-9A-Za-z_-]{35}`)},
	{"Google OAuth client secret", regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{28}`)},
	{"AWS access key", regexp.MustCompile(`(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"Slack token", regexp.MustCompile(`xox[abposr]-[A-Za-z0-9-]{10,}`)},
	{"Anthropic API key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20,}`)},
	{"OpenAI API key", regexp.MustCompile(`sk-(proj|svcacct|admin)-[A-Za-z0-9_-]{20,}`)},
	{"Atlassian API token", regexp.MustCompile(`ATATT3[A-Za-z0-9_=-]{20,}`)},
}

// Baseline holds the SHA-256 digests of credential matches already present in
// baseline blobs, scanned one slice at a time so multi-line rules never span
// across two blobs.
type Baseline struct {
	old map[[32]byte]bool
}

// NewBaseline indexes every credential match across befores, scanning each
// baseline slice separately.
func NewBaseline(befores ...[]byte) Baseline {
	var b Baseline
	b.Add(befores...)
	return b
}

// Add indexes every credential match in each slice of befores, keeping slices
// separate so multi-line rules cannot match across two blobs.
func (b *Baseline) Add(befores ...[]byte) {
	for _, s := range befores {
		for _, m := range matches(s) {
			if b.old == nil {
				b.old = map[[32]byte]bool{}
			}
			b.old[m.sum] = true
		}
	}
}

// Added returns the names of the rules that match in after and do not appear
// in b or in any slice of extraBefores.
func (b Baseline) Added(after []byte, extraBefores ...[]byte) []string {
	var extra Baseline
	extra.Add(extraBefores...)
	var found []string
	for _, m := range matches(after) {
		if !b.old[m.sum] && !extra.old[m.sum] {
			found = append(found, m.rule)
		}
	}
	return names(found)
}

// Added returns the names of the rules that match in after but not in
// before, so a credential a file already held, such as a test fixture, does
// not count against the change. Pass a nil before for a new file.
func Added(before, after []byte) []string {
	return AddedAll(after, before)
}

// AddedAll returns the names of the rules that match in after but not in any
// slice of befores, scanning each baseline slice separately so multi-line
// rules cannot match across two parent blobs of a merge.
func AddedAll(after []byte, befores ...[]byte) []string {
	return NewBaseline(befores...).Added(after)
}

// Found returns the names of the rules that match anywhere in text, for
// text that is about to be posted.
func Found(text string) []string {
	var found []string
	for _, m := range matches([]byte(text)) {
		found = append(found, m.rule)
	}
	return names(found)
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

// names sorts and dedupes rule names.
func names(found []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range found {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
