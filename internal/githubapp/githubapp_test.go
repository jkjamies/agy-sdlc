package githubapp

import (
	"context"
	"errors"
	"fmt"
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
	if err == nil || !strings.Contains(err.Error(), "Could not resolve") || Forbidden(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestARefusalIsToldApartFromAFailure(t *testing.T) {
	for err, want := range map[error]bool{
		&GraphQLError{Type: "FORBIDDEN", Message: "Resource not accessible by integration"}: true,
		fmt.Errorf("checks: %w", &Error{Status: http.StatusForbidden}):                      true,
		&GraphQLError{Type: "NOT_FOUND"}:                                                    false,
		&Error{Status: http.StatusBadGateway}:                                               false,
		errors.New("connection reset"):                                                      false,
	} {
		if got := Forbidden(err); got != want {
			t.Errorf("Forbidden(%v) = %v", err, got)
		}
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
