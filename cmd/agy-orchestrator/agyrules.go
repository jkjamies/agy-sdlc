package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// agyRulesCmd lists the rules agy needs in its settings' permissions.allow,
// as init prints them, and with --write adds those it lacks.
func agyRulesCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	fs, e := newFlags("agy-rules")
	work := fs.String("work", filepath.Join(home, layout.HomeDirName, "work"), "the work root agy may write")
	settings := fs.String("agy-settings", doctor.AgySettings(home), "agy's settings")
	write := fs.Bool("write", false, "add the rules agy's settings lack, keeping everything else in them")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New("usage: agy-orchestrator agy-rules [--write] [--work DIR] [--agy-settings FILE]")
	}
	w, err := resolved(*work)
	if err != nil {
		return 1, fmt.Errorf("--work: %w", err)
	}
	rules, unread := agyRules(e, w)
	if len(unread) > 0 {
		fmt.Printf("They leave out the checks of %s, whose repo configs don't load; agy-orchestrator doctor says why.\n", printable(strings.Join(unread, ", ")))
	}
	if !*write {
		fmt.Printf("agy needs exactly these in permissions.allow of %s:\n", *settings)
		for _, r := range rules {
			fmt.Printf("  %s\n", printable(r))
		}
		fmt.Printf("and in permissions.deny:\n  %s\n", doctor.MCPDenyRule)
		fmt.Println("agy-orchestrator agy-rules --write adds those it lacks.")
		return 0, nil
	}
	said, err := addAgyRules(*settings, rules)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// addAgyRules adds to permissions.allow and permissions.deny of agy's
// settings at path the rules they lack, keeping every other setting and rule
// as it is, and the file as it was beside it, as path.agy-sdlc.bak. It never
// shows what else the settings hold, which can be a key.
func addAgyRules(path string, rules []string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s isn't there: sign in to agy, which makes it, then add the rules", path)
	}
	if err != nil {
		return "", err
	}
	o, err := parseObject(b)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	perms := &object{vals: map[string]json.RawMessage{}}
	if raw, ok := o.vals["permissions"]; ok {
		if perms, err = parseObject(raw); err != nil {
			return "", fmt.Errorf("%s: permissions: %w", path, err)
		}
	}
	var allow []string
	if raw, ok := perms.vals["allow"]; ok {
		if err := json.Unmarshal(raw, &allow); err != nil {
			return "", fmt.Errorf("%s: permissions.allow isn't a list of rules: %w", path, err)
		}
	}
	var deny []string
	if raw, ok := perms.vals["deny"]; ok {
		if err := json.Unmarshal(raw, &deny); err != nil {
			return "", fmt.Errorf("%s: permissions.deny isn't a list of rules: %w", path, err)
		}
	}
	var added []string
	for _, r := range rules {
		if !slices.Contains(allow, r) {
			allow = append(allow, r)
			added = append(added, r)
		}
	}
	addedDeny := false
	if !slices.Contains(deny, doctor.MCPDenyRule) {
		deny = append(deny, doctor.MCPDenyRule)
		addedDeny = true
	}
	if len(added) == 0 && !addedDeny {
		return "agy's settings have every rule it needs already: " + path + ".", nil
	}
	if len(added) > 0 {
		if err := perms.Set("allow", allow); err != nil {
			return "", err
		}
	}
	if addedDeny {
		if err := perms.Set("deny", deny); err != nil {
			return "", err
		}
	}
	pb, err := perms.indented()
	if err != nil {
		return "", err
	}
	if err := o.Set("permissions", json.RawMessage(pb)); err != nil {
		return "", err
	}
	out, err := o.indented()
	if err != nil {
		return "", err
	}
	if err := writePrivate(path+".agy-sdlc.bak", string(b)); err != nil {
		return "", err
	}
	if err := writePrivate(path, string(out)); err != nil {
		return "", err
	}
	var changes []string
	if len(added) > 0 {
		quoted := make([]string, len(added))
		for i, r := range added {
			quoted[i] = printable(r)
		}
		changes = append(changes, "permissions.allow: "+strings.Join(quoted, ", "))
	}
	if addedDeny {
		changes = append(changes, "permissions.deny: "+doctor.MCPDenyRule)
	}
	return fmt.Sprintf("Added to %s (%s). The file as it was is %s.agy-sdlc.bak.", path, strings.Join(changes, "; "), path), nil
}

// notifyCmd sends a test notification, as the page's button does, so macOS
// asks its permission now, not on a notice that matters, or with on or off
// turns notifications on or off.
func notifyCmd(args []string) (int, error) {
	if len(args) > 0 && (args[0] == "on" || args[0] == "off") {
		fs, e := newFlags("notify " + args[0])
		if err := fs.Parse(args[1:]); err != nil {
			return 1, err
		}
		if fs.NArg() > 0 {
			return 1, errors.New("usage: agy-orchestrator notify [on|off]")
		}
		said, err := e.notifyOn(args[0] == "on")
		if err != nil {
			return 1, err
		}
		fmt.Println(said)
		return 0, nil
	}
	fs, e := newFlags("notify")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New("usage: agy-orchestrator notify [on|off]")
	}
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, err
	}
	said, err := (&setup{e: e, notifier: c.notifier()}).Notify(context.Background())
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// agyPerms reads permissions.allow and permissions.deny of agy's settings at
// path, and nothing else of them.
func agyPerms(path string) (allow, deny []string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var s struct {
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, nil, fmt.Errorf("%s isn't JSON: %w", path, err)
	}
	return s.Permissions.Allow, s.Permissions.Deny, nil
}
