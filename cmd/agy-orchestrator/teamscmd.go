package main

import (
	"context"
	"errors"
	"fmt"
	"os"
)

const teamsUsage = "usage: agy-orchestrator teams set|test | teams on|off"

// teamsCmd turns Teams updates on or off, or sends a test card to the
// Teams channel, and with set saves the Power Automate webhook URL to its
// own private file and the orchestrator config, as the page's Teams form
// does. The webhook URL is read from the terminal without being shown, or
// from standard input, never from a flag, since its query string carries
// the workflow's signature.
func teamsCmd(args []string) (int, error) {
	if len(args) > 0 && (args[0] == "on" || args[0] == "off") {
		fs, e := newFlags("teams " + args[0])
		if err := fs.Parse(args[1:]); err != nil {
			return 1, err
		}
		if fs.NArg() > 0 {
			return 1, errors.New(teamsUsage)
		}
		said, err := e.teamsOn(args[0] == "on")
		if err != nil {
			return 1, err
		}
		fmt.Println(said)
		return 0, nil
	}
	if len(args) == 0 || (args[0] != "set" && args[0] != "test") {
		return 1, errors.New(teamsUsage)
	}
	save := args[0] == "set"
	fs, e := newFlags("teams " + args[0])
	if err := fs.Parse(args[1:]); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(teamsUsage)
	}
	webhookURL, err := readToken(stdin, os.Stderr, "Teams Power Automate webhook URL, or Enter to keep the one saved: ")
	if err != nil {
		return 1, fmt.Errorf("the webhook URL: %w", err)
	}
	said, err := (&setup{e: e}).Teams(context.Background(), webhookURL, save)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}
