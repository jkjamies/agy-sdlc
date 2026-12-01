package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/ghname"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const appUsage = "usage: agy-orchestrator app set [--mode app|token] [--client-id ID] [--owner LOGIN] [--commit-author bot|owner] [--max-rounds N]"

// appCmd changes the App config.
func appCmd(args []string) (int, error) {
	if len(args) == 0 || args[0] != "set" {
		return 1, errors.New(appUsage)
	}
	fs, e := newFlags("app set")
	mode := fs.String("mode", "", "how you authenticate to GitHub: app, through a GitHub App, or token, with a personal access token")
	clientID := fs.String("client-id", "", "the GitHub App's client ID, on its settings page")
	owner := fs.String("owner", "", "your GitHub login")
	author := fs.String("commit-author", "", "whom the agent's commits name as their author: bot, the App's, or owner, yours")
	maxRounds := fs.Int("max-rounds", 0, fmt.Sprintf("autonomous pull request fix rounds since your last review before handing off (%d..%d; default %d)", app.MinMaxRounds, app.MaxMaxRounds, app.DefaultMaxRounds))
	if err := fs.Parse(args[1:]); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(appUsage)
	}
	var s appSettings
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "mode":
			s.AuthMode = mode
		case "client-id":
			s.ClientID = clientID
		case "owner":
			s.Owner = owner
		case "commit-author":
			s.CommitAuthor = author
		case "max-rounds":
			s.MaxRounds = maxRounds
		}
	})
	if s.empty() {
		return 1, errors.New("give at least one of --mode, --client-id, --owner, --commit-author and --max-rounds; " + appUsage)
	}
	said, err := e.setApp(s)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// appSettings are the App config's settings setup changes, each kept as it
// is when nil. Before, when set, runs once the resulting config passes
// validation and before it is written.
type appSettings struct {
	AuthMode, ClientID, Owner, CommitAuthor *string
	MaxRounds                               *int
	ClearMaxRounds                          bool
	Before                                  func(app.Config) error
}

// empty reports whether s changes no setting.
func (s appSettings) empty() bool {
	return s.AuthMode == nil && s.ClientID == nil && s.Owner == nil && s.CommitAuthor == nil && s.MaxRounds == nil && !s.ClearMaxRounds
}

// checkClientID refuses what can't be a client ID.
func checkClientID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsAny(id, " \"\\/") || githubauth.IsFineGrainedToken(id) || len(secretscan.Found(id)) > 0 {
		return errors.New("that isn't a client ID, which the App's settings page shows, starting Iv23li")
	}
	return nil
}

// setApp changes the App config's settings in s, keeping the rest, or
// writes the first App config when there is none and s has a client ID and
// an owner. It says what changed, and when the login must be made again.
func (e *env) setApp(s appSettings) (string, error) {
	if s.AuthMode != nil && *s.AuthMode != app.AuthApp && *s.AuthMode != app.AuthToken {
		return "", errors.New("the auth mode must be app, through a GitHub App, or token, with a personal access token")
	}
	if s.ClientID != nil {
		if err := checkClientID(*s.ClientID); err != nil {
			return "", err
		}
	}
	if s.Owner != nil && (!ghname.IsLogin(*s.Owner) || len(secretscan.Found(*s.Owner)) > 0) {
		return "", errors.New("the owner isn't a GitHub login: give the username your GitHub profile shows, without an @, such as octocat, or octocat_acme for an enterprise's managed user")
	}
	if s.CommitAuthor != nil && *s.CommitAuthor != "bot" && *s.CommitAuthor != "owner" {
		return "", errors.New("the commit author must be bot, the App's, or owner, yours")
	}
	if s.MaxRounds != nil && (*s.MaxRounds < app.MinMaxRounds || *s.MaxRounds > app.MaxMaxRounds) {
		return "", fmt.Errorf("max_rounds %d isn't between %d and %d", *s.MaxRounds, app.MinMaxRounds, app.MaxMaxRounds)
	}
	f, err := e.file("app", "")
	if err != nil {
		return "", err
	}
	var before app.Config
	var b []byte
	var releaseLogin func()
	var restoreLogin func() error
	defer func() {
		if releaseLogin != nil {
			releaseLogin()
		}
	}()
	err = f.Update(func(o *object, exists bool) error {
		if !exists {
			isTok := s.AuthMode != nil && *s.AuthMode == app.AuthToken
			if isTok && s.Owner == nil {
				return fmt.Errorf("there is no App config at %s: give --owner, your GitHub login, for token mode", f.Path)
			}
			if s.Owner == nil || (!isTok && s.ClientID == nil) {
				return fmt.Errorf("there is no App config at %s: give --client-id, the App's client ID, and --owner, your GitHub login", f.Path)
			}
		}
		if exists {
			old, err := o.JSON()
			if err != nil {
				return err
			}
			before, _ = app.Parse(old, f.Path)
		}
		if s.AuthMode != nil {
			if *s.AuthMode == app.AuthApp {
				o.Delete("auth_mode")
			} else if err := o.Set("auth_mode", *s.AuthMode); err != nil {
				return err
			}
		}
		for _, kv := range []struct {
			key string
			v   *string
		}{{"client_id", s.ClientID}, {"owner", s.Owner}, {"commit_author", s.CommitAuthor}} {
			if kv.v != nil {
				if err := o.Set(kv.key, *kv.v); err != nil {
					return err
				}
			}
		}
		if s.ClearMaxRounds {
			o.Delete("max_rounds")
		} else if s.MaxRounds != nil {
			if err := o.Set("max_rounds", *s.MaxRounds); err != nil {
				return err
			}
		}
		if !exists {
			if err := o.Set("review_bots", []string{"coderabbitai[bot]"}); err != nil {
				return err
			}
		}
		var err error
		b, err = o.JSON()
		if err != nil {
			return err
		}
		if found := secretscan.Found(string(b)); len(found) > 0 {
			return fmt.Errorf("it holds what looks like a credential (%s): keep it in a file of its own, which the config names", strings.Join(found, ", "))
		}
		after, err := app.Parse(b, f.Path)
		if err != nil {
			return err
		}
		if s.Before != nil {
			return s.Before(after)
		}
		if exists && before.AuthMode != after.AuthMode {
			path := e.loginFile(after.LoginPath())
			cachePath := app.RepoCachePathFor(path)
			loginStore := githubauth.Store{Path: path}
			lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			release, lockErr := (githubauth.Source{Store: loginStore}).Lock(lockCtx)
			cancel()
			if lockErr != nil {
				return fmt.Errorf("couldn't lock the login while a renewal is running: %w", lockErr)
			}
			prevLogin, prevLoginErr := snapshotLogin(path)
			if prevLoginErr != nil && !errors.Is(prevLoginErr, os.ErrNotExist) {
				release()
				return fmt.Errorf("couldn't read the previous login: %w", prevLoginErr)
			}
			prevCache, prevCacheErr := snapshotLogin(cachePath)
			if prevCacheErr != nil && !errors.Is(prevCacheErr, os.ErrNotExist) {
				release()
				return fmt.Errorf("couldn't read the cached repositories: %w", prevCacheErr)
			}
			if err := loginStore.Remove(); err != nil {
				release()
				return fmt.Errorf("couldn't clear the previous login: %w", err)
			}
			if err := (app.RepoCache{Path: cachePath}).Clear(); err != nil {
				_ = restoreLoginBytes(path, prevLogin, prevLoginErr)
				release()
				return fmt.Errorf("couldn't clear the cached repositories: %w", err)
			}
			releaseLogin = release
			restoreLogin = func() error {
				return errors.Join(
					restoreLoginBytes(path, prevLogin, prevLoginErr),
					restoreLoginBytes(cachePath, prevCache, prevCacheErr),
				)
			}
		}
		return nil
	})
	if err != nil {
		if restoreLogin != nil {
			if rerr := restoreLogin(); rerr != nil {
				return "", fmt.Errorf("couldn't restore the previous login (%v): %w", rerr, err)
			}
		}
		return "", err
	}
	after, _ := app.Parse(b, f.Path)
	said := "Saved the App config, " + f.Path + "."
	if before.Owner != "" && (!strings.EqualFold(before.Owner, after.Owner) || before.ClientID != after.ClientID || before.AuthMode != after.AuthMode) {
		said += " Log in again, as " + after.Owner + ": a login is for the App and the owner it was made with."
	}
	return said, nil
}
