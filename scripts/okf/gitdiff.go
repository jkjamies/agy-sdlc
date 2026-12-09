package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func collectDiffStates(bundleAbs, repoRoot, displayPath, nowDate string, opts validateOptions) (map[string]diffFileState, bool, error) {
	if opts.diffBase == "" && len(opts.changedFiles) == 0 {
		return nil, false, nil
	}
	states := make(map[string]diffFileState)
	if opts.diffBase != "" {
		baseCommit, err := resolveGitBaseCommit(bundleAbs, opts.diffBase)
		if err != nil {
			return nil, true, fmt.Errorf("cannot resolve diff-base %q: %w", opts.diffBase, err)
		}
		minDate := resolveDiffMinDate(bundleAbs, baseCommit, opts.diffBase, nowDate)
		diffRaw, derr := runGitRaw(bundleAbs, "diff", "-z", "--relative", "--name-status", baseCommit, "--", ".")
		if derr != nil {
			return nil, true, fmt.Errorf("git diff against %q failed: %w", opts.diffBase, derr)
		}
		for _, rec := range parseGitDiffNameStatusZ(diffRaw) {
			if strings.HasPrefix(rec.status, "D") {
				continue
			}
			rel := filepath.ToSlash(rec.path)
			baseRel := filepath.ToSlash(rec.oldPath)
			if !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
				continue
			}
			if strings.HasPrefix(rec.status, "A") {
				states[rel] = diffFileState{added: true, minDate: minDate}
				continue
			}
			baseContent, serr := runGitRaw(bundleAbs, "show", baseCommit+":./"+baseRel)
			if serr != nil {
				states[rel] = diffFileState{added: true, minDate: minDate}
				continue
			}
			baseHasVer, baseVerTime, baseVerStr := extractBaseVerifiedFromContent(string(baseContent))
			states[rel] = diffFileState{
				added:              false,
				hasBaseInfo:        true,
				baseHasVerified:    baseHasVer,
				baseLatestVerTime:  baseVerTime,
				baseLatestVerAtStr: baseVerStr,
				minDate:            minDate,
			}
		}
		if untrackedRaw, uerr := runGitRaw(bundleAbs, "ls-files", "-z", "--others", "--exclude-standard", "--", "."); uerr == nil {
			for _, uline := range parseGitNullPaths(untrackedRaw) {
				rel := filepath.ToSlash(uline)
				if rel == "" || !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
					continue
				}
				if _, exists := states[rel]; !exists {
					states[rel] = diffFileState{added: true, minDate: minDate}
				}
			}
		}
	}

	for _, rawEntry := range opts.changedFiles {
		status, path := parseChangedFileEntry(rawEntry)
		if strings.HasPrefix(status, "D") || path == "" {
			continue
		}
		rel, ok := resolvePathInBundle(bundleAbs, repoRoot, displayPath, path)
		if !ok || !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
			continue
		}
		if _, exists := states[rel]; !exists {
			states[rel] = diffFileState{
				added:   strings.HasPrefix(status, "A"),
				minDate: nowDate,
			}
		}
	}

	return states, true, nil
}

func isReservedBundleFile(rel string) bool {
	base := filepath.Base(rel)
	return base == "index.md" || base == "log.md"
}

func resolveGitBaseCommit(bundleAbs, diffBase string) (string, error) {
	if mb, err := runGit(bundleAbs, "merge-base", diffBase, "HEAD"); err == nil && mb != "" {
		return mb, nil
	}
	return runGit(bundleAbs, "rev-parse", "--verify", diffBase+"^{commit}")
}

func resolveDiffMinDate(bundleAbs, baseCommit, diffBase, nowDate string) string {
	minDate := nowDate
	updateMin := func(raw string) {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if ct, err := time.Parse(time.RFC3339, line); err == nil {
				if d := ct.UTC().Format("2006-01-02"); d < minDate {
					minDate = d
				}
			}
		}
	}
	if out, err := runGit(bundleAbs, "show", "-s", "--format=%aI", baseCommit); err == nil {
		updateMin(out)
	}
	if forkPoint, err := runGit(bundleAbs, "merge-base", diffBase, "HEAD^2"); err == nil && forkPoint != "" {
		if out, serr := runGit(bundleAbs, "show", "-s", "--format=%aI", forkPoint); serr == nil {
			updateMin(out)
		}
	}
	if out, err := runGit(bundleAbs, "show", "-s", "--format=%aI", "HEAD^2"); err == nil {
		updateMin(out)
	}
	if out, err := runGit(bundleAbs, "log", "--format=%aI", baseCommit+"..HEAD"); err == nil {
		updateMin(out)
	}
	return minDate
}

type gitNameStatus struct {
	status  string
	oldPath string
	path    string
}

func parseGitDiffNameStatusZ(raw []byte) []gitNameStatus {
	tokens := parseGitNullPaths(raw)
	var out []gitNameStatus
	for i := 0; i < len(tokens); {
		status := tokens[i]
		i++
		if status == "" || i >= len(tokens) {
			break
		}
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if i+1 >= len(tokens) {
				break
			}
			out = append(out, gitNameStatus{status: status, oldPath: tokens[i], path: tokens[i+1]})
			i += 2
			continue
		}
		out = append(out, gitNameStatus{status: status, oldPath: tokens[i], path: tokens[i]})
		i++
	}
	return out
}

func parseGitNullPaths(raw []byte) []string {
	trimmed := bytes.TrimSuffix(raw, []byte{0})
	if len(trimmed) == 0 {
		return nil
	}
	parts := bytes.Split(trimmed, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, string(p))
	}
	return out
}

var gitKeepEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TERM": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
	"NODE_USE_SYSTEM_CA": true, "NODE_EXTRA_CA_CERTS": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true,
}

func cleanGitEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && gitKeepEnv[k] {
			env = append(env, k+"="+resolveGitCAPath(k, v))
		}
	}
	for _, kv := range extra {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env = append(env, k+"="+resolveGitCAPath(k, v))
			continue
		}
		env = append(env, kv)
	}
	return env
}

func resolveGitCAPath(key, val string) string {
	if val == "" {
		return val
	}
	switch key {
	case "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE":
		if !filepath.IsAbs(val) {
			if abs, err := filepath.Abs(val); err == nil {
				return abs
			}
		}
	case "SSL_CERT_DIR":
		sep := string(filepath.ListSeparator)
		parts := strings.Split(val, sep)
		for i, p := range parts {
			if p != "" && !filepath.IsAbs(p) {
				if abs, err := filepath.Abs(p); err == nil {
					parts[i] = abs
				}
			}
		}
		return strings.Join(parts, sep)
	}
	return val
}

func runGitRaw(dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmdArgs := append([]string{
		"-c", "core.quotePath=false",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath=/dev/null",
		"-C", dir,
	}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	groupCmd(cmd, 5*time.Second)
	cmd.Env = cleanGitEnv(
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file",
	)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
				return nil, fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), msg, err)
			}
		}
		return nil, err
	}
	return out, nil
}

func runGit(dir string, args ...string) (string, error) {
	out, err := runGitRaw(dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func extractBaseVerifiedFromContent(raw string) (bool, time.Time, string) {
	fmText, _, hasOpen, hasClose := extractFrontmatter(normalizeNewlines(raw))
	if !hasOpen || !hasClose {
		return false, time.Time{}, ""
	}
	fmMap, err := parseYAMLMapping(fmText)
	if err != nil {
		return false, time.Time{}, ""
	}
	verNode, ok := lookupField(fmMap, "verified")
	if !ok {
		return false, time.Time{}, ""
	}
	events, valid := parseVerifiedEvents("", verNode, func(_, _, _ string) {})
	if !valid || len(events) == 0 {
		return false, time.Time{}, ""
	}
	var latestTime time.Time
	var latestStr string
	for _, ev := range events {
		if !isValidISOTimestamp(ev.at) {
			continue
		}
		if vt, perr := parseISOTimeEnd(ev.at); perr == nil {
			if latestStr == "" || vt.After(latestTime) {
				latestTime = vt
				latestStr = ev.at
			}
		}
	}
	if latestStr == "" {
		return false, time.Time{}, ""
	}
	return true, latestTime, latestStr
}

func splitChangedFilesArg(raw string) []string {
	var items []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, ",", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			items = append(items, trimmed)
		}
	}
	return items
}

func parseChangedFileEntry(entry string) (status, path string) {
	fields := strings.Split(entry, "\t")
	if len(fields) >= 3 && (strings.HasPrefix(fields[0], "R") || strings.HasPrefix(fields[0], "C")) {
		return strings.TrimSpace(fields[0]), strings.TrimSpace(fields[2])
	}
	if len(fields) >= 2 {
		return strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
	}
	if len(entry) > 2 && (entry[0] == 'A' || entry[0] == 'M' || entry[0] == 'D') && (entry[1] == ' ' || entry[1] == ':') {
		return string(entry[0]), strings.TrimSpace(entry[2:])
	}
	return "M", strings.TrimSpace(entry)
}

func resolvePathInBundle(bundleAbs, repoRoot, displayPath, rawPath string) (string, bool) {
	p := filepath.ToSlash(strings.TrimSpace(rawPath))
	p = strings.TrimPrefix(p, "./")
	if p == "" || strings.Contains(p, "..") {
		return "", false
	}
	if filepath.IsAbs(rawPath) {
		cleanAbs := filepath.Clean(rawPath)
		if cleanAbs != bundleAbs && isRegularFile(cleanAbs) && isWithinDirResolved(bundleAbs, cleanAbs) {
			return relSlash(bundleAbs, cleanAbs), true
		}
		return "", false
	}
	if repoRoot != "" {
		fromRepo := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(p)))
		if fromRepo != bundleAbs && isWithinDir(bundleAbs, fromRepo) {
			if isRegularFile(fromRepo) && isWithinDirResolved(bundleAbs, fromRepo) {
				return relSlash(bundleAbs, fromRepo), true
			}
			return "", false
		}
		if isRegularFile(fromRepo) {
			return "", false
		}
	}
	disp := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(displayPath), "./"), "/")
	if disp != "" && disp != "." && strings.HasPrefix(p, disp+"/") {
		sub := strings.TrimPrefix(p, disp+"/")
		cand := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(sub)))
		if cand != bundleAbs && isRegularFile(cand) && isWithinDirResolved(bundleAbs, cand) {
			return relSlash(bundleAbs, cand), true
		}
	}
	candidate := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(p)))
	if candidate != bundleAbs && isRegularFile(candidate) && isWithinDirResolved(bundleAbs, candidate) {
		return relSlash(bundleAbs, candidate), true
	}
	return "", false
}
