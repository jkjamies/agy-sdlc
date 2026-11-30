package ghname

import (
	"strings"
	"testing"
)

func TestALoginCanBeAnEnterprisesManagedUsers(t *testing.T) {
	for _, s := range []string{"octocat", "Octo-Cat", "a", "jkjamies_acme", "mona-lisa_ghe1", "acme_admin",
		strings.Repeat("a", 39), strings.Repeat("a", 34) + "_acme"} {
		if !IsLogin(s) {
			t.Errorf("IsLogin(%q) = false", s)
		}
	}
	for _, s := range []string{"", "@octocat", "octocat@example.com", "Mona Lisa", "-octocat", "_acme", "octocat_",
		"octo_cat_acme", "octocat_ac-me", "octo.cat", "github.com/octocat", strings.Repeat("a", 40),
		strings.Repeat("a", 34) + "_acme1"} {
		if IsLogin(s) {
			t.Errorf("IsLogin(%q) = true", s)
		}
	}
}
