package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// loginCmd logs the owner in to GitHub for one configured account: through the
// App's device flow in app mode, or by reading a personal access token in token
// mode (or when --token is given). When 2+ accounts exist, --account is required.
func loginCmd(args []string) (int, error) {
	fs, e := newFlags("login")
	accountFlag := fs.String("account", "", "GitHub account ID to log in (required when 2+ accounts are configured)")
	tokenFlag := fs.Bool("token", false, "log in with a personal access token read from the terminal or standard input")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	accountID, acctPath, err := e.resolveTargetAccount(*accountFlag)
	if err != nil {
		return 1, err
	}
	a, configured, err := app.LoginAppFor(acctPath)
	switch {
	case err == nil:
	case !*tokenFlag:
		return 1, err
	case errors.Is(err, os.ErrNotExist):
		return 1, fmt.Errorf("no GitHub account %s at %s: run agy-orchestrator init --token --owner <your login> or agy-orchestrator account add %s --mode token --owner <your login> first", accountID, acctPath, accountID)
	case !errors.Is(err, app.ErrNoClientID):
		return 1, err
	}
	acct, loadErr := app.LoadAccount(acctPath)
	if acct.AuthMode != app.AuthApp && acct.AuthMode != app.AuthToken {
		return 1, loadErr
	}
	if *tokenFlag && !acct.IsTokenAuth() {
		return 1, fmt.Errorf("account %s is in app mode, which refuses a personal access token: run agy-orchestrator account set %s --mode token first", accountID, accountID)
	}
	if *tokenFlag || acct.IsTokenAuth() {
		if acct.Owner == "" {
			return 1, fmt.Errorf("account %s names no owner, so a token can't be checked as theirs: run agy-orchestrator account set %s --owner <your login> first", accountID, accountID)
		}
		if loadErr != nil {
			return 1, loadErr
		}
	} else {
		if err := checkClientID(a.ClientID); err != nil {
			return 1, fmt.Errorf("%s: %w", acctPath, err)
		}
		if acct.Owner != "" && (!ghname.IsLogin(acct.Owner) || len(secretscan.Found(acct.Owner)) > 0) {
			return 1, fmt.Errorf("%s: owner isn't a GitHub login", acctPath)
		}
	}
	ids, listErr := listAccountFiles(app.AccountsDir(e.appPath))
	if listErr != nil {
		return 1, listErr
	}
	if e.loginPath != "" && len(ids) > 1 {
		return 1, fmt.Errorf("--github-login applies only when one account is configured (%d accounts exist); set each account's login path with agy-orchestrator account set <id> --login PATH", len(ids))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := e.loginFile(configured, len(ids))
	if *tokenFlag || acct.IsTokenAuth() {
		raw, err := readToken(stdin, os.Stderr, "GitHub personal access token: ")
		if err != nil {
			return 1, fmt.Errorf("the token: %w", err)
		}
		t, err := e.saveToken(ctx, acctPath, a, acct.Owner, path, raw)
		if err != nil {
			return 1, err
		}
		syncCtx, cancel := context.WithTimeout(ctx, syncWait)
		if _, err := e.syncReposFor(syncCtx, accountID); err != nil && !errors.Is(err, githubauth.ErrLoginNeeded) {
			fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: repo sync: %v\n", printable(err.Error()))
		}
		cancel()
		fmt.Printf("Logged in account %s as %s with a personal access token. The login is in %s, readable only by you.\n", printable(accountID), printable(t.Login), path)
		return 0, nil
	}
	code, err := a.Start(ctx)
	if err != nil {
		return 1, err
	}
	fmt.Printf("To log in to GitHub as yourself (account %s), through the App:\n  1. Open %s\n  2. Enter %s\n\n"+
		"Enter only a code you started yourself, here: whoever gets you to enter theirs gets your access.\n"+
		"Waiting for you; the code expires at %s.\n",
		printable(accountID), printable(code.VerificationURI), printable(code.UserCode), code.Expires.Local().Format("15:04"))
	t, err := a.Wait(ctx, code)
	if err != nil {
		return 1, err
	}
	// Under the renewal lock, so a serve renewing the old login meanwhile
	// can't write it back over this one, and a switch to token mode while
	// the code waited isn't overwritten by an App token.
	if err := e.saveDeviceLogin(ctx, acctPath, a, path, t); err != nil {
		return 1, err
	}
	syncCtx, cancel := context.WithTimeout(ctx, syncWait)
	if _, err := e.syncReposFor(syncCtx, accountID); err != nil && !errors.Is(err, githubauth.ErrLoginNeeded) {
		fmt.Fprintf(os.Stderr, "agy-orchestrator: warning: repo sync: %v\n", printable(err.Error()))
	}
	cancel()
	fmt.Printf("Logged in account %s as %s. The login is in %s, readable only by you, and it renews itself.\n", printable(accountID), printable(t.Login), path)
	return 0, nil
}

// saveDeviceLogin saves a device-flow login under the renewal lock, first
// re-reading acctPath so a concurrent switch to token mode, another owner, or
// a different login path cannot be overwritten.
func (e *env) saveDeviceLogin(ctx context.Context, acctPath string, a githubauth.App, path string, t githubauth.Tokens) error {
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: path}}
	release, err := src.Lock(ctx)
	if err != nil {
		return fmt.Errorf("logged in, but couldn't save the login: %w", err)
	}
	defer release()
	cur, curErr := app.LoadAccount(acctPath)
	if cur.AuthMode != app.AuthApp && cur.AuthMode != app.AuthToken {
		return fmt.Errorf("logged in, but couldn't verify the account config: %w", curErr)
	}
	if cur.IsTokenAuth() {
		return errors.New("the account switched to token mode while the login waited, so it wasn't saved")
	}
	if cur.Owner != "" {
		if !ghname.IsLogin(cur.Owner) || len(secretscan.Found(cur.Owner)) > 0 {
			return errors.New("logged in, but the account's owner isn't a GitHub login")
		}
		if !strings.EqualFold(t.Login, cur.Owner) {
			return fmt.Errorf("that was %s's login, and account %s acts only as its owner, %s, so it wasn't saved; the login there is as it was", t.Login, cur.ID, cur.Owner)
		}
	}
	if curApp := cur.GitHubApp(); curApp.ClientID != a.ClientID || curApp.API != a.API || curApp.Web != a.Web {
		return errors.New("the account's GitHub App configuration changed while the login waited, so it wasn't saved; start the login again")
	}
	ids, listErr := listAccountFiles(app.AccountsDir(e.appPath))
	if listErr != nil {
		return fmt.Errorf("logged in, but couldn't verify configured accounts: %w", listErr)
	}
	wantPath := e.loginFile(cur.LoginPath(), len(ids))
	if filepath.Clean(wantPath) != filepath.Clean(path) {
		return errors.New("the account's login path changed while the login waited, so it wasn't saved; start the login again")
	}
	if err := src.Store.Save(t); err != nil {
		return fmt.Errorf("logged in, but couldn't save the login: %w", err)
	}
	return nil
}

// saveToken checks a personal access token with GitHub and, when it is the
// owner's, saves it as the login at path under the renewal lock, first
// re-reading acctPath so a concurrent switch to app mode, another owner,
// another API origin, or a different login path isn't overwritten.
func (e *env) saveToken(ctx context.Context, acctPath string, a githubauth.App, owner, path, raw string) (githubauth.Tokens, error) {
	return saveTokenWith(ctx, acctPath, a, owner, path, raw, func(cur app.Account) error {
		if curApp := cur.GitHubApp(); normalizedAPIOrigin(curApp.API) != normalizedAPIOrigin(a.API) {
			return errors.New("the account's API URL changed while verifying the token, so it wasn't saved; try again")
		}
		ids, listErr := listAccountFiles(app.AccountsDir(e.appPath))
		if listErr != nil {
			return fmt.Errorf("verified the token, but couldn't verify configured accounts: %w", listErr)
		}
		wantPath := e.loginFile(cur.LoginPath(), len(ids))
		if filepath.Clean(wantPath) != filepath.Clean(path) {
			return errors.New("the account's login path changed while verifying the token, so it wasn't saved; try again")
		}
		return nil
	})
}

// saveToken checks a personal access token with GitHub and, when it is the
// owner's, saves it as the login at path under the renewal lock, first
// re-reading acctPath so a concurrent switch to app mode or another owner isn't
// overwritten.
func saveToken(ctx context.Context, acctPath string, a githubauth.App, owner, path, raw string) (githubauth.Tokens, error) {
	return saveTokenWith(ctx, acctPath, a, owner, path, raw, nil)
}

func saveTokenWith(ctx context.Context, acctPath string, a githubauth.App, owner, path, raw string, checkDest func(app.Account) error) (githubauth.Tokens, error) {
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
	cur, curErr := app.LoadAccount(acctPath)
	if cur.AuthMode != app.AuthApp && cur.AuthMode != app.AuthToken {
		return githubauth.Tokens{}, fmt.Errorf("verified the token, but couldn't verify the account config: %w", curErr)
	}
	if !cur.IsTokenAuth() {
		return githubauth.Tokens{}, errors.New("the account switched to app mode while verifying the token, so it wasn't saved")
	}
	if curErr != nil {
		return githubauth.Tokens{}, fmt.Errorf("verified the token, but couldn't verify the account config: %w", curErr)
	}
	if !strings.EqualFold(t.Login, cur.Owner) {
		return githubauth.Tokens{}, fmt.Errorf("that token belongs to %s, and account %s acts only as its owner, %s", t.Login, cur.ID, cur.Owner)
	}
	if checkDest != nil {
		if err := checkDest(cur); err != nil {
			return githubauth.Tokens{}, err
		}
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

// logoutCmd forgets an account's login here. Revoking it on GitHub takes the
// person, since only the App's secret could do it otherwise.
func logoutCmd(args []string) (int, error) {
	fs, e := newFlags("logout")
	accountFlag := fs.String("account", "", "GitHub account ID to log out (required when 2+ accounts are configured)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	said, err := e.logoutAccount(*accountFlag)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func (e *env) logoutAccount(accountFlag string) (string, error) {
	var acctPath string
	configured := ""
	if e.loginPath == "" {
		_, ap, err := e.resolveTargetAccount(accountFlag)
		if err != nil {
			return "", err
		}
		acctPath = ap
		if configured, err = app.LoginFileFor(acctPath); err != nil {
			return "", fmt.Errorf("can't find the login to forget, so name it with --github-login: %w", err)
		}
	} else if accountFlag != "" {
		if !app.ValidAccountID(accountFlag) {
			return "", errInvalidAccountID
		}
		ids, listErr := listAccountFiles(app.AccountsDir(e.appPath))
		if listErr != nil {
			return "", listErr
		}
		if len(ids) > 1 {
			return "", fmt.Errorf("--github-login applies only when one account is configured (%d accounts exist); omit --github-login with --account", len(ids))
		}
		acctPath = app.AccountPath(e.appPath, accountFlag)
	}
	return e.forgetLogin(e.loginFile(configured, 1), acctPath)
}

func (e *env) forgetLogin(path, acctPath string) (string, error) {
	loginStore := githubauth.Store{Path: path}
	lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	release, lockErr := (githubauth.Source{Store: loginStore}).Lock(lockCtx)
	cancel()
	if lockErr != nil {
		return "", fmt.Errorf("couldn't lock the login while a renewal is running; try logout again in a moment: %w", lockErr)
	}
	defer release()
	if err := loginStore.Remove(); err != nil {
		return "", err
	}
	if err := (app.RepoCache{Path: app.RepoCachePathFor(path)}).Clear(); err != nil {
		return "", fmt.Errorf("removed the saved login, but couldn't remove the cached repositories; log out again to retry cleanup: %w", err)
	}
	if acctPath != "" {
		if acct, err := app.LoadAccount(acctPath); err == nil && acct.IsTokenAuth() {
			return "Logged out here. The personal access token stays active on GitHub until you revoke it: https://github.com/settings/personal-access-tokens", nil
		}
	}
	return "Logged out here. The App stays authorized on GitHub until you revoke it: https://github.com/settings/apps/authorizations", nil
}

// whoamiCmd says whose the GitHub login is for one account, renewing it first
// if it's due.
func whoamiCmd(args []string) (int, error) {
	fs, e := newFlags("whoami")
	accountFlag := fs.String("account", "", "GitHub account ID to inspect (required when 2+ accounts are configured)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	accountID, acctPath, err := e.resolveTargetAccount(*accountFlag)
	if err != nil {
		return 1, err
	}
	a, configured, err := app.LoginAppFor(acctPath)
	if err != nil {
		return 1, err
	}
	ids, listErr := listAccountFiles(app.AccountsDir(e.appPath))
	if listErr != nil {
		return 1, listErr
	}
	if e.loginPath != "" && len(ids) > 1 {
		return 1, fmt.Errorf("--github-login applies only when one account is configured (%d accounts exist); set each account's login path with agy-orchestrator account set <id> --login PATH", len(ids))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	src := githubauth.Source{App: a, Store: githubauth.Store{Path: e.loginFile(configured, len(ids))}}
	if saved, lerr := src.Store.Load(); lerr == nil {
		if acct, aerr := app.LoadAccount(acctPath); aerr == nil {
			if acct.IsTokenAuth() && !githubauth.IsFineGrainedToken(saved.Access) {
				return 1, fmt.Errorf("token mode requires a fine-grained personal access token (github_pat_...): run agy-orchestrator login --account %s --token", accountID)
			}
			if !acct.IsTokenAuth() && githubauth.IsFineGrainedToken(saved.Access) {
				return 1, fmt.Errorf("app mode requires a login through the App, not a personal access token: run agy-orchestrator login --account %s", accountID)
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
	fmt.Printf("Account %s: logged in to GitHub as %s. The token %s; the login %s.\n", printable(accountID), printable(login), renews, lasts)
	return 0, nil
}
