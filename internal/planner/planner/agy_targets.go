package planner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const maxRawTargetCandidates = task.MaxPlanTargets * 4

func cleanTriageRelevantFiles(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, min(len(raw), maxRawTargetCandidates))
	out := make([]string, 0, min(len(raw), maxRawTargetCandidates))
	for _, p := range raw {
		clean, ok := task.CleanTargetPath(p)
		if !ok || seen[clean] {
			continue
		}
		if len(secretscan.Found(p)) > 0 || len(secretscan.Found(clean)) > 0 {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
		if len(out) == maxRawTargetCandidates {
			break
		}
	}
	return out
}

func resolveTriageRelevantFiles(ctx context.Context, repo gitx.Repo, baseSHA string, candidates []string) []string {
	if len(candidates) == 0 {
		return nil
	}
	entries, err := repo.TargetBlobs(ctx, baseSHA, candidates)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range candidates {
		if entries[p].Kind != gitx.TargetBlob {
			continue
		}
		out = append(out, p)
		if len(out) == maxTriageRelevantFiles {
			break
		}
	}
	return out
}

func resolvePlanTargets(ctx context.Context, repo gitx.Repo, baseSHA string, raw []rawPlanTarget) []task.PlanTarget {
	if len(raw) == 0 {
		return nil
	}
	type candidate struct {
		path    string
		symbols []string
		why     string
		newFile bool
	}
	seenPath := make(map[string]bool, min(len(raw), maxRawTargetCandidates))
	cands := make([]candidate, 0, min(len(raw), maxRawTargetCandidates))
	paths := make([]string, 0, min(len(raw), maxRawTargetCandidates))
	for _, rt := range raw {
		clean, ok := task.CleanTargetPath(rt.Path)
		if !ok || seenPath[clean] {
			continue
		}
		if len(secretscan.Found(clean)) > 0 {
			continue
		}
		syms, symsOK := cleanTargetSymbols(rt.Symbols)
		if !symsOK {
			continue
		}
		why, whyOK := cleanTargetWhy(rt.Why)
		if !whyOK {
			continue
		}
		seenPath[clean] = true
		cands = append(cands, candidate{path: clean, symbols: syms, why: why, newFile: rt.NewFile})
		paths = append(paths, clean)
		if len(cands) == maxRawTargetCandidates {
			break
		}
	}
	if len(cands) == 0 {
		return nil
	}
	entries, err := repo.TargetBlobs(ctx, baseSHA, paths)
	if err != nil {
		return nil
	}
	var out []task.PlanTarget
	for _, c := range cands {
		entry := entries[c.path]
		switch entry.Kind {
		case gitx.TargetBlob:
			out = append(out, task.PlanTarget{
				Path:    c.path,
				BlobSHA: entry.BlobSHA,
				Symbols: c.symbols,
				Why:     c.why,
			})
		case gitx.TargetAbsent:
			if !c.newFile {
				continue
			}
			out = append(out, task.PlanTarget{
				Path:    c.path,
				Symbols: c.symbols,
				Why:     c.why,
			})
		}
		if len(out) == task.MaxPlanTargets {
			break
		}
	}
	return out
}

func sanitizeSingleLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cleanTargetSymbols(raw []string) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	seen := make(map[string]bool, min(len(raw), task.MaxPlanTargetSymbols))
	var out []string
	for _, s := range raw {
		if len(secretscan.Found(s)) > 0 {
			return nil, false
		}
		cleaned := clip(sanitizeSingleLine(s), task.MaxPlanTargetSymbol)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		if len(secretscan.Found(cleaned)) > 0 {
			return nil, false
		}
		seen[cleaned] = true
		out = append(out, cleaned)
		if len(out) == task.MaxPlanTargetSymbols {
			break
		}
	}
	return out, true
}

func cleanTargetWhy(raw string) (string, bool) {
	if len(secretscan.Found(raw)) > 0 {
		return "", false
	}
	cleaned := clip(sanitizeSingleLine(raw), task.MaxPlanTargetWhy)
	if len(secretscan.Found(cleaned)) > 0 {
		return "", false
	}
	return cleaned, true
}

func safePlanID(recordID string) string {
	id := strings.ToLower(strings.TrimSpace(recordID))
	if !task.ValidID(id) {
		return "unknown"
	}
	return id
}

func planStepLogPath(plansDir, recordID, stage string) string {
	return filepath.Join(plansDir, fmt.Sprintf("%s-%s.steps.log", safePlanID(recordID), stage))
}

func planProgressStage(stage string) string {
	switch stage {
	case "triage":
		return task.StageTriaging
	case "plan":
		return task.StagePlanning
	default:
		return stage
	}
}

type planProgress struct {
	path string
	snap task.PlanProgress
}

func startPlanProgress(plansDir, recordID, stage, stepLog string) *planProgress {
	id := safePlanID(recordID)
	if stepLog != "" {
		if base := filepath.Base(stepLog); base != "." && base != ".." {
			_ = os.Remove(filepath.Join(plansDir, base))
		}
	}
	now := time.Now()
	p := &planProgress{
		path: filepath.Join(plansDir, id+".progress.json"),
		snap: task.PlanProgress{
			RecordID:  recordID,
			Stage:     stage,
			StartedAt: now,
			UpdatedAt: now,
			StepLog:   stepLog,
		},
	}
	p.write()
	return p
}

func (p *planProgress) reset() {
	if p == nil {
		return
	}
	now := time.Now()
	p.snap.StartedAt = now
	p.snap.UpdatedAt = now
	p.snap.StepIndex = nil
	p.snap.StepTool = ""
	p.snap.StepBreadcrumb = ""
	p.write()
}

func (p *planProgress) step(tp agy.TurnProgress) {
	if p == nil {
		return
	}
	p.snap.UpdatedAt = time.Now()
	p.snap.StepIndex = tp.StepIndex
	p.snap.StepTool = tp.ToolName
	p.snap.StepBreadcrumb = tp.Breadcrumb
	p.write()
}

func (p *planProgress) write() {
	if p == nil || p.path == "" {
		return
	}
	b, err := json.MarshalIndent(p.snap, "", "  ")
	if err != nil {
		return
	}
	writePlanAtomic(p.path, append(b, '\n'))
}

func (p *planProgress) close() {
	if p != nil && p.path != "" {
		_ = os.Remove(p.path)
	}
}

func writePlanAtomic(path string, b []byte) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
}
