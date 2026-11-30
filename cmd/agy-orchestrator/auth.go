package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// loginCmd logs the owner in to GitHub: through the App's device flow in
// app mode, or by reading a personal access token in token mode (or when
// --token is given). The login is kept where only the owner can read it.
func loginCmd(args []string) (int, error) {
	fs, e := newFlags("login")
	tokenFlag := fs.Bool("token", false, "log in with a personal access token read from the terminal or standard input")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	a, configured, err := app.LoginApp(e.appPath)
	switch {
	case err == nil:
	case !*tokenFlag:
		return 1, err
	case errors.Is(err, os.ErrNotExist):
		return 1, errors.New("the App config names no owner, so a token can't be checked as theirs: run agy-orchestrator init --token --owner <your login> first")
	case !errors.Is(err, app.ErrNoClientID):
		return 1, err
	}
	ac, loadErr := app.Load(e.appPath)
	if ac.AuthMode != app.AuthApp && ac.AuthMode != app.AuthToken {
		return 1, loadErr
	}
	if *tokenFlag && !ac.IsTokenAuth() {
		return 1, errors.New("the App config is in app mode, which refuses a personal access token: run agy-orchestrator app set --mode token first")
	}
	if *tokenFlag || ac.IsTokenAuth() {
		if ac.Owner == "" {
			return 1, errors.New("the App config names no owner, so a token can't be checked as theirs: run agy-orchestrator init --token --owner <your login> first")
		}
		if loadErr != nil {
			return 1, loadErr
		}
	} else {
		if err := checkClientID(a.ClientID); err != nil {
			return 1, fmt.Errorf("%s: %w", e.appPath, err)
		}
		if ac.Owner != "" && (!ghname.IsLogin(ac.Owner) || len(secretscan.Found(ac.Owner)) > 0) {
			return 1, fmt.Errorf("%s: owner isn't a GitHub login", e.appPath)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := e.loginFile(configured)
	if *tokenFlag || ac.IsTokenAuth() {
		raw, err := readToken(stdin, os.Stderr, "GitHub personal access token: ")
		if err != nil {
			return 1, fmt.Errorf("the token: %w", err)
		}
		t, err := saveToken(ctx, e.appPath, a, ac.Owner, path, raw)
		if err != nil {
			return 1, err
		}
		syncCtx, cancel := context.WithTimeout(ctx, syncWait)
		if err := e.syncRepos(syncCtx); err != nil && !errors.Is(err, githubauth.ErrLoginNeeded) {
			fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: repo sync: %v\n", printable(err.Error()))
		}
		cancel()
		fmt.Printf("Logged in as %s with a personal access token. The login is in %s, readable only by you.\n", printable(t.Login), path)
		return 0, nil
	}
	code, err := a.Start(ctx)
	if err != nil {
		return 1, err
	}
	fmt.Printf("To log in to GitHub as yourself, through the App:\n  1. Open %s\n  2. Enter %s\n\n"+
		"Enter only a code you started yourself, here: whoever gets you to enter theirs gets your access.\n"+
		"Waiting for you; the code expires at %s.\n",
		printable(code.VerificationURI), printable(code.UserCode), code.Expires.Local().Format("15:04"))
	t, err := a.Wait(ctx, code)
	if err != nil {
		return 1, err
	}
	// Under the renewal lock, so a serve renewing the old login meanwhile
	// can't write it back over this one, and a switch to token mode while
	// the code waited isn't overwritten by an App token.
	if err := saveDeviceLogin(ctx, e.appPath, a, path, t); err != nil {
		return 1, err
	}
	syncCtx, cancel := context.WithTimeout(ctx, syncWait)
	if err := e.syncRepos(syncCtx); err != nil && !errors.Is(err, githubauth.ErrLoginNeeded) {
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: repo sync: %v\n", printable(err.Error()))
	}
	cancel()
	fmt.Printf("Logged in as %s. The login is in %s, readable only by you, and it renews itself.\n", printable(t.Login), path)
	return 0, nil
}

// saveDeviceLogin saves a device-flow login under the renewal lock, first
// re-reading appPath so a concurrent switch to token mode or another owner
// cannot be overwritten.
func saveDeviceLogin(ctx context.Context, appPath string, a githubauth.App, path string, t githubauth.Tokens) error {
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: path}}
	release, err := src.Lock(ctx)
	if err != nil {
		return fmt.Errorf("logged in, but couldn't save the login: %w", err)
	}
	defer release()
	cur, curErr := app.Load(appPath)
	if cur.AuthMode != app.AuthApp && cur.AuthMode != app.AuthToken {
		return fmt.Errorf("logged in, but couldn't verify the App config: %w", curErr)
	}
	if cur.IsTokenAuth() {
		return errors.New("the App config switched to token mode while the login waited, so it wasn't saved")
	}
	if cur.Owner != "" {
		if !ghname.IsLogin(cur.Owner) || len(secretscan.Found(cur.Owner)) > 0 {
			return errors.New("logged in, but the App config's owner isn't a GitHub login")
		}
		if !strings.EqualFold(t.Login, cur.Owner) {
			return fmt.Errorf("that was %s's login, and the orchestrator acts only as the App config's owner, %s, so it wasn't saved; the login there is as it was", t.Login, cur.Owner)
		}
	}
	if err := src.Store.Save(t); err != nil {
		return fmt.Errorf("logged in, but couldn't save the login: %w", err)
	}
	return nil
}

// saveToken checks a personal access token with GitHub and, when it is the
// owner's, saves it as the login at path under the renewal lock, first
// re-reading appPath so a concurrent switch to app mode or another owner isn't
// overwritten.
func saveToken(ctx context.Context, appPath string, a githubauth.App, owner, path, raw string) (githubauth.Tokens, error) {
	t, err := verifyOwnerToken(ctx, a, owner, raw)
	if err != nil {
		return githubauth.Tokens{}, err
	}
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: path}}
	release, err := src.Lock(ctx)
	if err != nil {
		return githubauth.Tokens{}, fmt.Errorf("verified the token, but couldn't save the login: %w", err)
	}
	defer release()
	cur, curErr := app.Load(appPath)
	if cur.AuthMode != app.AuthApp && cur.AuthMode != app.AuthToken {
		return githubauth.Tokens{}, fmt.Errorf("verified the token, but couldn't verify the App config: %w", curErr)
	}
	if !cur.IsTokenAuth() {
		return githubauth.Tokens{}, errors.New("the App config switched to app mode while verifying the token, so it wasn't saved")
	}
	if curErr != nil {
		return githubauth.Tokens{}, fmt.Errorf("verified the token, but couldn't verify the App config: %w", curErr)
	}
	if !strings.EqualFold(t.Login, cur.Owner) {
		return githubauth.Tokens{}, fmt.Errorf("that token belongs to %s, and the orchestrator acts only as the owner, %s", t.Login, cur.Owner)
	}
	prev, readErr := snapshotLogin(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return githubauth.Tokens{}, fmt.Errorf("couldn't read the previous login: %w", readErr)
	}
	cachePath := app.RepoCachePathFor(path)
	prevCache, cacheReadErr := snapshotLogin(cachePath)
	if cacheReadErr != nil && !errors.Is(cacheReadErr, os.ErrNotExist) {
		return githubauth.Tokens{}, fmt.Errorf("couldn't read the cached repositories: %w", cacheReadErr)
	}
	if err := saveTokenLocked(src.Store, path, t); err != nil {
		if rerr := errors.Join(restoreLoginBytes(path, prev, readErr), restoreLoginBytes(cachePath, prevCache, cacheReadErr)); rerr != nil {
			return githubauth.Tokens{}, fmt.Errorf("couldn't restore the previous login (%v): %w", rerr, err)
		}
		return githubauth.Tokens{}, err
	}
	return t, nil
}

func verifyOwnerToken(ctx context.Context, a githubauth.App, owner, raw string) (githubauth.Tokens, error) {
	if owner != "" && (!ghname.IsLogin(owner) || len(secretscan.Found(owner)) > 0) {
		return githubauth.Tokens{}, errors.New("owner isn't a GitHub login")
	}
	t, err := a.VerifyToken(ctx, raw)
	if err != nil {
		return githubauth.Tokens{}, err
	}
	if owner != "" && !strings.EqualFold(t.Login, owner) {
		return githubauth.Tokens{}, fmt.Errorf("that token belongs to %s, and the orchestrator acts only as the owner, %s", t.Login, owner)
	}
	return t, nil
}

func snapshotLogin(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	return os.ReadFile(path)
}

func restoreLoginBytes(path string, prev []byte, readErr error) error {
	switch {
	case readErr == nil:
		return writePrivate(path, string(prev))
	case errors.Is(readErr, os.ErrNotExist):
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	default:
		return readErr
	}
}

func saveTokenLocked(loginStore githubauth.Store, path string, t githubauth.Tokens) error {
	if err := loginStore.Save(t); err != nil {
		return fmt.Errorf("verified the token, but couldn't save the login: %w", err)
	}
	// A new token can reach other repositories than the one before it.
	if err := (app.RepoCache{Path: app.RepoCachePathFor(path)}).Clear(); err != nil {
		return fmt.Errorf("saved the token, but couldn't drop the old token's repositories: %w", err)
	}
	return nil
}

// logoutCmd forgets the login here. Revoking it on GitHub takes the
// person, since only the App's secret could do it otherwise.
func logoutCmd(args []string) (int, error) {
	fs, e := newFlags("logout")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	configured := ""
	if e.loginPath == "" {
		var err error
		if configured, err = app.LoginFile(e.appPath); err != nil {
			return 1, fmt.Errorf("can't find the login to forget, so name it with --github-login: %w", err)
		}
	}
	path := e.loginFile(configured)
	loginStore := githubauth.Store{Path: path}
	lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	release, lockErr := (githubauth.Source{Store: loginStore}).Lock(lockCtx)
	cancel()
	if lockErr != nil {
		return 1, fmt.Errorf("couldn't lock the login while a renewal is running; try logout again in a moment: %w", lockErr)
	}
	defer release()
	if err := loginStore.Remove(); err != nil {
		return 1, err
	}
	_ = (app.RepoCache{Path: app.RepoCachePathFor(path)}).Clear()
	if ac, err := e.appConfig(); err == nil && ac.IsTokenAuth() {
		fmt.Println("Logged out here. The personal access token stays active on GitHub until you revoke it: https://github.com/settings/personal-access-tokens")
		return 0, nil
	}
	fmt.Println("Logged out here. The App stays authorized on GitHub until you revoke it: https://github.com/settings/apps/authorizations")
	return 0, nil
}

// whoamiCmd says whose the GitHub login is, renewing it first if it's due.
func whoamiCmd(args []string) (int, error) {
	fs, e := newFlags("whoami")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	a, configured, err := app.LoginApp(e.appPath)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: e.loginFile(configured)}}
	if saved, lerr := src.Store.Load(); lerr == nil {
		if ac, aerr := app.Load(e.appPath); aerr == nil {
			if ac.IsTokenAuth() && !githubauth.IsFineGrainedToken(saved.Access) {
				return 1, errors.New("token mode requires a fine-grained personal access token (github_pat_...): run agy-orchestrator login --token")
			}
			if !ac.IsTokenAuth() && githubauth.IsFineGrainedToken(saved.Access) {
				return 1, errors.New("app mode requires a login through the App, not a personal access token: run agy-orchestrator login")
			}
		}
	}
	login, err := src.Who(ctx)
	if err != nil {
		return 1, err
	}
	t, err := src.Store.Load()
	if err != nil {
		return 1, err
	}
	renews, lasts := "doesn't expire", "doesn't expire"
	if !t.AccessExpires.IsZero() {
		renews = "renews by " + t.AccessExpires.Local().Format("2006-01-02 15:04")
	}
	if !t.RefreshExpires.IsZero() {
		lasts = "lasts until " + t.RefreshExpires.Local().Format("2006-01-02")
	}
	fmt.Printf("Logged in to GitHub as %s. The token %s; the login %s.\n", printable(login), renews, lasts)
	return 0, nil
}
