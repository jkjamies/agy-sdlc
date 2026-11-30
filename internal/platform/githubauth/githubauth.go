// Package githubauth logs a person in to GitHub through the framework's
// GitHub App, with GitHub's device flow, and keeps their token fresh.
//
// The token acts as the person. GitHub shows their name with the App's
// badge, and the token can do only what they can do, what the App's
// permissions allow, and only where the App is installed. Logging in needs
// only the App's client ID, which is public by design: no App secret or key
// is involved, so a copy of the tool carries none.
package githubauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
)

// The endpoints for github.com.
const (
	DefaultWeb = "https://github.com"
	DefaultAPI = "https://api.github.com"
)

// The ways a login ends without a token.
var (
	// ErrLoginNeeded means the person has to log in again: there is no
	// login yet, or its refresh token is spent, has expired, or was used
	// somewhere else.
	ErrLoginNeeded = errors.New("log in to GitHub: run agy-orchestrator login")
	// ErrCodeExpired means nobody entered the code in time.
	ErrCodeExpired = errors.New("the login code expired before it was entered; start again")
	// ErrDenied means the person turned the login down on GitHub.
	ErrDenied = errors.New("the login was cancelled on GitHub")
)

// App is the GitHub App people log in through.
type App struct {
	ClientID string // public by design
	Web      string // where login/device lives; DefaultWeb when empty
	API      string // DefaultAPI when empty
	HTTP     *http.Client
	Now      func() time.Time
	// Sleep waits between polls; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Code is a login in progress: what the person enters, and where.
type Code struct {
	device          string // the App's half, which only this process holds
	UserCode        string // what the person types, such as WDJB-MJHT
	VerificationURI string
	Expires         time.Time
	Interval        time.Duration
}

// Tokens is a person's login. GitHub expires the access token after 8
// hours. The refresh token renews it, lasts 6 months, and is replaced each
// time it is used. Its String and GoString name the person, never the
// tokens, so printing a login can't leak it.
type Tokens struct {
	Login          string    `json:"login"`
	ID             int64     `json:"id"`
	Access         string    `json:"access_token"`
	AccessExpires  time.Time `json:"access_expires,omitzero"` // zero for a token that doesn't expire
	Refresh        string    `json:"refresh_token,omitempty"`
	RefreshExpires time.Time `json:"refresh_expires,omitzero"`
}

func (t Tokens) String() string   { return fmt.Sprintf("GitHub login for %s", t.Login) }
func (t Tokens) GoString() string { return t.String() }

// oauthReply is what GitHub's OAuth endpoints answer, success or error.
// Device flow errors come back as JSON with a 200.
type oauthReply struct {
	DeviceCode       string `json:"device_code"`
	UserCode         string `json:"user_code"`
	VerificationURI  string `json:"verification_uri"`
	ExpiresIn        int    `json:"expires_in"`
	Interval         int    `json:"interval"`
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int    `json:"refresh_token_expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// Start asks GitHub for a login code, with the client ID alone.
func (a App) Start(ctx context.Context) (Code, error) {
	var r oauthReply
	if err := a.post(ctx, "/login/device/code", url.Values{"client_id": {a.ClientID}}, &r); err != nil {
		return Code{}, err
	}
	if r.Error != "" {
		return Code{}, oauthError(r)
	}
	if r.DeviceCode == "" || r.UserCode == "" || r.VerificationURI == "" {
		return Code{}, errors.New("GitHub answered the login request without a code")
	}
	if r.ExpiresIn <= 0 {
		return Code{}, errors.New("GitHub answered the login request without saying how long its code lasts")
	}
	interval := time.Duration(r.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return Code{device: r.DeviceCode, UserCode: r.UserCode, VerificationURI: r.VerificationURI,
		Expires: a.now().Add(time.Duration(r.ExpiresIn) * time.Second), Interval: interval}, nil
}

// Wait polls until the person enters the code, turns the login down, or
// the code expires, and then asks GitHub whose login it is.
func (a App) Wait(ctx context.Context, c Code) (Tokens, error) {
	interval := c.Interval
	for {
		if !c.Expires.IsZero() && !a.now().Before(c.Expires) {
			return Tokens{}, ErrCodeExpired
		}
		if err := a.sleep(ctx, interval); err != nil {
			return Tokens{}, err
		}
		var r oauthReply
		form := url.Values{"client_id": {a.ClientID}, "device_code": {c.device},
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}
		if err := a.post(ctx, "/login/oauth/access_token", form, &r); err != nil {
			return Tokens{}, err
		}
		switch r.Error {
		case "":
			return a.tokens(ctx, r, "", 0)
		case "authorization_pending":
		case "slow_down":
			// GitHub says how long to wait now; without it, add 5 seconds.
			if r.Interval > 0 {
				interval = time.Duration(r.Interval) * time.Second
			} else {
				interval += 5 * time.Second
			}
		case "expired_token", "token_expired":
			return Tokens{}, ErrCodeExpired
		case "access_denied":
			return Tokens{}, ErrDenied
		default:
			return Tokens{}, oauthError(r)
		}
	}
}

// Refresh spends t's refresh token on a new pair. The login stays the
// same person's.
func (a App) Refresh(ctx context.Context, t Tokens) (Tokens, error) {
	if t.Refresh == "" {
		return Tokens{}, ErrLoginNeeded
	}
	var r oauthReply
	form := url.Values{"client_id": {a.ClientID}, "grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}}
	if err := a.post(ctx, "/login/oauth/access_token", form, &r); err != nil {
		return Tokens{}, err
	}
	if r.Error == "bad_refresh_token" {
		return Tokens{}, ErrLoginNeeded
	}
	if r.Error != "" {
		return Tokens{}, oauthError(r)
	}
	return a.tokens(ctx, r, t.Login, t.ID)
}

// IsFineGrainedToken reports whether token has GitHub's fine-grained
// personal access token prefix (github_pat_...).
func IsFineGrainedToken(token string) bool {
	return strings.HasPrefix(token, "github_pat_") && token != "github_pat_"
}

// VerifyToken checks that token is a fine-grained personal access token that
// GitHub accepts, and returns a non-expiring login for the account it belongs
// to.
func (a App) VerifyToken(ctx context.Context, token string) (Tokens, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Tokens{}, errors.New("a personal access token is required")
	}
	if !IsFineGrainedToken(token) {
		return Tokens{}, errors.New("token mode requires a fine-grained personal access token (github_pat_...); classic tokens carry broad scopes such as workflow")
	}
	return a.tokens(ctx, oauthReply{AccessToken: token}, "", 0)
}

// tokens turns a token reply into a login. A new login asks GitHub whose it
// is; a renewed one keeps whose it was.
func (a App) tokens(ctx context.Context, r oauthReply, login string, id int64) (Tokens, error) {
	if r.AccessToken == "" {
		return Tokens{}, errors.New("GitHub answered without a token")
	}
	now := a.now()
	t := Tokens{Login: login, ID: id, Access: r.AccessToken, Refresh: r.RefreshToken}
	if r.ExpiresIn > 0 {
		t.AccessExpires = now.Add(time.Duration(r.ExpiresIn) * time.Second)
	}
	if r.RefreshExpiresIn > 0 {
		t.RefreshExpires = now.Add(time.Duration(r.RefreshExpiresIn) * time.Second)
	}
	if t.Login == "" {
		var me struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		}
		c := githubapp.Client{Auth: "Bearer " + t.Access, API: a.api(), HTTP: a.HTTP}
		if err := c.Do(ctx, http.MethodGet, "/user", nil, &me); err != nil {
			return Tokens{}, fmt.Errorf("ask GitHub whose login this is: %w", err)
		}
		if me.Login == "" {
			return Tokens{}, errors.New("GitHub didn't say whose login this is")
		}
		t.Login, t.ID = me.Login, me.ID
	}
	return t, nil
}

func (a App) post(ctx context.Context, path string, form url.Values, out *oauthReply) error {
	web := a.Web
	if web == "" {
		web = DefaultWeb
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(web, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hc := a.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil || (resp.StatusCode/100 != 2 && out.Error == "") {
		return fmt.Errorf("GitHub's login endpoint answered %d", resp.StatusCode)
	}
	return nil
}

// oauthError names GitHub's error, and what to do about the one a person
// can fix in the App's settings.
func oauthError(r oauthReply) error {
	switch r.Error {
	case "device_flow_disabled":
		return errors.New("the App doesn't allow logging in from a terminal: tick Enable Device Flow in its settings on GitHub")
	case "incorrect_client_credentials":
		return errors.New("GitHub doesn't know the App's client ID; check client_id in the App config")
	}
	if r.ErrorDescription != "" {
		return fmt.Errorf("GitHub: %s: %s", r.Error, r.ErrorDescription)
	}
	return fmt.Errorf("GitHub: %s", r.Error)
}

func (a App) api() string {
	if a.API == "" {
		return DefaultAPI
	}
	return a.API
}

func (a App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a App) sleep(ctx context.Context, d time.Duration) error {
	if a.Sleep != nil {
		return a.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
