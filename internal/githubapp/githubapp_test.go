package githubapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGraphQLErrorsAreErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Could not resolve to a PullRequest"}]}`))
	}))
	defer srv.Close()
	var out any
	err := Client{Auth: "token x", API: srv.URL}.GraphQL(context.Background(), "query{}", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Fatalf("err = %v", err)
	}
}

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
