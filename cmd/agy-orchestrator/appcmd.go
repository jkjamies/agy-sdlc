package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/githubapp"
)

const appUsage = "usage: agy-orchestrator app set [--client-id ID] [--owner LOGIN] [--commit-author bot|owner]"

// appCmd changes the App config.
func appCmd(args []string) (int, error) {
	if len(args) == 0 || args[0] != "set" {
		return 1, errors.New(appUsage)
	}
	fs, e := newFlags("app set")
	clientID := fs.String("client-id", "", "the GitHub App's client ID, on its settings page")
	owner := fs.String("owner", "", "your GitHub login")
	author := fs.String("commit-author", "", "whom the agent's commits name as their author: bot, the App's, or owner, yours")
	if err := fs.Parse(args[1:]); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(appUsage)
	}
	var s appSettings
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "client-id":
			s.ClientID = clientID
		case "owner":
			s.Owner = owner
		case "commit-author":
			s.CommitAuthor = author
		}
	})
	if s == (appSettings{}) {
		return 1, errors.New("give at least one of --client-id, --owner and --commit-author; " + appUsage)
	}
	said, err := e.setApp(s)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// appSettings are the App config's settings setup changes, each kept as it
// is when nil.
type appSettings struct {
	ClientID, Owner, CommitAuthor *string
}

// checkClientID refuses what can't be a client ID.
func checkClientID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsAny(id, " \"\\/") {
		return fmt.Errorf("%q isn't a client ID: it is on the App's settings page, such as Iv23li...", id)
	}
	return nil
}

// setApp changes the App config's settings in s, keeping the rest, or
// writes the first App config when there is none and s has a client ID and
// an owner. It says what changed, and when the login must be made again.
func (e *env) setApp(s appSettings) (string, error) {
	if s.ClientID != nil {
		if err := checkClientID(*s.ClientID); err != nil {
			return "", err
		}
	}
	if s.Owner != nil && !githubapp.IsLogin(*s.Owner) {
		return "", fmt.Errorf("%q isn't a GitHub login: give the username your GitHub profile shows, without an @, such as octocat, or octocat_acme for an enterprise's managed user", *s.Owner)
	}
	if s.CommitAuthor != nil && *s.CommitAuthor != "bot" && *s.CommitAuthor != "owner" {
		return "", fmt.Errorf("the commit author %q must be bot, the App's, or owner, yours", *s.CommitAuthor)
	}
	f, err := e.file("app", "")
	if err != nil {
		return "", err
	}
	var before app.Config
	var b []byte
	err = f.Update(func(o *object, exists bool) error {
		if !exists && (s.ClientID == nil || s.Owner == nil) {
			return fmt.Errorf("there is no App config at %s: give --client-id, the App's client ID, and --owner, your GitHub login", f.Path)
		}
		if exists {
			old, err := o.JSON()
			if err != nil {
				return err
			}
			before, _ = app.Parse(old, f.Path)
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
		if !exists {
			if err := o.Set("review_bots", []string{"coderabbitai[bot]"}); err != nil {
				return err
			}
		}
		var err error
		b, err = o.JSON()
		return err
	})
	if err != nil {
		return "", err
	}
	after, _ := app.Parse(b, f.Path)
	said := "Saved the App config, " + f.Path + "."
	if before.ClientID != "" && (!strings.EqualFold(before.Owner, after.Owner) || before.ClientID != after.ClientID) {
		said += " Log in again, as " + after.Owner + ": a login is for the App and the owner it was made with."
	}
	return said, nil
}
