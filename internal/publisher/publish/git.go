package publish

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// gitRunner runs git in the publisher's own clone. The token reaches git
// only through its environment, never through arguments or a config file, so
// it does not show in the process list or land on disk.
type gitRunner struct {
	dir    string
	token  string
	origin string
}

func remoteOrigin(remote string) (string, error) {
	if !strings.Contains(remote, "://") || strings.HasPrefix(strings.ToLower(remote), "file://") {
		return "", nil
	}
	u, err := url.Parse(remote)
	if err != nil {
		return "", fmt.Errorf("parse remote URL: %w", err)
	}
	if u.User != nil {
		return "", errors.New("remote URL must not embed credentials")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("remote URL has no host")
	}
	switch scheme {
	case "https":
	case "http":
		if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
			return "", errors.New("remote URL must use https")
		}
	default:
		return "", fmt.Errorf("remote URL scheme %q is unsupported", scheme)
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		return scheme + "://" + host + ":" + port, nil
	}
	return scheme + "://" + host, nil
}

func (g gitRunner) run(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	full := append([]string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.askPass=",
		"-c", "credential.helper=",
		"-c", "http.followRedirects=false",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = g.dir
	baseEnv := []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	basic := ""
	if g.token != "" {
		basic = base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
	}
	if g.origin != "" {
		proto := "https"
		if strings.HasPrefix(g.origin, "http://") {
			proto = "http"
		}
		baseEnv = append(baseEnv,
			"GIT_ALLOW_PROTOCOL="+proto,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http."+g.origin+"/.extraheader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
		)
	}
	env := proc.CleanEnv(baseEnv...)
	cmd.Env = append(env, extraEnv...)
	proc.Group(cmd, 5*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		var pairs []string
		if g.token != "" {
			pairs = append(pairs, g.token, "<token>")
		}
		if basic != "" {
			pairs = append(pairs, basic, "<token>")
		}
		if len(pairs) > 0 {
			msg = strings.NewReplacer(pairs...).Replace(msg)
		}
		if said := strings.TrimSpace(msg); said != "" {
			return nil, fmt.Errorf("git %s: %s: %w", args[0], said, err)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// remoteTip is the commit the branch is at on the remote, or "" where the
// remote has no such branch.
func (g gitRunner) remoteTip(ctx context.Context, branch string) (string, error) {
	out, err := g.run(ctx, nil, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	wantRef := "refs/heads/" + branch
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		tip, ref, ok := strings.Cut(line, "\t")
		if !ok || ref != wantRef {
			continue
		}
		if !shaPattern.MatchString(tip) {
			return "", fmt.Errorf("the remote names %s's tip %q, which isn't a commit SHA", branch, tip)
		}
		return tip, nil
	}
	return "", nil
}

// adoptable reports whether tip, the branch's commit on the remote, is this
// very change: the same tree, parent, author and message as the commit just
// made, from an earlier attempt that stopped before it could record the push.
func (g gitRunner) adoptable(ctx context.Context, tip string) bool {
	if _, err := g.run(ctx, nil, "fetch", "--quiet", "--depth", "1", "origin", tip); err != nil {
		return false
	}
	theirs, err1 := g.identity(ctx, tip)
	ours, err2 := g.identity(ctx, "HEAD")
	return err1 == nil && err2 == nil && theirs == ours
}

// identity is a commit without its timestamps: tree, parents, author and
// committer emails, and message. It reads the raw object, because a shallow
// clone hides the parents of its boundary commits from git log.
func (g gitRunner) identity(ctx context.Context, rev string) (string, error) {
	raw, err := g.run(ctx, nil, "cat-file", "commit", rev)
	if err != nil {
		return "", err
	}
	header, message, _ := strings.Cut(string(raw), "\n\n")
	var keep []string
	for _, line := range strings.Split(header, "\n") {
		field, value, _ := strings.Cut(line, " ")
		switch field {
		case "tree", "parent":
			keep = append(keep, line)
		case "author", "committer":
			// "Name <email> 1760000000 -0600": drop the time.
			if i := strings.LastIndex(value, ">"); i >= 0 {
				keep = append(keep, field+" "+value[:i+1])
			}
		}
	}
	return strings.Join(keep, "\n") + "\n\n" + message, nil
}

type stagedFile struct {
	status  byte // A, M, D or T
	oldMode string
	mode    string // 120000 is a symlink, 160000 a submodule
	newID   string
	path    string
}

func (g gitRunner) buildSingleParentCommit(ctx context.Context, remote string, names []string, ch Change) ([]string, []string, error) {
	steps := [][]string{
		{"init", "--quiet", "--initial-branch", "agy-publish"},
		{"remote", "add", "origin", remote},
		{"fetch", "--quiet", "--depth", "1", "origin", ch.Parent},
		{"checkout", "--quiet", "--detach", "FETCH_HEAD"},
	}
	for _, args := range steps {
		if _, err := g.run(ctx, nil, args...); err != nil {
			return nil, nil, err
		}
	}
	patchFile := filepath.Join(g.dir, ".git", "agy-change.patch")
	if err := os.WriteFile(patchFile, ch.Patch, layout.FileMode); err != nil {
		return nil, nil, err
	}
	if _, err := g.run(ctx, nil, "apply", "--index", "--whitespace=nowarn", patchFile); err != nil {
		return nil, nil, fmt.Errorf("apply the patch to %s: %w", short(ch.Parent), err)
	}
	staged, err := g.staged(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(staged) == 0 {
		return nil, nil, errors.New("the patch changes nothing")
	}
	files := make([]string, 0, len(staged))
	var links []string
	for _, f := range staged {
		files = append(files, f.path)
		if f.mode == "120000" || f.mode == "160000" || f.oldMode == "160000" {
			links = append(links, f.path)
		}
	}
	if len(links) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish symlinks or submodules: %s", scrubJoinedPaths(links))
	}
	symLinks, err := g.treeSymlinks(ctx, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	hits, err := matchProtectedAliases(files, symLinks, ch.Protected)
	if err != nil {
		return nil, nil, err
	}
	if len(hits) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish changes to protected paths: %s", scrubJoinedPaths(hits))
	}
	var held []string
	if ch.Held != nil {
		held = matchHeldAliases(files, symLinks, ch.Protected, ch.Held)
	}
	found, err := g.secrets(ctx, staged, "")
	if err != nil {
		return nil, nil, err
	}
	if len(found) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish what looks like a credential: %s", strings.Join(found, "; "))
	}
	if _, err := g.run(ctx, names, "commit", "--quiet", "--no-verify", "-m", ch.Message); err != nil {
		return nil, nil, err
	}
	return files, held, nil
}

func (g gitRunner) entryAt(ctx context.Context, rev, p string) (mode, kind, oid string, err error) {
	out, err := g.run(ctx, nil, "--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", rev, "--", p)
	if err != nil {
		return "", "", "", err
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name != p {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			return fields[0], fields[1], fields[2], nil
		}
	}
	return "", "", "", nil
}

func (g gitRunner) blobAt(ctx context.Context, rev, p string) ([]byte, error) {
	mode, kind, oid, err := g.entryAt(ctx, rev, p)
	if err != nil || kind != "blob" || mode == "120000" {
		return nil, err
	}
	return g.run(ctx, nil, "cat-file", "blob", oid)
}

// staged lists the staged changes against HEAD, with their file modes.
func (g gitRunner) staged(ctx context.Context) ([]stagedFile, error) {
	out, err := g.run(ctx, nil, "diff", "--cached", "--no-ext-diff", "--raw", "--no-abbrev", "-z", "--no-renames", "HEAD")
	if err != nil {
		return nil, err
	}
	// Each entry is ":<old mode> <new mode> <old id> <new id> <status>" then
	// the path, each ending in a NUL.
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var files []stagedFile
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || meta[4] == "" {
			return nil, fmt.Errorf("unexpected diff entry %q", fields[i])
		}
		files = append(files, stagedFile{
			status:  meta[4][0],
			oldMode: meta[0],
			mode:    meta[1],
			newID:   meta[3],
			path:    fields[i+1],
		})
	}
	return files, nil
}

// secrets scans each added or changed file, as staged, against its version
// in the parent commit (and mergeParent when non-empty), plus any blob moved
// or split from another staged path in those commits, and says which files
// gained a credential.
func (g gitRunner) secrets(ctx context.Context, files []stagedFile, mergeParent string) ([]string, error) {
	var prior secretscan.Baseline
	loadedPrior := false
	var found []string
	for _, f := range files {
		if f.status == 'D' || f.mode == "160000" {
			continue
		}
		after, err := g.run(ctx, nil, "cat-file", "blob", ":0:"+f.path)
		if err != nil {
			return nil, err
		}
		before, err := g.blobAt(ctx, "HEAD", f.path)
		if err != nil {
			return nil, err
		}
		befores := [][]byte{before}
		if mergeParent != "" {
			mergeBefore, merr := g.blobAt(ctx, mergeParent, f.path)
			if merr != nil {
				return nil, merr
			}
			befores = append(befores, mergeBefore)
		}
		if len(secretscan.AddedAll(after, befores...)) == 0 {
			continue
		}
		if !loadedPrior {
			for _, df := range files {
				if df.oldMode == "160000" {
					continue
				}
				b, berr := g.blobAt(ctx, "HEAD", df.path)
				if berr != nil {
					return nil, berr
				}
				prior.Add(b)
				if mergeParent != "" {
					mb, merr := g.blobAt(ctx, mergeParent, df.path)
					if merr != nil {
						return nil, merr
					}
					prior.Add(mb)
				}
			}
			loadedPrior = true
		}
		if rules := prior.Added(after, befores...); len(rules) > 0 {
			found = append(found, f.path+" ("+strings.Join(rules, ", ")+")")
		}
	}
	return found, nil
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
