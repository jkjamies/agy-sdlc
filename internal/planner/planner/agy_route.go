package planner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const routeJSONSchema = `{
  "type": "object",
  "required": ["repos"],
  "properties": {
    "repos": {
      "type": "array",
      "items": { "type": "string" }
    }
  }
}
`

const (
	maxRouteSnippetBytes   = 1500
	maxRouteSummariesBytes = 12 * 1024
)

var routeSnippetPaths = []string{
	"README.md",
	"go.mod",
	"package.json",
	"pyproject.toml",
	"Cargo.toml",
	"pom.xml",
	"Gemfile",
}

const maxRouteSnippetScanBytes = 64 * 1024

// RouteMetadataFromCopies returns a RouteMeta callback backed by copies'
// cached bare mirrors, reading tracked regular file lists and root identity
// snippets (bounded to 64 KiB so secretscan runs before clipping to
// maxRouteSnippetBytes) without network access or working-tree checkouts.
func RouteMetadataFromCopies(copies gitx.Copies) func(ctx context.Context, cfg repoconfig.Config) (gitx.RepoMetadata, bool) {
	return func(ctx context.Context, cfg repoconfig.Config) (gitx.RepoMetadata, bool) {
		return copies.RepoMetadata(ctx, cfg.CloneURL, cfg.BaseBranch, routeSnippetPaths, maxRouteSnippetScanBytes)
	}
}

// Route inspects the configured repositories and the ticket with headless agy
// to infer which repository or repositories the ticket requires changes in.
func (a *Agy) Route(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, error) {
	routed, _, err := a.RouteStage(ctx, in, repos)
	return routed, err
}

// RouteStage runs Route and also returns stage telemetry when headless agy was invoked.
func (a *Agy) RouteStage(ctx context.Context, in Input, repos []repoconfig.Config) ([]string, *StageRun, error) {
	if len(repos) == 0 {
		return nil, nil, nil
	}
	if len(repos) == 1 {
		return []string{repos[0].Name}, nil, nil
	}
	model, why, err := a.chooseModel("route", in, repoconfig.Config{})
	if err != nil {
		return nil, nil, err
	}
	plansDir := filepath.Join(a.Layout.State, layout.PlansDir)
	if err := os.MkdirAll(plansDir, layout.DirMode); err != nil {
		return nil, nil, err
	}
	stateDir, err := os.MkdirTemp(plansDir, "route-")
	if err != nil {
		return nil, nil, err
	}
	if !a.Layout.KeepCheckout {
		defer func() {
			_ = os.RemoveAll(stateDir)
		}()
	}
	workDir := filepath.Join(stateDir, "work")
	if err := os.MkdirAll(workDir, layout.DirMode); err != nil {
		return nil, nil, err
	}

	stepLogPath := planStepLogPath(plansDir, in.ID, "route")
	tracker := startPlanProgress(plansDir, in.ID, task.StageRouting, filepath.Base(stepLogPath))
	defer tracker.close()

	names := make([]string, 0, len(repos))
	for _, cfg := range repos {
		names = append(names, cfg.Name)
	}
	schemaPath := filepath.Join(stateDir, "schema.json")
	if err := os.WriteFile(schemaPath, []byte(routeJSONSchema), layout.FileMode); err != nil {
		return nil, nil, fmt.Errorf("write schema: %w", err)
	}

	var (
		res     agy.Run
		elapsed time.Duration
	)
	// Fast path: when every candidate repo has a cached bare mirror, route from
	// tracked file lists and root identity snippets with zero working-tree
	// checkouts and all tools disabled.
	if trackedByRepo, snippetsByRepo, ok := a.collectRouteMeta(ctx, repos); ok {
		in.Context = nil
		in.ContextDir = ""
		in.repoFilesPath = ""
		in.repoFiles = collectRouteRepoFiles(names, trackedByRepo)
		in.routeSummaries = formatRouteRepoSummaries(names, snippetsByRepo)
		in.routeNoTools = true
		prompt := fmt.Sprintf(
			"%s\n\nTracked file indexes and root repository summaries for each configured repository (%s) are provided in the fenced blocks below. All tools are disabled for this routing turn; decide strictly from the ticket and the fenced repository metadata.\n\n%s\n",
			routeInstruction(repos),
			strings.Join(names, ", "),
			strings.TrimSpace(fencedMessage(in, "route", "")),
		)
		started := time.Now()
		res, err = a.runAgyWithSettings(ctx, workDir, prompt, model, schemaPath, stepLogPath, agy.NoToolsSettings(), stageMaxTokens("route", repoconfig.Config{}), tracker)
		elapsed = time.Since(started)
		if err != nil {
			return nil, buildStageRun(res, model, why, elapsed), err
		}
	} else {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		// Fallback path: at least one candidate repo lacks a local bare mirror, so
		// check out the candidate repos read-only as before (which also populates
		// the bare mirror cache for subsequent routing passes).
		type checkedOut struct {
			repo    gitx.Repo
			baseSHA string
		}
		var checkouts []checkedOut
		trackedByRepo := make(map[string][]string, len(repos))
		for _, cfg := range repos {
			dir := filepath.Join(workDir, cfg.Name)
			r := gitx.Repo{WorkTree: dir, GitDir: filepath.Join(stateDir, "git-"+cfg.Name)}
			if err := a.cloneRepo(ctx, cfg, r); err != nil {
				return nil, nil, fmt.Errorf("checkout %s (%s): %w", cfg.Name, cfg.BaseBranch, err)
			}
			sha, err := r.HeadSHA(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("read base commit of %s: %w", cfg.Name, err)
			}
			if files, terr := r.TrackedFiles(ctx); terr == nil && len(files) > 0 {
				trackedByRepo[cfg.Name] = files
			}
			checkouts = append(checkouts, checkedOut{repo: r, baseSHA: sha})
		}
		in.Context = nil
		in.ContextDir = ""
		in.ReproDir = ""
		in.ReproScreenshots = nil
		in.repoFiles = collectRouteRepoFiles(names, trackedByRepo)
		in.routeSummaries = ""
		in.routeNoTools = false
		cleanupCtx, settings, serr := a.stageInputContext(&in)
		if serr != nil {
			return nil, nil, serr
		}
		defer cleanupCtx()
		prompt := fmt.Sprintf(
			"%s\n\nEach configured repository is checked out in its own subdirectory of the current workspace (%s). Do not modify any files or run git commands that change state.\n\n%s\n",
			routeInstruction(repos),
			strings.Join(names, ", "),
			strings.TrimSpace(fencedMessage(in, "route", "")),
		)
		started := time.Now()
		res, err = a.runAgyWithSettings(ctx, workDir, prompt, model, schemaPath, stepLogPath, settings, stageMaxTokens("route", repoconfig.Config{}), tracker)
		elapsed = time.Since(started)
		if err != nil {
			return nil, buildStageRun(res, model, why, elapsed), err
		}
		for _, c := range checkouts {
			if err := checkReadOnly(ctx, c.repo, c.baseSHA); err != nil {
				return nil, buildStageRun(res, model, why, elapsed), err
			}
		}
	}
	raw, sr, err := extractStructured(res, model, why, elapsed)
	if err != nil {
		return nil, sr, err
	}
	routed, err := parseRoute(raw, names)
	if err != nil {
		return nil, sr, err
	}
	return routed, sr, nil
}

func (a *Agy) routeMetaFn() func(ctx context.Context, cfg repoconfig.Config) (gitx.RepoMetadata, bool) {
	if a.RouteMeta != nil {
		return a.RouteMeta
	}
	if a.CloneConfig == nil && a.Clone == nil && strings.TrimSpace(a.Layout.State) != "" {
		return RouteMetadataFromCopies(gitx.Copies{
			Dir:   filepath.Join(a.Layout.State, "copies"),
			Locks: filepath.Join(a.Layout.State, layout.LocksDir),
		})
	}
	return nil
}

func (a *Agy) collectRouteMeta(ctx context.Context, repos []repoconfig.Config) (map[string][]string, map[string][]gitx.RepoSnippet, bool) {
	fn := a.routeMetaFn()
	if fn == nil {
		return nil, nil, false
	}
	trackedByRepo := make(map[string][]string, len(repos))
	snippetsByRepo := make(map[string][]gitx.RepoSnippet, len(repos))
	for _, cfg := range repos {
		meta, ok := fn(ctx, cfg)
		if !ok {
			return nil, nil, false
		}
		if len(meta.Files) > 0 {
			trackedByRepo[cfg.Name] = meta.Files
		}
		if len(meta.Snippets) > 0 {
			snippetsByRepo[cfg.Name] = meta.Snippets
		}
	}
	return trackedByRepo, snippetsByRepo, true
}

func collectRouteRepoFiles(names []string, byRepo map[string][]string) []string {
	if len(names) == 0 || len(byRepo) == 0 {
		return nil
	}
	total := 0
	for _, name := range names {
		total += len(byRepo[name])
	}
	if total == 0 {
		return nil
	}
	out := make([]string, 0, total)
	for idx := 0; len(out) < total; idx++ {
		for _, name := range names {
			if idx < len(byRepo[name]) {
				out = append(out, name+"/"+byRepo[name][idx])
			}
		}
	}
	return out
}

func formatRouteRepoSummaries(names []string, byRepo map[string][]gitx.RepoSnippet) string {
	if len(names) == 0 || len(byRepo) == 0 {
		return ""
	}
	maxSnips := 0
	for _, name := range names {
		if n := len(byRepo[name]); n > maxSnips {
			maxSnips = n
		}
	}
	var b strings.Builder
	for idx := 0; idx < maxSnips; idx++ {
		for _, name := range names {
			snippets := byRepo[name]
			if idx >= len(snippets) {
				continue
			}
			sn := snippets[idx]
			if len(secretscan.Found(sn.Path)) > 0 {
				continue
			}
			escapedPath := gitx.EscapePath(sn.Path)
			if escapedPath == "" || len(secretscan.Found(escapedPath)) > 0 {
				continue
			}
			redacted := redactRouteSnippet(sn.Content)
			content := strings.TrimSpace(clip(redacted, maxRouteSnippetBytes))
			if content == "" {
				continue
			}
			header := fmt.Sprintf("### %s — %s\n", name, escapedPath)
			sep := ""
			if b.Len() > 0 {
				sep = "\n\n"
			}
			remaining := maxRouteSummariesBytes - b.Len() - len(sep) - len(header)
			if remaining <= 0 {
				return strings.TrimSpace(b.String())
			}
			body := strings.TrimSpace(clip(content, remaining))
			if body == "" {
				return strings.TrimSpace(b.String())
			}
			b.WriteString(sep)
			b.WriteString(header)
			b.WriteString(body)
		}
	}
	return strings.TrimSpace(b.String())
}

func redactRouteSnippet(s string) string {
	redacted, _ := secretscan.RedactLines(s)
	if !ctxbundle.URLUserinfo(redacted) {
		return redacted
	}
	lines := strings.Split(redacted, "\n")
	for i, line := range lines {
		if ctxbundle.URLUserinfo(line) {
			lines[i] = "[REDACTED: url-userinfo]"
		}
	}
	out := strings.Join(lines, "\n")
	if ctxbundle.URLUserinfo(out) {
		return "[credential withheld: url-userinfo]"
	}
	return out
}
