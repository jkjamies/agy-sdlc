package validator

import (
	"io/fs"
	"sort"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func markerlessPaths(src map[string]gitx.MarkerlessConflict) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for p := range src {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func filterMarkerless(src map[string]gitx.MarkerlessConflict, keep []string) map[string]gitx.MarkerlessConflict {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string]gitx.MarkerlessConflict, len(keep))
	for _, p := range keep {
		if mc, ok := src[p]; ok {
			out[p] = mc
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toTaskMarkerless(src map[string]gitx.MarkerlessConflict) map[string]task.MarkerlessConflict {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]task.MarkerlessConflict, len(src))
	for p, mc := range src {
		if !fs.ValidPath(p) || p == "." || strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') || (mc.PrepEntry == "" && mc.HeadOID == "") {
			continue
		}
		out[p] = task.MarkerlessConflict{PrepEntry: mc.PrepEntry, HeadOID: mc.HeadOID}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func singleConflictSeparatorPaths(src map[string]gitx.ConflictSeparator) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for p := range src {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func filterSingleConflictSeparators(src map[string]gitx.ConflictSeparator, keep []string) map[string]gitx.ConflictSeparator {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string]gitx.ConflictSeparator, len(keep))
	for _, p := range keep {
		if spec, ok := src[p]; ok {
			out[p] = spec
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func conflictSeparatorPaths(src map[string][]gitx.ConflictSeparator) []string {
	if len(src) == 0 {
		return nil
	}
	out := make([]string, 0, len(src))
	for p, specs := range src {
		if len(specs) > 0 {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func filterConflictSeparators(src map[string][]gitx.ConflictSeparator, keep []string) map[string][]gitx.ConflictSeparator {
	if len(src) == 0 || len(keep) == 0 {
		return nil
	}
	out := make(map[string][]gitx.ConflictSeparator, len(keep))
	for _, p := range keep {
		if specs := src[p]; len(specs) > 0 {
			out[p] = specs
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toTaskConflictSeparators(src map[string][]gitx.ConflictSeparator) map[string][]task.ConflictSeparator {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]task.ConflictSeparator, len(src))
	for p, specs := range src {
		if !fs.ValidPath(p) || p == "." || strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') || len(specs) == 0 {
			continue
		}
		combined := gitx.CombineConflictSeparators(specs, nil)
		converted := make([]task.ConflictSeparator, len(combined))
		for i, hashed := range combined {
			converted[i] = task.ConflictSeparator{
				MarkerSize:     hashed.MarkerSize,
				MaxParentLines: hashed.MaxParentLines,
				Hunks:          toTaskSeparatorContexts(hashed.Hunks),
				Parents:        toTaskSeparatorContexts(hashed.Parents),
			}
		}
		out[p] = converted
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toTaskSeparatorContexts(src []gitx.SeparatorContext) []task.SeparatorContext {
	if len(src) == 0 {
		return nil
	}
	out := make([]task.SeparatorContext, len(src))
	for i, sc := range src {
		out[i] = task.SeparatorContext{
			Before:    sc.Before,
			HasBefore: sc.HasBefore,
			After:     sc.After,
			HasAfter:  sc.HasAfter,
		}
	}
	return out
}
