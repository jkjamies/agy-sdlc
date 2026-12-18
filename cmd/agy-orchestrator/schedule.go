package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
)

const scheduleUsage = "usage: agy-orchestrator schedule list | schedule set --repo REPO --title TITLE --prompt PROMPT|--prompt-file FILE [--id ID] [--cadence once|1h|3h|6h|12h|daily|weekly] [--day DAY] [--at HH:MM] [--pr=true|false] | schedule on|off ID | schedule run ID | schedule remove ID"

// scheduleCmd lists, adds, updates, enables, pauses, runs, or removes
// scheduled prompts in orchestrator.json.
func scheduleCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(scheduleUsage)
	}
	switch args[0] {
	case "list":
		return scheduleListCmd(args[1:])
	case "set":
		return scheduleSetCmd(args[1:])
	case "on":
		return scheduleOnOffCmd(true, args[1:])
	case "off":
		return scheduleOnOffCmd(false, args[1:])
	case "run":
		return scheduleRunCmd(args[1:])
	case "remove":
		return scheduleRemoveCmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't a schedule command; %s", args[0], scheduleUsage)
}

func scheduleListCmd(args []string) (int, error) {
	fs, e := newFlags("schedule list")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(scheduleUsage)
	}
	list, err := e.schedules()
	if err != nil {
		return 1, err
	}
	if len(list) == 0 {
		fmt.Println("No scheduled prompts.")
		return 0, nil
	}
	for _, s := range list {
		state := "on"
		if s.Off {
			state = "off"
		}
		delivery := "pr"
		if !s.PR {
			delivery = "branch:" + orchestrator.ScheduleBranchFor(s.ID)
		}
		fmt.Printf("%s\t%s\t%s\t%s\t%s\t%s\n",
			printable(s.ID), printable(s.Repo), printable(s.When()), printable(delivery), state, printable(s.Title))
	}
	return 0, nil
}

func scheduleSetCmd(args []string) (int, error) {
	fs, e := newFlags("schedule set")
	id := fs.String("id", "", "schedule identifier; derived from --title when omitted")
	repo := fs.String("repo", "", "target repository name")
	title := fs.String("title", "", "commit and pull request title")
	prompt := fs.String("prompt", "", "the prompt for the agent")
	promptFile := fs.String("prompt-file", "", "read the prompt from this file")
	cadence := fs.String("cadence", orchestrator.CadenceDaily, "schedule cadence: once, 1h, 3h, 6h, 12h, daily, or weekly")
	day := fs.String("day", "", "day of week for weekly schedules: mon..sun")
	at := fs.String("at", "", "24-hour time HH:MM for daily and weekly schedules (default 09:00)")
	pr := fs.Bool("pr", true, "true opens a pull request; false pushes to agy/sched-<id> without a pull request")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(scheduleUsage)
	}
	if *prompt != "" && *promptFile != "" {
		return 1, errors.New("give --prompt or --prompt-file, not both")
	}
	body := *prompt
	if *promptFile != "" {
		b, err := os.ReadFile(*promptFile)
		if err != nil {
			return 1, fmt.Errorf("--prompt-file: %w", err)
		}
		body = strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	s := orchestrator.Schedule{
		ID:      strings.TrimSpace(*id),
		Repo:    strings.TrimSpace(*repo),
		Title:   strings.TrimSpace(*title),
		Prompt:  body,
		Cadence: strings.TrimSpace(*cadence),
		Day:     strings.TrimSpace(*day),
		At:      strings.TrimSpace(*at),
		PR:      *pr,
	}
	_, said, err := e.setSchedule(s)
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

func scheduleOnOffCmd(on bool, args []string) (int, error) {
	verb := "on"
	if !on {
		verb = "off"
	}
	pos, rest := leading(args)
	fs, e := newFlags("schedule " + verb)
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(scheduleUsage)
	}
	said, err := e.scheduleOn(strings.TrimSpace(pos[0]), on)
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

func scheduleRemoveCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("schedule remove")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(scheduleUsage)
	}
	said, err := e.removeSchedule(strings.TrimSpace(pos[0]))
	if err != nil {
		return 1, err
	}
	fmt.Println(printable(said))
	return 0, nil
}

func scheduleRunCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("schedule run")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(scheduleUsage)
	}
	id := strings.TrimSpace(pos[0])
	if !orchestrator.ValidScheduleID(id) {
		return 1, fmt.Errorf("no schedule %q", id)
	}
	return printAnswer(e.runSchedule(context.Background(), id))
}

func (e *env) schedules() ([]orchestrator.Schedule, error) {
	edits.Lock()
	defer edits.Unlock()
	c, err := loadConfig(e.orchPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c.Schedules, nil
}

func (e *env) disableSchedule(id string) error {
	_, err := e.scheduleOn(id, false)
	return err
}

func (e *env) setSchedule(s orchestrator.Schedule) (orchestrator.Schedule, string, error) {
	s.Normalize()
	if !repoconfig.ValidName(s.Repo) {
		return orchestrator.Schedule{}, "", fmt.Errorf("repo %q is not a valid repo name", s.Repo)
	}
	if _, err := e.loadRepo(s.Repo); err != nil {
		return orchestrator.Schedule{}, "", fmt.Errorf("repo %s: %w", s.Repo, err)
	}
	var saved orchestrator.Schedule
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []orchestrator.Schedule
		if raw, ok := m["schedules"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("schedules: %w", err)
			}
		}
		cand := s
		if cand.ID == "" {
			cand.ID = orchestrator.ScheduleSlug(cand.Title, list)
		}
		if err := cand.Validate(); err != nil {
			return err
		}
		replaced := false
		for i := range list {
			if list[i].ID == cand.ID {
				cand.Off = list[i].Off
				list[i] = cand
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, cand)
		}
		if err := orchestrator.ValidateSchedules(list); err != nil {
			return err
		}
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		m["schedules"] = b
		saved = cand
		return nil
	}, nil)
	if err != nil {
		return orchestrator.Schedule{}, "", err
	}
	mode := "opens a pull request"
	if !saved.PR {
		mode = "pushes to " + orchestrator.ScheduleBranchFor(saved.ID) + " without a pull request"
	}
	return saved, fmt.Sprintf("Saved schedule %s (%s on %s, %s).", saved.ID, saved.When(), saved.Repo, mode), nil
}

func (e *env) scheduleOn(id string, on bool) (string, error) {
	if !orchestrator.ValidScheduleID(id) {
		return "", fmt.Errorf("no schedule %q", id)
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []orchestrator.Schedule
		if raw, ok := m["schedules"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("schedules: %w", err)
			}
		}
		idx := -1
		for i := range list {
			if list[i].ID == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("no schedule %s", id)
		}
		list[idx].Off = !on
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		m["schedules"] = b
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	if on {
		return fmt.Sprintf("Schedule %s is on: the next pass evaluates it.", id), nil
	}
	return fmt.Sprintf("Schedule %s is off: its settings are kept.", id), nil
}

func (e *env) removeSchedule(id string) (string, error) {
	if !orchestrator.ValidScheduleID(id) {
		return "", fmt.Errorf("no schedule %q", id)
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		var list []orchestrator.Schedule
		if raw, ok := m["schedules"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("schedules: %w", err)
			}
		}
		out := make([]orchestrator.Schedule, 0, len(list))
		found := false
		for _, s := range list {
			if s.ID == id {
				found = true
				continue
			}
			out = append(out, s)
		}
		if !found {
			return fmt.Errorf("no schedule %s", id)
		}
		if len(out) == 0 {
			delete(m, "schedules")
			return nil
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		m["schedules"] = b
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Removed schedule %s.", id), nil
}

func (e *env) runSchedule(ctx context.Context, id string) (string, error) {
	if !orchestrator.ValidScheduleID(id) {
		return "", fmt.Errorf("no schedule %q", id)
	}
	dirs, err := e.dirs()
	if err != nil {
		return "", err
	}
	release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator")
	if errors.Is(err, lock.ErrBusy) {
		return e.ask(ctx, request{Kind: page.ActionScheduleRun, ID: id})
	}
	if err != nil {
		return "", err
	}
	defer release()
	repos := e.loadRepo
	o := &orchestrator.Orchestrator{
		Table:           store.Dir{Root: filepath.Join(dirs.Own, layout.TableDir)},
		Queue:           queue.Dir{Root: e.queueDir},
		Repos:           repos,
		RepoList:        e.repoConfigs,
		Schedules:       e.schedules,
		DisableSchedule: e.disableSchedule,
		AgentModel:      e.agentModel,
		VerifierConfig:  e.configVerifier,
		Now:             time.Now,
	}
	if c, err := loadConfig(e.orchPath); err == nil {
		o.Teams = teamsPoster(e.orchPath, c, e.jiraHTTP)
	}
	rec, err := o.RunSchedule(ctx, id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Queued %s for schedule %s (%s).", rec.ID, id, rec.Ticket.Repo), nil
}

// ScheduleSet saves a scheduled prompt from the setup page.
func (s *setup) ScheduleSet(f page.ScheduleForm) (string, error) {
	cadence := strings.ToLower(strings.TrimSpace(f.Cadence))
	if cadence == "" {
		cadence = orchestrator.CadenceDaily
	}
	day := strings.ToLower(strings.TrimSpace(f.Day))
	at := strings.TrimSpace(f.At)
	switch cadence {
	case orchestrator.CadenceOnce, orchestrator.Cadence1h, orchestrator.Cadence3h, orchestrator.Cadence6h, orchestrator.Cadence12h:
		day, at = "", ""
	case orchestrator.CadenceDaily:
		day = ""
	}
	_, said, err := s.e.setSchedule(orchestrator.Schedule{
		ID:      strings.TrimSpace(f.ID),
		Repo:    strings.TrimSpace(f.Repo),
		Title:   strings.TrimSpace(f.Title),
		Prompt:  f.Prompt,
		Cadence: cadence,
		Day:     day,
		At:      at,
		PR:      f.PR,
	})
	return said, err
}

// ScheduleOn turns a scheduled prompt on or off from the setup page.
func (s *setup) ScheduleOn(id string, on bool) (string, error) {
	return s.e.scheduleOn(id, on)
}

// ScheduleRemove removes a scheduled prompt from the setup page.
func (s *setup) ScheduleRemove(id string) (string, error) {
	return s.e.removeSchedule(id)
}

// ScheduleRun queues an immediate run of a scheduled prompt from the setup page.
func (s *setup) ScheduleRun(ctx context.Context, id string) (string, error) {
	if s.runSchedule != nil {
		return s.runSchedule(ctx, id)
	}
	return s.e.runSchedule(ctx, id)
}
