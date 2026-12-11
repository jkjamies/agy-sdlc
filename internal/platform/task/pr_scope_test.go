package task

import (
	"strings"
	"testing"
)

func TestPRScopeHelpers(t *testing.T) {
	t.Parallel()
	if got := PRFullName(" Acme ", " Svc "); got != "acme/svc" {
		t.Fatalf("PRFullName = %q, want acme/svc", got)
	}
	if got := PRFullName("acme", ""); got != "" {
		t.Fatalf("PRFullName(empty repo) = %q, want empty", got)
	}

	originCases := []struct {
		in, want string
	}{
		{"", "https://github.com"},
		{"https://GitHub.com:443/", "https://github.com"},
		{"https://ghe.example.com:8443/acme/svc", "https://ghe.example.com:8443"},
		{"http://localhost:80/acme/svc", "http://localhost"},
		{"http://127.0.0.1:8080/acme/svc", "http://127.0.0.1:8080"},
		{"http://[::1]:8080/acme/svc", "http://[::1]:8080"},
		{"http://example.com/", "http://example.com"},
		{"ftp://example.com/", "ftp://example.com"},
		{"https://user:pass@github.com/", "https://user:pass@github.com"},
		{"https:///nohost", "https:///nohost"},
		{"https://bad host/", "https://bad host"},
	}
	for _, tc := range originCases {
		if got := NormalizePROrigin(tc.in); got != tc.want {
			t.Errorf("NormalizePROrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if orig, owner, repo, ok := ParsePRURLIdentity("https://ghe.example.com:443/Acme/Svc/pull/7"); !ok || orig != "https://ghe.example.com" || owner != "Acme" || repo != "Svc" {
		t.Fatalf("ParsePRURLIdentity(valid) = (%q, %q, %q, %v)", orig, owner, repo, ok)
	}
	for _, bad := range []string{"", "http://example.com/a/b/pull/7", "https://github.com/a/b/issues/7", "https://github.com/a/b", "https://user@github.com/a/b/pull/7"} {
		if _, _, _, ok := ParsePRURLIdentity(bad); ok {
			t.Errorf("ParsePRURLIdentity(%q) = ok, want false", bad)
		}
	}
	if _, ok := canonicalHTTPSOrigin("https://[::1"); ok {
		t.Fatal("canonicalHTTPSOrigin(malformed IPv6) = ok, want false")
	}

	hGH := PRScopeHash("", "acme", "svc")
	hGHE := PRScopeHash("https://ghe.example.com", "acme", "svc")
	hOther := PRScopeHash("", "acme", "other")
	if len(hGH) != 12 || hGH == hGHE || hGH == hOther || hGHE == hOther {
		t.Fatalf("hashes = (%q, %q, %q); want distinct 12-hex digests", hGH, hGHE, hOther)
	}

	scoped := RoundTaskID("demo", "https://ghe.example.com", "acme", "svc", 7, 2)
	if !ValidID(scoped) || scoped != "demo-"+hGHE+"-pr7-r2" {
		t.Fatalf("RoundTaskID = %q (valid=%v)", scoped, ValidID(scoped))
	}
	if got := RoundTaskPrefix("demo", "", "", "", 7); got != "demo-pr7-r" {
		t.Fatalf("RoundTaskPrefix(empty identity) = %q, want demo-pr7-r", got)
	}
	// Long repository aliases are trimmed cleanly within ValidID's 64-byte cap.
	longRepo := strings.Repeat("a", 60) + "----"
	longID := RoundTaskID(longRepo, "https://ghe.example.com", "acme", "svc", 7, 123456)
	if !ValidID(longID) || len(longID) > 64 {
		t.Fatalf("long RoundTaskID = %q (len=%d, valid=%v)", longID, len(longID), ValidID(longID))
	}
	if got := LegacyRoundTaskPrefix("", 7); got != "r-pr7-r" {
		t.Fatalf("LegacyRoundTaskPrefix(empty repo) = %q, want r-pr7-r", got)
	}

	gheURL := "https://ghe.example.com/acme/svc/pull/7"
	ghURL := "https://github.com/acme/svc/pull/7"
	if got := DefaultRoundTaskID("demo", 7, gheURL); got != "demo-"+hGHE+"-pr7-r1" {
		t.Fatalf("DefaultRoundTaskID(ghe) = %q", got)
	}
	if got := DefaultRoundTaskID("demo", 7, ""); got != "demo-pr7-r1" {
		t.Fatalf("DefaultRoundTaskID(empty) = %q, want demo-pr7-r1", got)
	}

	// MatchesRoundTaskID enforces PR identity when prURL is valid.
	if !MatchesRoundTaskID(scoped, "demo", 7, gheURL) {
		t.Fatalf("MatchesRoundTaskID(%q, gheURL) = false, want true", scoped)
	}
	if MatchesRoundTaskID(scoped, "demo", 7, ghURL) {
		t.Fatalf("MatchesRoundTaskID(%q, ghURL) = true, want false", scoped)
	}
	if MatchesRoundTaskID("demo-pr7-r1", "demo", 7, gheURL) {
		t.Fatal("MatchesRoundTaskID(legacy, gheURL) = true, want false")
	}
	if !MatchesRoundTaskID("demo-pr7-r1", "demo", 7, ghURL) {
		t.Fatal("MatchesRoundTaskID(legacy, ghURL) = false, want true")
	}
	// Without prURL, both legacy and scoped IDs for the repo and PR match, while unrelated IDs do not.
	if !MatchesRoundTaskID("demo-pr7-r3", "demo", 7, "") {
		t.Fatal("MatchesRoundTaskID(legacy, empty prURL) = false, want true")
	}
	if !MatchesRoundTaskID(scoped, "demo", 7, "") {
		t.Fatalf("MatchesRoundTaskID(%q, empty prURL) = false, want true", scoped)
	}
	for _, bad := range []string{"demo-pr8-r1", "demo-pr7-rx", "demo-zzzzzzzzzzzz-pr7-r1", "demo-short-pr7-r1", "other-" + hGHE + "-pr7-r1", "demo-pr7-r"} {
		if MatchesRoundTaskID(bad, "demo", 7, "") {
			t.Errorf("MatchesRoundTaskID(%q, empty prURL) = true, want false", bad)
		}
	}
}

func TestPRScopeLongAliasesPreserveLegacyAndDistinctDiscriminators(t *testing.T) {
	t.Parallel()
	gheURL := "https://ghe.example.com/acme/svc/pull/7"
	ghURL := "https://github.com/acme/svc/pull/7"

	// Distinct 40-char aliases sharing a 39-char prefix produce distinct bounded
	// scoped prefixes/IDs that stay invariant across round numbers.
	aliasX := strings.Repeat("a", 39) + "x"
	aliasY := strings.Repeat("a", 39) + "y"
	prefixX := RoundTaskPrefix(aliasX, "https://ghe.example.com", "acme", "svc", 7)
	prefixY := RoundTaskPrefix(aliasY, "https://ghe.example.com", "acme", "svc", 7)
	if prefixX == prefixY {
		t.Fatalf("RoundTaskPrefix collided for distinct long aliases: %q", prefixX)
	}
	idX1 := RoundTaskID(aliasX, "https://ghe.example.com", "acme", "svc", 7, 1)
	idXMax := RoundTaskID(aliasX, "https://ghe.example.com", "acme", "svc", 7, 999999)
	idY1 := RoundTaskID(aliasY, "https://ghe.example.com", "acme", "svc", 7, 1)
	for _, id := range []string{idX1, idXMax, idY1} {
		if !ValidID(id) || len(id) > 64 {
			t.Fatalf("long RoundTaskID = %q (len=%d, valid=%v)", id, len(id), ValidID(id))
		}
	}
	if !strings.HasPrefix(idX1, prefixX) || !strings.HasPrefix(idXMax, prefixX) {
		t.Fatalf("prefix %q not stable across round IDs %q and %q", prefixX, idX1, idXMax)
	}
	if !MatchesRoundTaskID(idX1, aliasX, 7, gheURL) || MatchesRoundTaskID(idX1, aliasY, 7, gheURL) {
		t.Fatalf("scoped long-alias matching with prURL failed for %q", idX1)
	}
	if !MatchesRoundTaskID(idX1, aliasX, 7, "") || MatchesRoundTaskID(idX1, aliasY, 7, "") {
		t.Fatalf("scoped long-alias matching without prURL failed for %q", idX1)
	}

	// Legacy prefixes stay untrimmed so existing 62-byte legacy IDs remain
	// discoverable without cross-matching a shorter alias.
	alias55 := strings.Repeat("a", 55)
	alias53 := strings.Repeat("a", 53)
	alias52 := strings.Repeat("a", 52)
	if got := LegacyRoundTaskPrefix(alias55, 7); got != alias55+"-pr7-r" {
		t.Fatalf("LegacyRoundTaskPrefix(55) = %q, want untrimmed prefix", got)
	}
	legacy55 := alias55 + "-pr7-r1"
	if !ValidID(legacy55) {
		t.Fatalf("expected %q to be a valid 62-byte legacy ID", legacy55)
	}
	if !MatchesRoundTaskID(legacy55, alias55, 7, ghURL) || !MatchesRoundTaskID(legacy55, alias55, 7, "") {
		t.Fatalf("MatchesRoundTaskID rejected existing untrimmed legacy ID %q", legacy55)
	}
	if MatchesRoundTaskID(legacy55, alias55, 7, gheURL) {
		t.Fatalf("MatchesRoundTaskID matched legacy ID %q against enterprise PR URL", legacy55)
	}
	legacy52 := alias52 + "-pr7-r1"
	if MatchesRoundTaskID(legacy52, alias53, 7, ghURL) || MatchesRoundTaskID(legacy52, alias53, 7, "") {
		t.Fatalf("MatchesRoundTaskID cross-matched 52-char legacy ID %q for 53-char alias", legacy52)
	}

	// Bounded unscoped fallback generation remains <= 64 bytes, disambiguates
	// long aliases, and is recognized by MatchesRoundTaskID.
	bounded55 := RoundTaskID(alias55, "", "", "", 7, 123456)
	bounded53 := RoundTaskID(alias53, "", "", "", 7, 123456)
	default55 := DefaultRoundTaskID(alias55, 7, "")
	for _, id := range []string{bounded55, bounded53, default55} {
		if !ValidID(id) || len(id) > 64 {
			t.Fatalf("bounded unscoped ID = %q (len=%d, valid=%v)", id, len(id), ValidID(id))
		}
	}
	if bounded55 == bounded53 {
		t.Fatalf("bounded unscoped IDs collided: %q", bounded55)
	}
	if !MatchesRoundTaskID(bounded55, alias55, 7, ghURL) || !MatchesRoundTaskID(bounded55, alias55, 7, "") {
		t.Fatalf("MatchesRoundTaskID rejected bounded unscoped ID %q", bounded55)
	}
	if MatchesRoundTaskID(bounded55, alias53, 7, ghURL) || MatchesRoundTaskID(bounded55, alias53, 7, "") {
		t.Fatalf("MatchesRoundTaskID cross-matched bounded unscoped ID %q for distinct alias", bounded55)
	}

	// Degenerate punctuation-only and tight-budget inputs still yield valid bounded prefixes.
	dashID := RoundTaskID(strings.Repeat("-", 50), "https://ghe.example.com", "acme", "svc", 7, 1)
	if !ValidID(dashID) || len(dashID) > 64 {
		t.Fatalf("punctuation-only RoundTaskID = %q (len=%d, valid=%v)", dashID, len(dashID), ValidID(dashID))
	}
	tight := trimRoundPrefix(aliasX, strings.Repeat("s", 50))
	if len(tight) > 64-maxRoundSeqDigits {
		t.Fatalf("tight trimRoundPrefix = %q (len=%d)", tight, len(tight))
	}
}
