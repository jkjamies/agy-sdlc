package flow

import (
	"context"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

const maxDiffStatBytes = 4 << 10

// discoverPRTemplatesAtBase reads GitHub native PR templates strictly from
// baseSHA in repoDir (never from the agent-edited working tree). Binary,
// non-UTF-8, oversized, or credential-matching blobs are skipped.
func discoverPRTemplatesAtBase(ctx context.Context, repoDir, baseSHA string) []publish.PRTemplate {
	if strings.TrimSpace(repoDir) == "" || strings.TrimSpace(baseSHA) == "" {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	repo := gitx.Repo{GitDir: filepath.Join(repoDir, ".git"), WorkTree: repoDir}
	treeFiles, err := repo.TreeFiles(tctx, baseSHA)
	if err != nil {
		return nil
	}
	matched := publish.MatchTemplatePaths(treeFiles)
	if len(matched) == 0 {
		return nil
	}
	var out []publish.PRTemplate
	for _, p := range matched {
		blob, berr := repo.Blob(tctx, baseSHA, p)
		if berr != nil || len(blob) == 0 || len(blob) > publish.MaxPRTemplateBytes || !utf8.Valid(blob) {
			continue
		}
		text := string(blob)
		if strings.ContainsRune(text, 0) || len(secretscan.Found(text)) > 0 {
			continue
		}
		out = append(out, publish.PRTemplate{
			Path:    p,
			Name:    path.Base(p),
			Content: text,
		})
	}
	return out
}

func collectDiffStat(ctx context.Context, repoDir, baseSHA string) string {
	if strings.TrimSpace(repoDir) == "" || strings.TrimSpace(baseSHA) == "" || strings.HasPrefix(baseSHA, "-") {
		return ""
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	repo := gitx.Repo{GitDir: filepath.Join(repoDir, ".git"), WorkTree: repoDir}
	out, err := repo.DiffStat(dctx, baseSHA, "HEAD")
	if err != nil || strings.TrimSpace(out) == "" {
		return ""
	}
	text := strings.TrimSpace(out)
	text, _ = secretscan.RedactLines(text)
	if len(text) > maxDiffStatBytes {
		end := maxDiffStatBytes
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	return text
}
