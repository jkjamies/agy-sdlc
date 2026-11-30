package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

const hydratorUsage = "usage: agy-orchestrator hydrator status | hydrator set [--max-file-mb N] [--max-total-mb N] [--max-files N]"

type ticketJiraReader interface {
	HydrateData(ctx context.Context, key string) (tickets.JiraHydrateData, error)
	DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type ticketGitHubReader interface {
	HydrateData(ctx context.Context, key string) (tickets.GitHubHydrateData, error)
	DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

type jiraHydrateAdapter struct{ src ticketJiraReader }

func (a jiraHydrateAdapter) HydrateData(ctx context.Context, key string) (hydrator.JiraData, error) {
	d, err := a.src.HydrateData(ctx, key)
	if err != nil {
		return hydrator.JiraData{}, err
	}
	out := hydrator.JiraData{
		DescriptionLinks: toLinkRefs(d.DescriptionLinks),
		MediaIDs:         d.MediaIDs,
		Comments:         toHydratorRemarks(d.Comments),
		CommentLinks:     toLinkRefs(d.CommentLinks),
		Warnings:         d.Warnings,
	}
	for _, att := range d.Attachments {
		out.Attachments = append(out.Attachments, hydrator.JiraAttachment{
			ID: att.ID, Filename: att.Filename, MIME: att.MIME, Size: att.Size, ContentURL: att.ContentURL, Created: att.Created,
		})
	}
	if d.Parent != nil {
		p := toHydratorJiraLinked(*d.Parent)
		out.Parent = &p
	}
	for _, li := range d.LinkedIssues {
		out.LinkedIssues = append(out.LinkedIssues, toHydratorJiraLinked(li))
	}
	for _, rl := range d.RemoteLinks {
		out.RemoteLinks = append(out.RemoteLinks, hydrator.JiraRemoteLink{
			URL: rl.URL, Title: rl.Title, Relationship: rl.Relationship,
		})
	}
	return out, nil
}

func (a jiraHydrateAdapter) DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error) {
	return a.src.DownloadAttachment(ctx, contentURL, dst, maxBytes)
}

type githubHydrateAdapter struct{ src ticketGitHubReader }

func (a githubHydrateAdapter) HydrateData(ctx context.Context, key string) (hydrator.GitHubData, error) {
	d, err := a.src.HydrateData(ctx, key)
	if err != nil {
		return hydrator.GitHubData{}, err
	}
	out := hydrator.GitHubData{
		Comments:       toHydratorRemarks(d.Comments),
		ImageURLs:      d.ImageURLs,
		KnownImageURLs: d.KnownImageURLs,
		Warnings:       d.Warnings,
	}
	for _, li := range d.LinkedItems {
		out.LinkedItems = append(out.LinkedItems, hydrator.GitHubLinkedItem{
			Repo: li.Repo, Number: li.Number, IsPR: li.IsPR, Title: li.Title, State: li.State, URL: li.URL, Body: li.Body,
		})
	}
	return out, nil
}

func (a githubHydrateAdapter) DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	return a.src.DownloadImage(ctx, rawURL, dst, maxBytes)
}

func toHydratorRemarks(remarks []tickets.Remark) []hydrator.Remark {
	var out []hydrator.Remark
	for _, r := range remarks {
		out = append(out, hydrator.Remark{ByOwner: r.ByOwner, Body: r.Body, Created: r.Created})
	}
	return out
}

func toLinkRefs(links []tickets.ADFLink) []hydrator.LinkRef {
	var out []hydrator.LinkRef
	for _, l := range links {
		out = append(out, hydrator.LinkRef{Text: l.Text, URL: l.URL})
	}
	return out
}

func toHydratorJiraLinked(li tickets.JiraLinkedIssue) hydrator.JiraLinkedIssue {
	return hydrator.JiraLinkedIssue{
		Key: li.Key, Relation: li.Relation, Summary: li.Summary, Status: li.Status, URL: li.URL, Description: li.Description, Links: toLinkRefs(li.Links),
	}
}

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
		for {
			off, ok := src.(offSource)
			if !ok {
				break
			}
			src = off.Source
		}
		if src == nil {
			return nil, fmt.Errorf("ticket source %q is unavailable", rec.Source)
		}
		in := hydrator.Input{
			Ticket: hydrator.Ticket{
				RecordID: rec.ID,
				Source:   rec.Ticket.Source,
				Key:      rec.Ticket.Key,
				URL:      rec.Ticket.URL,
				Body:     rec.Ticket.Body,
			},
			ExtraTexts: extraTexts,
		}
		if js, ok := src.(ticketJiraReader); ok && rec.Ticket.Source == "jira" {
			in.Jira = jiraHydrateAdapter{src: js}
		} else if gs, ok := src.(ticketGitHubReader); ok && rec.Ticket.Source == "github" {
			in.GitHub = githubHydrateAdapter{src: gs}
		}
		b, err := (hydrator.Hydrator{
			Store:       ctxStore,
			Config:      cfgFn,
			Now:         time.Now,
			AgentMarker: publish.AgentMarker,
		}).Hydrate(ctx, in)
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
	fmt.Printf("max file mb: %d\n", lim.MaxFileBytes>>20)
	fmt.Printf("max total mb: %d\n", lim.MaxTotalBytes>>20)
	fmt.Printf("max files: %d\n", lim.MaxFiles)
	return 0, nil
}

func hydratorSetCmd(args []string) (int, error) {
	fs, e := newFlags("hydrator set")
	var (
		maxFileMB  int
		maxTotalMB int
		maxFiles   int
	)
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
		if strings.HasPrefix(f.Name, "max-") {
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
	return "Saved context hydrator limits; active from the next pass.", nil
}
