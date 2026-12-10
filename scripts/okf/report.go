package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

func printSummary(out io.Writer, rep bundleReport) {
	if rep.Errors > 0 {
		writeln(out, "")
	}
	writef(out, "%s%s◈ Rules Checklist%s\n", colorBold, colorCyan, colorReset)
	type ruleCheck struct {
		code   string
		title  string
		detail string
	}
	e6Detail := fmt.Sprintf("status (draft|stable|deprecated), verified >= last_change & stale_after (%d stable, %d stale)", rep.StableCount, rep.StaleCount)
	if rep.DiffMode {
		e6Detail = fmt.Sprintf("status (draft|stable|deprecated), verified >= last_change, diff (%d changed) & stale_after (%d stable, %d stale)", rep.DiffConceptsChecked, rep.StableCount, rep.StaleCount)
	}
	rules := []ruleCheck{
		{
			code:   "E1",
			title:  "Frontmatter syntax & schema",
			detail: fmt.Sprintf("closed YAML mapping, allowed keys & scalar types (%d concepts)", rep.Concepts),
		},
		{
			code:   "E2",
			title:  "Concept type taxonomy",
			detail: fmt.Sprintf("canonical/custom types & alias guardrails (%d concepts, %d custom)", rep.Concepts, len(rep.CustomTypes)),
		},
		{
			code:   "E3",
			title:  "Reserved & index files",
			detail: fmt.Sprintf("root okf_version/bundle, directory indexes & log.md dates (%d indexes, %d log entries)", rep.IndexFiles, rep.LogEntries),
		},
		{
			code:   "E4",
			title:  "Required house metadata",
			detail: fmt.Sprintf("title, description, kebab tags, sensitivity, bundle, generated & verified (%d/%d)", rep.WithVerified, rep.WithGenerated),
		},
		{
			code:   "E5",
			title:  "Provenance & resources",
			detail: fmt.Sprintf("sources[], usage_window & repo resource paths (%d resources, %d sources)", rep.WithResource, rep.WithSources),
		},
		{
			code:   "E6",
			title:  "Lifecycle & freshness",
			detail: e6Detail,
		},
		{
			code:   "E7",
			title:  "Progressive disclosure",
			detail: fmt.Sprintf("# H1 == title, index sync, max %d/%d hops & %d links resolved", rep.MaxHopDepth, maxDisclosureHops, rep.LinksChecked),
		},
		{
			code:   "E8",
			title:  "Bundle boundary & isolation",
			detail: fmt.Sprintf("self-contained OKF root; no external skill dependencies (%d concepts)", rep.Concepts),
		},
	}
	for _, r := range rules {
		if n := rep.RuleErrors[r.code]; n > 0 {
			writef(out, "  %s✗ %s%s  %-28s %s│%s %s%d error(s)%s\n", colorRed, r.code, colorReset, r.title, colorDim, colorReset, colorRed, n, colorReset)
		} else {
			writef(out, "  %s✓ %s%s  %-28s %s│%s %s%s%s\n", colorGreen, r.code, colorReset, r.title, colorDim, colorReset, colorDim, r.detail, colorReset)
		}
	}

	writef(out, "\n%s────────────────────────────────────────────────────────────────────────────────%s\n", colorDim, colorReset)
	writef(out, "%s%s◈ Summary%s\n", colorBold, colorCyan, colorReset)
	writef(out, "  Files scanned : %s%d%s %s(%d concepts, %d indexes, 1 log.md)%s\n",
		colorBold, rep.TotalFiles, colorReset, colorDim, rep.Concepts, rep.IndexFiles, colorReset)
	writef(out, "  Concept files : %s%d%s\n", colorBold, rep.Concepts, colorReset)
	if len(rep.LayerCounts) > 0 {
		writef(out, "  Concept layers: %s\n", formatCountMap(rep.LayerCounts))
	}
	if len(rep.TypeCounts) > 0 {
		writef(out, "  Concept types : %s\n", formatCountMap(rep.TypeCounts))
	}
	writef(out, "  Topic tags    : %s%d%s unique kebab-case tags across %d concepts\n",
		colorBold, len(rep.UniqueTags), colorReset, rep.Concepts)
	writef(out, "  Max hop depth : %s%d/%d%s %s(%s)%s\n",
		colorBold, rep.MaxHopDepth, maxDisclosureHops, colorReset, colorDim, formatHopCounts(rep.HopCounts), colorReset)
	writeln(out, "")

	if rep.Errors == 0 {
		writef(out, "%s%s✅ Bundle is OKF v0.2 conformant (%s)%s\n", colorBold, colorGreen, rep.RootBundle, colorReset)
	} else {
		writef(out, "%s%s❌ %d error(s) — bundle is NOT conformant%s\n", colorBold, colorRed, rep.Errors, colorReset)
	}

	writef(out, "\n%s────────────────────────────────────────────────────────────────────────────────%s\n", colorDim, colorReset)
	writef(out, "%s%s◈ v0.2 Features%s\n", colorBold, colorCyan, colorReset)

	writeln(out, "")
	writef(out, "%s%sTrust:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithGenerated > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'generated' field %s(%s)%s\n",
			colorBlue, colorReset, colorBold, rep.WithGenerated, colorReset, colorDim, formatCountMap(rep.GeneratedActors), colorReset)
	}
	if rep.WithVerified > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'verified' field\n", colorBlue, colorReset, colorBold, rep.WithVerified, colorReset)
		if rep.HumanVerified > 0 {
			writef(out, "      %s✓%s %d human-reviewed\n", colorGreen, colorReset, rep.HumanVerified)
		}
		if rep.MachineVerified > 0 {
			writef(out, "      %s○%s %d machine-confirmed only\n", colorBlue, colorReset, rep.MachineVerified)
		}
	}
	unverified := rep.Concepts - rep.WithVerified
	if unverified > 0 {
		writef(out, "      %s○%s %d unverified\n", colorYellow, colorReset, unverified)
	}
	if len(rep.SensitivityCounts) > 0 {
		writef(out, "  %s🔒%s Sensitivity classification: %s\n", colorCyan, colorReset, formatCountMap(rep.SensitivityCounts))
	}

	writeln(out, "")
	writef(out, "%s%sProvenance:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithSources > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'sources' field %s(%d total citations: %d external URLs, %d internal paths)%s\n",
			colorBlue, colorReset, colorBold, rep.WithSources, colorReset, colorDim, rep.SourceEntries, rep.ExternalSources, rep.InternalSources, colorReset)
	} else {
		writef(out, "  %s○%s No concepts with provenance tracking\n", colorYellow, colorReset)
	}
	if rep.WithResource > 0 {
		writef(out, "  %s🔗%s %s%d%s concepts bound to repo 'resource' paths\n", colorCyan, colorReset, colorBold, rep.WithResource, colorReset)
	}

	writeln(out, "")
	writef(out, "%s%sLifecycle:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithStatus > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with explicit 'status'\n", colorBlue, colorReset, colorBold, rep.WithStatus, colorReset)
	}
	if rep.StableCount > 0 {
		writef(out, "      %s✓%s %d stable\n", colorGreen, colorReset, rep.StableCount)
	}
	if rep.DraftCount > 0 {
		writef(out, "      %s○%s %d draft\n", colorYellow, colorReset, rep.DraftCount)
	}
	if rep.DeprecatedCount > 0 {
		writef(out, "      %s○%s %d deprecated\n", colorYellow, colorReset, rep.DeprecatedCount)
	}
	if rep.VerifiedCurrentCount > 0 {
		writef(out, "  %s✓%s  %d concepts verified >= last change %s(generated.at / sources.last_modified)%s\n",
			colorGreen, colorReset, rep.VerifiedCurrentCount, colorDim, colorReset)
	}
	if rep.DiffMode {
		writef(out, "  %s✓%s  %d diff-touched concept(s) checked against PR diff freshness\n",
			colorGreen, colorReset, rep.DiffConceptsChecked)
	}
	if rep.PendingReverifyCount > 0 {
		writef(out, "  %s○%s  %d draft/deprecated concepts pending re-verification after change\n",
			colorYellow, colorReset, rep.PendingReverifyCount)
	}
	if rep.StaleCount > 0 {
		writef(out, "  %s⚠%s  %d concepts are STALE (past stale_after)\n", colorRed, colorReset, rep.StaleCount)
	} else {
		writef(out, "  %s✓%s  0 concepts stale (all within freshness window)\n", colorGreen, colorReset)
	}
	if rep.LogEntries > 0 {
		writef(out, "  %s📜%s %s%d%s dated release sections in log.md\n", colorCyan, colorReset, colorBold, rep.LogEntries, colorReset)
	}

	writeln(out, "")
}

func formatCountMap(m map[string]int) string {
	type kv struct {
		k string
		v int
	}
	items := make([]kv, 0, len(m))
	for k, v := range m {
		items = append(items, kv{k: k, v: v})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].v != items[j].v {
			return items[i].v > items[j].v
		}
		return items[i].k < items[j].k
	})
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, fmt.Sprintf("%s (%d)", it.k, it.v))
	}
	return strings.Join(parts, ", ")
}

func formatHopCounts(m map[int]int) string {
	var hops []int
	for h := range m {
		hops = append(hops, h)
	}
	sort.Ints(hops)
	parts := make([]string, 0, len(hops))
	for _, h := range hops {
		label := "hops"
		if h == 1 {
			label = "hop"
		}
		parts = append(parts, fmt.Sprintf("%d %s: %d", h, label, m[h]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func writeln(w io.Writer, s string) {
	_, _ = fmt.Fprintln(w, s)
}
