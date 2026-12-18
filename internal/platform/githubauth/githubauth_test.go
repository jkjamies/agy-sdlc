package githubauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHub plays GitHub's login endpoints and /user.
type fakeGitHub struct {
	mu sync.Mutex
	// polls are the answers to the device flow's polls, in order: an error
	// code, or "" for the token.
	polls []string
	// refuse is the error a renewal gets, if any.
	refuse string
	// noExpiry leaves out how long a login code lasts.
	noExpiry  bool
	forms     []url.Values
	refreshes int
	issued    int
}

func (f *fakeGitHub) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/user" {
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Bearer ghu_") && !strings.HasPrefix(auth, "Bearer github_pat_") {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			reply(map[string]any{"login": "jkjamies", "id": 69278911})
			return
		}
		r.ParseForm()
		f.forms = append(f.forms, r.PostForm)
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("%s asked for %q, not JSON", r.URL.Path, r.Header.Get("Accept"))
		}
		tokens := func() {
			f.issued++
			reply(map[string]any{"access_token": fmt.Sprintf("ghu_%d", f.issued), "expires_in": 28800,
				"refresh_token": fmt.Sprintf("ghr_%d", f.issued), "refresh_token_expires_in": 15897600,
				"token_type": "bearer", "scope": ""})
		}
		switch {
		case r.URL.Path == "/login/device/code":
			code := map[string]any{"device_code": "dev-code", "user_code": "WDJB-MJHT",
				"verification_uri": "https://github.com/login/device", "expires_in": 900, "interval": 5}
			if f.noExpiry {
				delete(code, "expires_in")
			}
			reply(code)
		case r.PostForm.Get("grant_type") == "refresh_token":
			f.refreshes++
			if f.refuse != "" {
				reply(map[string]any{"error": f.refuse})
				return
			}
			tokens()
		default:
			next := ""
			if len(f.polls) > 0 {
				next, f.polls = f.polls[0], f.polls[1:]
			}
			if next == "" {
				tokens()
				return
			}
			ans := map[string]any{"error": next}
			if next == "slow_down" {
				ans["interval"] = 10
			}
			reply(ans)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// clock is a time the test moves by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newApp(t *testing.T, f *fakeGitHub, c *clock) (App, *[]time.Duration) {
	srv := f.serve(t)
	var waits []time.Duration
	return App{ClientID: "Iv23liTest", Web: srv.URL, API: srv.URL, Now: c.now,
		Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); c.t = c.t.Add(d); return nil }}, &waits
}

var start = time.Date(2026, 10, 14, 21, 0, 0, 0, time.UTC)

func TestALoginWaitsForThePersonAndSlowsDownWhenTold(t *testing.T) {
	f := &fakeGitHub{polls: []string{"authorization_pending", "slow_down", "authorization_pending", ""}}
	c := &clock{start}
	a, waits := newApp(t, f, c)
	code, err := a.Start(t.Context())
	if err != nil || code.UserCode != "WDJB-MJHT" || code.VerificationURI != "https://github.com/login/device" {
		t.Fatalf("Start() = %+v, %v", code, err)
	}
	got, err := a.Wait(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	// GitHub's interval first, then the 10 seconds its slow_down asked for.
	if want := []time.Duration{5 * time.Second, 5 * time.Second, 10 * time.Second, 10 * time.Second}; fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
	expires := got.AccessExpires.Equal(c.t.Add(8*time.Hour)) && got.RefreshExpires.Equal(c.t.Add(15897600*time.Second))
	if got.Login != "jkjamies" || got.ID != 69278911 || got.Access != "ghu_1" || got.Refresh != "ghr_1" || !expires {
		t.Fatalf("Wait() = %#v %v %v", got, got.AccessExpires, got.RefreshExpires)
	}
}

func TestACodeThatDoesntSayHowLongItLastsIsRefused(t *testing.T) {
	// Without it the code would read as expired before anyone could enter it.
	a, _ := newApp(t, &fakeGitHub{noExpiry: true}, &clock{start})
	if _, err := a.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "how long its code lasts") {
		t.Fatalf("Start() = %v", err)
	}
}

func TestLoggingInNeedsTheClientIDAlone(t *testing.T) {
	f := &fakeGitHub{}
	a, _ := newApp(t, f, &clock{start})
	code, err := a.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	tok, err := a.Wait(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Refresh(t.Context(), tok); err != nil {
		t.Fatal(err)
	}
	// No secret of the App's goes anywhere: a copy of the tool carries none.
	for _, form := range f.forms {
		if form.Get("client_id") != "Iv23liTest" || form.Has("client_secret") {
			t.Errorf("form = %v", form)
		}
	}
	if len(f.forms) != 3 {
		t.Fatalf("forms = %v", f.forms)
	}
}

func TestALoginCanEndWithoutAToken(t *testing.T) {
	for answer, want := range map[string]string{
		"expired_token":         ErrCodeExpired.Error(),
		"access_denied":         ErrDenied.Error(),
		"device_flow_disabled":  "tick Enable Device Flow",
		"incorrect_device_code": "incorrect_device_code",
	} {
		f := &fakeGitHub{polls: []string{"authorization_pending", answer}}
		a, _ := newApp(t, f, &clock{start})
		code, _ := a.Start(t.Context())
		if _, err := a.Wait(t.Context(), code); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: Wait() = %v, want %q", answer, err, want)
		}
	}
	// Nobody enters the code before it expires.
	f := &fakeGitHub{polls: []string{"authorization_pending", "authorization_pending"}}
	c := &clock{start}
	a, _ := newApp(t, f, c)
	code, _ := a.Start(t.Context())
	code.Expires = start.Add(8 * time.Second)
	if _, err := a.Wait(t.Context(), code); !errors.Is(err, ErrCodeExpired) {
		t.Fatalf("Wait() = %v", err)
	}
}

func TestARenewalSpendsTheRefreshTokenAndStaysTheSamePersons(t *testing.T) {
	f := &fakeGitHub{}
	a, _ := newApp(t, f, &clock{start})
	old := Tokens{Login: "jkjamies", ID: 69278911, Access: "ghu_old", Refresh: "ghr_old"}
	got, err := a.Refresh(t.Context(), old)
	if err != nil || got.Login != "jkjamies" || got.ID != 69278911 || got.Access != "ghu_1" || got.Refresh != "ghr_1" {
		t.Fatalf("Refresh() = %#v, %v", got, err)
	}
	if form := f.forms[0]; form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "ghr_old" {
		t.Fatalf("form = %v", form)
	}
	f.refuse = "bad_refresh_token"
	if _, err := a.Refresh(t.Context(), got); !errors.Is(err, ErrLoginNeeded) {
		t.Fatalf("Refresh() = %v; a spent refresh token means logging in again", err)
	}
}

func TestTheLoginFileIsTheOwnersAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets", "github-user.json")
	s := Store{Path: path}
	if _, err := s.Load(); !errors.Is(err, ErrLoginNeeded) {
		t.Fatalf("Load() = %v with no login", err)
	}
	want := Tokens{Login: "jkjamies", ID: 1, Access: "ghu_1", Refresh: "ghr_1", AccessExpires: start}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	for p, perm := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != perm {
			t.Errorf("%s = %v, %v; want %v", p, info.Mode().Perm(), err, perm)
		}
	}
	if got, err := s.Load(); err != nil || got.Access != "ghu_1" || !got.AccessExpires.Equal(start) {
		t.Fatalf("Load() = %#v, %v", got, err)
	}
	os.Chmod(path, 0o644)
	if _, err := s.Load(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("Load() = %v; a login others can read is refused", err)
	}
	if err := s.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(); err != nil {
		t.Fatalf("Remove() = %v; forgetting no login is fine", err)
	}
}

func TestALoginNeverPrintsItsTokens(t *testing.T) {
	tok := Tokens{Login: "jkjamies", Access: "ghu_secret", Refresh: "ghr_secret"}
	for _, s := range []string{fmt.Sprint(tok), fmt.Sprintf("%v %+v %#v %s", tok, tok, tok, tok), fmt.Sprint(&tok)} {
		if strings.Contains(s, "secret") || !strings.Contains(s, "jkjamies") {
			t.Errorf("printed %q", s)
		}
	}
}

// source is a Source over a stored login that expires at expires.
func source(t *testing.T, f *fakeGitHub, c *clock, expires time.Time) (Source, Store) {
	t.Helper()
	a, _ := newApp(t, f, c)
	dir := t.TempDir()
	st := Store{Path: filepath.Join(dir, "github-user.json")}
	stored := Tokens{Login: "jkjamies", ID: 1, Access: "ghu_stored", Refresh: "ghr_stored", AccessExpires: expires, RefreshExpires: start.Add(180 * 24 * time.Hour)}
	if err := st.Save(stored); err != nil {
		t.Fatal(err)
	}
	// No LockDir: the lock sits beside the login file.
	return Source{App: a, Store: st}, st
}

func TestTheTokenIsRenewedShortlyBeforeItExpires(t *testing.T) {
	f := &fakeGitHub{}
	c := &clock{start}
	s, st := source(t, f, c, start.Add(time.Hour))
	if tok, err := s.Token(t.Context()); err != nil || tok != "ghu_stored" || f.refreshes != 0 {
		t.Fatalf("Token() = %q, %v after %d renewals; an hour left is enough", tok, err, f.refreshes)
	}
	c.t = start.Add(57 * time.Minute)
	if tok, err := s.Token(t.Context()); err != nil || tok != "ghu_1" || f.refreshes != 1 {
		t.Fatalf("Token() = %q, %v after %d renewals; 3 minutes left is not", tok, err, f.refreshes)
	}
	if saved, _ := st.Load(); saved.Access != "ghu_1" || saved.Refresh != "ghr_1" || saved.Login != "jkjamies" {
		t.Fatalf("stored %#v; the new pair replaces the spent one", saved)
	}
}

func TestTwoRenewalsAtOnceSpendTheRefreshTokenOnce(t *testing.T) {
	f := &fakeGitHub{}
	c := &clock{start}
	s, _ := source(t, f, c, start.Add(time.Minute))
	var wg sync.WaitGroup
	got := make([]string, 4)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := s.Token(context.Background())
			if err != nil {
				t.Error(err)
			}
			got[i] = tok
		}()
	}
	wg.Wait()
	if f.refreshes != 1 {
		t.Fatalf("%d renewals; a refresh token spent twice would end the login", f.refreshes)
	}
	for _, tok := range got {
		if tok != "ghu_1" {
			t.Fatalf("tokens = %v", got)
		}
	}
}

func TestANewLoginWaitsForARenewalUnderWay(t *testing.T) {
	f := &fakeGitHub{}
	c := &clock{start}
	s, _ := source(t, f, c, start.Add(time.Minute))
	// A renewal holds the lock; a login saved meanwhile waits for it, then
	// lands, rather than be written over by the renewal.
	release, err := s.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	go func() { saved <- s.Replace(context.Background(), Tokens{Login: "jkjamies", Access: "ghu_new"}) }()
	select {
	case err := <-saved:
		t.Fatalf("a new login was saved under a renewal: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if got, err := s.Store.Load(); err != nil || got.Access != "ghu_new" {
		t.Fatalf("the login after the renewal = %v, %v", got, err)
	}
}

func TestAnExpiredRefreshTokenMeansLogInAgain(t *testing.T) {
	f := &fakeGitHub{}
	c := &clock{start.Add(200 * 24 * time.Hour)}
	s, _ := source(t, f, c, start)
	if _, err := s.Token(t.Context()); !errors.Is(err, ErrLoginNeeded) || f.refreshes != 0 {
		t.Fatalf("Token() = %v after %d renewals", err, f.refreshes)
	}
}

func TestVerifyTokenChecksWhoTheTokenBelongsTo(t *testing.T) {
	f := &fakeGitHub{}
	a, _ := newApp(t, f, &clock{start})
	tok, err := a.VerifyToken(t.Context(), " github_pat_123 ")
	if err != nil || tok.Login != "jkjamies" || tok.ID != 69278911 || tok.Access != "github_pat_123" || !tok.AccessExpires.IsZero() {
		t.Fatalf("VerifyToken() = %#v, %v", tok, err)
	}
	if _, err := a.VerifyToken(t.Context(), "   "); err == nil {
		t.Fatal("VerifyToken(empty) succeeded")
	}
	for _, bad := range []string{"ghp_classic123", "gho_oauth123", "github_pat_"} {
		if _, err := a.VerifyToken(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "github_pat_") {
			t.Fatalf("VerifyToken(%q) = %v; want refusal requiring github_pat_", bad, err)
		}
	}
}

func TestDistinctLoginFilesHoldIndependentRenewalLocks(t *testing.T) {
	dir := t.TempDir()
	s1 := Source{Store: Store{Path: filepath.Join(dir, "github-user-alice-app.json")}}
	s2 := Source{Store: Store{Path: filepath.Join(dir, "github-user-bob-token.json")}}
	def := Source{Store: Store{Path: filepath.Join(dir, "github-user.json")}}
	if def.lockName() != "github-login" {
		t.Fatalf("default lockName = %q, want github-login", def.lockName())
	}
	if s1.lockName() == s2.lockName() || s1.lockName() == "github-login" {
		t.Fatalf("per-account lock names collided: %q vs %q", s1.lockName(), s2.lockName())
	}
	rel1, err := s1.Lock(t.Context())
	if err != nil {
		t.Fatalf("s1.Lock() = %v", err)
	}
	defer rel1()
	// Holding s1's lock must not block acquiring s2's lock in the same directory.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	rel2, err := s2.Lock(ctx)
	if err != nil {
		t.Fatalf("s2.Lock() while s1 held = %v", err)
	}
	rel2()
}

func TestSourceWhoReturnsLoginAndErrors(t *testing.T) {
	f := &fakeGitHub{}
	c := &clock{start}
	s, _ := source(t, f, c, start.Add(time.Hour))
	login, err := s.Who(t.Context())
	if err != nil || login != "jkjamies" {
		t.Fatalf("Who() = (%q, %v), want (jkjamies, nil)", login, err)
	}
	missing := Source{Store: Store{Path: filepath.Join(t.TempDir(), "missing.json")}}
	if _, err := missing.Who(t.Context()); !errors.Is(err, ErrLoginNeeded) {
		t.Fatalf("Who(missing) = %v, want ErrLoginNeeded", err)
	}
}
