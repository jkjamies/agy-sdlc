package task

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	// maxRoundSeqDigits reserves room in the 64-byte ValidID budget so the
	// round prefix is invariant across round numbers for the same PR identity.
	maxRoundSeqDigits = 6
	// aliasHashLen is the 12-hex-character (48-bit) SHA-256 digest appended
	// when truncating a long repository alias so distinct aliases never collide.
	aliasHashLen     = 12
	defaultGitHubWeb = "https://github.com"
)

// PRFullName returns canonical lowercase "owner/repo", or "" if either is empty.
func PRFullName(owner, repo string) string {
	owner, repo = strings.TrimSpace(owner), strings.TrimSpace(repo)
	if owner == "" || repo == "" {
		return ""
	}
	return strings.ToLower(owner) + "/" + strings.ToLower(repo)
}

// NormalizePROrigin returns the canonical scheme://host[:port] origin for web,
// defaulting to https://github.com when web is empty.
func NormalizePROrigin(web string) string {
	web = strings.TrimSpace(web)
	if web == "" {
		return defaultGitHubWeb
	}
	if orig, ok := canonicalHTTPSOrigin(web); ok {
		return orig
	}
	return strings.ToLower(strings.TrimRight(web, "/"))
}

// PRScopeHash returns the 12-hex-character identity digest for (origin, owner/repo).
func PRScopeHash(origin, owner, repo string) string {
	sum := sha256.Sum256([]byte(NormalizePROrigin(origin) + "\n" + PRFullName(owner, repo)))
	return hex.EncodeToString(sum[:6])
}

// ParsePRURLIdentity extracts canonical origin, owner, and repo from a pull
// request URL (https://.../owner/repo/pull/N or permitted loopback http://...).
func ParsePRURLIdentity(raw string) (origin, owner, repo string, ok bool) {
	raw = strings.TrimSpace(raw)
	orig, ok := canonicalHTTPSOrigin(raw)
	if !ok {
		return "", "", "", false
	}
	u, _ := url.Parse(raw)
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	return orig, parts[0], parts[1], true
}

// LegacyRoundTaskPrefix returns the original untrimmed legacy prefix
// "<repo>-pr<N>-r".
func LegacyRoundTaskPrefix(repoName string, number int) string {
	base := strings.ToLower(repoName)
	if base == "" {
		base = "r"
	}
	return fmt.Sprintf("%s-pr%d-r", base, number)
}

func unscopedRoundTaskPrefix(repoName string, number int) string {
	return trimRoundPrefix(repoName, fmt.Sprintf("-pr%d-r", number))
}

// RoundTaskPrefix returns the PR-identity-scoped round prefix
// "<repo>-<hash>-pr<N>-r" when owner and repo are non-empty, or a bounded
// unscoped prefix otherwise.
func RoundTaskPrefix(repoName, origin, owner, repo string, number int) string {
	if PRFullName(owner, repo) == "" {
		return unscopedRoundTaskPrefix(repoName, number)
	}
	suffix := fmt.Sprintf("-%s-pr%d-r", PRScopeHash(origin, owner, repo), number)
	return trimRoundPrefix(repoName, suffix)
}

// RoundTaskID returns the task ID for round seq of pull request #number under
// (repoName, origin, owner, repo).
func RoundTaskID(repoName, origin, owner, repo string, number, seq int) string {
	return fmt.Sprintf("%s%d", RoundTaskPrefix(repoName, origin, owner, repo, number), seq)
}

// DefaultRoundTaskID returns the fallback round-1 task ID for repoName and pull
// request #number, scoped by prURL when valid.
func DefaultRoundTaskID(repoName string, number int, prURL string) string {
	if origin, owner, repo, ok := ParsePRURLIdentity(prURL); ok {
		return RoundTaskID(repoName, origin, owner, repo, number, 1)
	}
	return fmt.Sprintf("%s1", unscopedRoundTaskPrefix(repoName, number))
}

// MatchesRoundTaskID reports whether entryID (case-insensitive) is a resolve
// round task ID for repoName and pull request #number, restricted to prURL's
// PR identity when prURL is valid.
func MatchesRoundTaskID(entryID, repoName string, number int, prURL string) bool {
	lower := strings.ToLower(entryID)
	if origin, owner, repo, ok := ParsePRURLIdentity(prURL); ok {
		if hasDigitsAfter(lower, RoundTaskPrefix(repoName, origin, owner, repo, number)) {
			return true
		}
		return origin == defaultGitHubWeb && matchesUnscopedRoundID(lower, repoName, number)
	}
	if matchesUnscopedRoundID(lower, repoName, number) {
		return true
	}
	return matchesAnyScopedRoundID(lower, repoName, number)
}

func matchesUnscopedRoundID(lower, repoName string, number int) bool {
	legacy := LegacyRoundTaskPrefix(repoName, number)
	if hasDigitsAfter(lower, legacy) {
		return true
	}
	bounded := unscopedRoundTaskPrefix(repoName, number)
	return bounded != legacy && hasDigitsAfter(lower, bounded)
}

func trimRoundPrefix(repoName, suffix string) string {
	base := strings.ToLower(repoName)
	if base == "" {
		base = "r"
	}
	maxBase := max(1, 64-len(suffix)-maxRoundSeqDigits)
	if len(base) > maxBase {
		sum := sha256.Sum256([]byte(base))
		digest := hex.EncodeToString(sum[:aliasHashLen/2])
		if maxBase <= aliasHashLen+1 {
			base = digest[:min(len(digest), maxBase)]
		} else {
			prefix := strings.TrimRight(base[:maxBase-aliasHashLen-1], "-._")
			if prefix == "" {
				base = digest
			} else {
				base = prefix + "_" + digest
			}
		}
	}
	return base + suffix
}

func hasDigitsAfter(s, prefix string) bool {
	seq, ok := strings.CutPrefix(s, prefix)
	return ok && seq != "" && strings.Trim(seq, "0123456789") == ""
}

func matchesAnyScopedRoundID(lower, repoName string, number int) bool {
	marker := fmt.Sprintf("-pr%d-r", number)
	idx := strings.LastIndex(lower, marker)
	if idx < 0 {
		return false
	}
	seq := lower[idx+len(marker):]
	if seq == "" || strings.Trim(seq, "0123456789") != "" {
		return false
	}
	before := lower[:idx]
	if len(before) < 14 || before[len(before)-13] != '-' || !isLowerHex12(before[len(before)-12:]) {
		return false
	}
	sample := trimRoundPrefix(repoName, "-000000000000"+marker)
	wantBase := sample[:len(sample)-len(marker)-13]
	return before[:len(before)-13] == wantBase
}

func isLowerHex12(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return len(s) == 12
}

func canonicalHTTPSOrigin(raw string) (string, bool) {
	if raw == "" || hasControlOrSpace(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	switch scheme {
	case "https":
	case "http":
		if host != "localhost" {
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				return "", false
			}
		}
	default:
		return "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, true
	}
	return scheme + "://" + host, true
}

func hasControlOrSpace(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}
