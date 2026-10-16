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

func TestAnErrorSaysItsStatusAndAShortBody(t *testing.T) {
	err := &Error{Status: 404, Body: `{"message":"Not Found"}`}
	if got := err.Error(); got != `GitHub API 404: {"message":"Not Found"}` {
		t.Errorf("Error() = %q", got)
	}
	// A body is cut on a character's boundary, never inside one.
	if got := truncate("héllo", 2); got != "h…" {
		t.Errorf("truncate() = %q", got)
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate() of a short body = %q", got)
	}
}
