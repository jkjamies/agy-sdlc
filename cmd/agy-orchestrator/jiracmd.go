package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/page"
)

const jiraUsage = "usage: agy-orchestrator jira set|test [--site URL] [--email EMAIL] [--project KEY=REPO[,REPO]]... [--project KEY/COMPONENT=REPO]... [--cloud-id ID]"

// stdin is where a token is read from: the terminal, or a pipe.
var stdin = os.Stdin

// jiraCmd tests Jira's details with Jira, and with set saves them, as the
// page's Jira form does: the token to its own file, readable by its owner
// alone, and the rest to the orchestrator config. The token is read from
// the terminal without being shown, or from standard input, never from a
// flag, which any user's ps would show. A setting left out keeps the one
// saved, and a token left blank keeps the one saved for the same site,
// email and cloud ID.
func jiraCmd(args []string) (int, error) {
	if len(args) == 0 || (args[0] != "set" && args[0] != "test") {
		return 1, errors.New(jiraUsage)
	}
	save := args[0] == "set"
	fs, e := newFlags("jira " + args[0])
	site := fs.String("site", "", "the Jira site, such as https://yourcompany.atlassian.net")
	email := fs.String("email", "", "the email your Atlassian account signs in with")
	cloudID := fs.String("cloud-id", "", "the site's cloud ID, for an API token with scopes")
	var projects wordList
	fs.Var(&projects, "project", "a project whose tickets are taken: KEY=REPO, or KEY=REPO,REPO for several, or KEY/COMPONENT=REPO for a component's; once per line, in place of those saved")
	if err := fs.Parse(args[1:]); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(jiraUsage)
	}
	form := page.JiraForm{Site: *site, Email: *email, CloudID: *cloudID, Projects: strings.Join(projects, "\n")}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if c, err := loadConfig(e.orchPath); err == nil && c.Jira != nil {
		if !given["site"] {
			form.Site = c.Jira.BaseURL
		}
		if !given["email"] {
			form.Email = c.Jira.Email
		}
		if !given["cloud-id"] {
			form.CloudID = c.Jira.CloudID
		}
		if !given["project"] {
			form.Projects = projectLines(c.Jira.Projects)
		}
	}
	token, err := readToken(stdin, os.Stderr, "Jira API token, or Enter to keep the one saved for this site, email and cloud ID: ")
	if err != nil {
		return 1, fmt.Errorf("the token: %w", err)
	}
	form.Token = token
	ctx := context.Background()
	said, err := (&setup{e: e, base: ctx}).Jira(ctx, form, save)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}
