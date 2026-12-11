package main

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const appUsage = "usage: agy-orchestrator app set [--max-rounds N] [--cap-label LABEL] [--review-bot BOT]..."

// appCmd changes the shared GitHub defaults in github-app.json.
func appCmd(args []string) (int, error) {
	if len(args) == 0 || args[0] != "set" {
		return 1, errors.New(appUsage)
	}
	fs, e := newFlags("app set")
	maxRounds := fs.Int("max-rounds", 0, fmt.Sprintf("default autonomous pull request fix rounds before handing off (%d..%d; default %d)", app.MinMaxRounds, app.MaxMaxRounds, app.DefaultMaxRounds))
	capLabel := fs.String("cap-label", "", "default pull request handoff label (default needs-human)")
	var reviewBots wordList
	fs.Var(&reviewBots, "review-bot", "default bot reviewer whose threads count (repeatable; replaces the list)")
	if err := fs.Parse(args[1:]); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(appUsage)
	}
	var s defaultsSettings
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "max-rounds":
			s.MaxRounds = maxRounds
		case "cap-label":
			s.CapLabel = capLabel
		case "review-bot":
			bots := slices.Clone([]string(reviewBots))
			s.ReviewBots = &bots
		}
	})
	if s.empty() {
		return 1, errors.New("give at least one of --max-rounds, --cap-label and --review-bot; " + appUsage)
	}
	said, err := e.setDefaults(s)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// defaultsSettings are the shared GitHub defaults changed in github-app.json.
type defaultsSettings struct {
	MaxRounds       *int
	ClearMaxRounds  bool
	CapLabel        *string
	ClearCapLabel   bool
	ReviewBots      *[]string
	ClearReviewBots bool
}

func (s defaultsSettings) empty() bool {
	return s.MaxRounds == nil && !s.ClearMaxRounds && s.CapLabel == nil && !s.ClearCapLabel && s.ReviewBots == nil && !s.ClearReviewBots
}

// checkClientID refuses what can't be a client ID.
func checkClientID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || strings.ContainsAny(id, " \"\\/") || githubauth.IsFineGrainedToken(id) || len(secretscan.Found(id)) > 0 {
		return errors.New("that isn't a client ID, which the App's settings page shows, starting Iv23li")
	}
	return nil
}

// setDefaults updates the shared GitHub defaults in github-app.json, keeping
// unchanged keys intact.
func (e *env) setDefaults(s defaultsSettings) (string, error) {
	if s.MaxRounds != nil && (*s.MaxRounds < app.MinMaxRounds || *s.MaxRounds > app.MaxMaxRounds) {
		return "", fmt.Errorf("max_rounds %d isn't between %d and %d", *s.MaxRounds, app.MinMaxRounds, app.MaxMaxRounds)
	}
	f, err := e.file("app", "")
	if err != nil {
		return "", err
	}
	err = f.Update(func(o *object, exists bool) error {
		if !exists && s.ReviewBots == nil {
			if err := o.Set("review_bots", []string{"coderabbitai[bot]"}); err != nil {
				return err
			}
		}
		if s.ClearMaxRounds {
			o.Delete("max_rounds")
		} else if s.MaxRounds != nil {
			if err := o.Set("max_rounds", *s.MaxRounds); err != nil {
				return err
			}
		}
		if s.ClearCapLabel {
			o.Delete("cap_label")
		} else if s.CapLabel != nil {
			if err := o.Set("cap_label", *s.CapLabel); err != nil {
				return err
			}
		}
		if s.ClearReviewBots {
			if err := o.Set("review_bots", []string{"coderabbitai[bot]"}); err != nil {
				return err
			}
		} else if s.ReviewBots != nil {
			if err := o.Set("review_bots", *s.ReviewBots); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return "Saved the GitHub defaults, " + f.Path + ".", nil
}
