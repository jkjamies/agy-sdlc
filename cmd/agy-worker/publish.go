package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/publisher/flow"
)

func publishCmd(args []string) (int, error) {
	fs, e := newFlags("publish")
	taskPath := fs.String("task", "", "the task file the worker ran")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	t, cfg, err := e.loadTask(*taskPath)
	if err != nil {
		return 1, err
	}
	ac, err := app.Load(e.appPath)
	if err != nil {
		return 1, err
	}
	layout, err := e.layout()
	if err != nil {
		return 1, err
	}
	dirs, err := e.dirs(layout)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	p, err := flow.Publish(ctx, ac, t, cfg, dirs)
	if p.Commit != "" {
		fmt.Printf("pushed %s to %s\n", p.Commit, p.Branch)
	}
	if p.URL != "" {
		fmt.Printf("pull request: %s\n", p.URL)
	}
	if len(p.Replied) > 0 {
		fmt.Printf("answered threads: %s\n", strings.Join(p.Replied, ", "))
	}
	switch {
	case err != nil:
		return 1, err
	case p.HandedOff:
		fmt.Println("handed the pull request to its owner")
		return 2, nil
	}
	return 0, nil
}
