package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

const hydratorUsage = "usage: agy-orchestrator hydrator status | hydrator set [--native on|off] [--jira-comments on|off] [--jira-links on|off] [--jira-attachments on|off] [--github-comments on|off] [--github-links on|off] [--github-images on|off] [--max-file-mb N] [--max-total-mb N] [--max-files N]"

func liveHydrator(path string, c config, ctxStore hydrator.Store) func(context.Context, store.Record, []tickets.Source, ...string) (*ctxbundle.Bundle, error) {
	cfgFn := func() (ctxbundle.Config, error) {
		edits.Lock()
		defer edits.Unlock()
		if fresh, err := loadConfig(path); err == nil {
			c = fresh
		}
		return c.hydratorConfig(), nil
	}
	return func(ctx context.Context, rec store.Record, sources []tickets.Source, extraTexts ...string) (*ctxbundle.Bundle, error) {
		src := findTicketSource(sources, rec.Source)
		if src == nil {
			return nil, fmt.Errorf("ticket source %q is unavailable", rec.Source)
		}
		b, err := (hydrator.Hydrator{Store: ctxStore, Config: cfgFn, Now: time.Now}).Hydrate(ctx, rec, src, extraTexts...)
		if b.Empty() {
			return nil, err
		}
		return &b, err
	}
}

func loadCachedContext(ctxStore hydrator.Store) func(string) (*ctxbundle.Bundle, error) {
	return func(recordID string) (*ctxbundle.Bundle, error) {
		b, ok, err := ctxStore.Load(recordID)
		if err != nil || !ok || b.Empty() {
			return nil, err
		}
		return &b, nil
	}
}

func findTicketSource(sources []tickets.Source, name string) tickets.Source {
	for _, s := range sources {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

func hydratorCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	switch args[0] {
	case "status":
		return hydratorStatusCmd(args[1:])
	case "set":
		return hydratorSetCmd(args[1:])
	default:
		return 1, errors.New(hydratorUsage)
	}
}

func hydratorStatusCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator status")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	hc := c.hydratorConfig()
	lim := hc.EffectiveLimits()
	fmt.Printf("native: %s\n", onOff(hc.NativeEnabled()))
	fmt.Printf("jira comments: %s\n", onOff(hc.JiraCommentsEnabled()))
	fmt.Printf("jira links: %s\n", onOff(hc.JiraLinksEnabled()))
	fmt.Printf("jira attachments: %s\n", onOff(hc.JiraAttachmentsEnabled()))
	fmt.Printf("github comments: %s\n", onOff(hc.GitHubCommentsEnabled()))
	fmt.Printf("github links: %s\n", onOff(hc.GitHubLinksEnabled()))
	fmt.Printf("github images: %s\n", onOff(hc.GitHubImagesEnabled()))
	fmt.Printf("max file mb: %d\n", lim.MaxFileBytes>>20)
	fmt.Printf("max total mb: %d\n", lim.MaxTotalBytes>>20)
	fmt.Printf("max files: %d\n", lim.MaxFiles)
	return 0, nil
}

func hydratorSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator set")
	var (
		nativeOpt         string
		jiraCommentsOpt   string
		jiraLinksOpt      string
		jiraAttachments   string
		githubCommentsOpt string
		githubLinksOpt    string
		githubImagesOpt   string
		maxFileMB         int
		maxTotalMB        int
		maxFiles          int
	)
	fs.StringVar(&nativeOpt, "native", "", "turn Layer 1 native hydration on or off (on|off)")
	fs.StringVar(&jiraCommentsOpt, "jira-comments", "", "hydrate Jira pre-pickup comments (on|off)")
	fs.StringVar(&jiraLinksOpt, "jira-links", "", "hydrate Jira parent, linked issues, and remote links (on|off)")
	fs.StringVar(&jiraAttachments, "jira-attachments", "", "download and stage Jira attachments (on|off)")
	fs.StringVar(&githubCommentsOpt, "github-comments", "", "hydrate GitHub pre-pickup comments (on|off)")
	fs.StringVar(&githubLinksOpt, "github-links", "", "hydrate GitHub linked same-org issues and PRs (on|off)")
	fs.StringVar(&githubImagesOpt, "github-images", "", "download and stage embedded GitHub images (on|off)")
	fs.IntVar(&maxFileMB, "max-file-mb", 0, "per-attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxTotalMB, "max-total-mb", 0, "per-record total attachment size limit in MiB (0 resets default)")
	fs.IntVar(&maxFiles, "max-files", 0, "maximum attachments per record (0 resets default)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(hydratorUsage)
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "native" || strings.HasPrefix(f.Name, "jira-") || strings.HasPrefix(f.Name, "github-") || strings.HasPrefix(f.Name, "max-") {
			setFlags[f.Name] = true
		}
	})
	if len(setFlags) == 0 {
		return 1, errors.New(hydratorUsage)
	}
	cur, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	hc := cur.hydratorConfig()
	if setFlags["native"] {
		v, err := parseOnOff("native", nativeOpt)
		if err != nil {
			return 1, err
		}
		hc.Native.Off = !v
	}
	if err := applyBoolFlag(setFlags["jira-comments"], "jira-comments", jiraCommentsOpt, &hc.Native.JiraComments); err != nil {
		return 1, err
	}
	if err := applyBoolFlag(setFlags["jira-links"], "jira-links", jiraLinksOpt, &hc.Native.JiraLinks); err != nil {
		return 1, err
	}
	if err := applyBoolFlag(setFlags["jira-attachments"], "jira-attachments", jiraAttachments, &hc.Native.JiraAttachments); err != nil {
		return 1, err
	}
	if err := applyBoolFlag(setFlags["github-comments"], "github-comments", githubCommentsOpt, &hc.Native.GitHubComments); err != nil {
		return 1, err
	}
	if err := applyBoolFlag(setFlags["github-links"], "github-links", githubLinksOpt, &hc.Native.GitHubLinks); err != nil {
		return 1, err
	}
	if err := applyBoolFlag(setFlags["github-images"], "github-images", githubImagesOpt, &hc.Native.GitHubImages); err != nil {
		return 1, err
	}
	if setFlags["max-file-mb"] {
		hc.Limits.MaxFileMB = maxFileMB
	}
	if setFlags["max-total-mb"] {
		hc.Limits.MaxTotalMB = maxTotalMB
	}
	if setFlags["max-files"] {
		hc.Limits.MaxFiles = maxFiles
	}
	said, err := e.saveHydrator(hc)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

func (e *env) saveHydrator(cfg ctxbundle.Config) (string, error) {
	normalizeHydratorConfig(&cfg)
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		if cfg.IsDefault() {
			delete(m, "hydrator")
			return nil
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		m["hydrator"] = b
		return nil
	}, nil)
	if err != nil {
		return "", err
	}
	if cfg.Native.Off {
		return "Layer 1 context hydration turned off from the next pass.", nil
	}
	return "Saved Layer 1 context hydrator settings; active from the next pass.", nil
}

func normalizeHydratorConfig(cfg *ctxbundle.Config) {
	for _, ptr := range []**bool{
		&cfg.Native.JiraComments,
		&cfg.Native.JiraLinks,
		&cfg.Native.JiraAttachments,
		&cfg.Native.GitHubComments,
		&cfg.Native.GitHubLinks,
		&cfg.Native.GitHubImages,
	} {
		if *ptr != nil && **ptr {
			*ptr = nil
		}
	}
}

func applyBoolFlag(set bool, name, raw string, dst **bool) error {
	if !set {
		return nil
	}
	v, err := parseOnOff(name, raw)
	if err != nil {
		return err
	}
	if v {
		*dst = nil
		return nil
	}
	f := false
	*dst = &f
	return nil
}

func parseOnOff(name, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "true", "1", "yes":
		return true, nil
	case "off", "false", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("--%s must be on or off", name)
	}
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}
