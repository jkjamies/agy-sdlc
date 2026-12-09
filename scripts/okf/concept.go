package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type parsedIndex struct {
	descriptions map[string]string
	duplicates   []string
}

func parseIndexEntries(content string) parsedIndex {
	_, body, hasOpen, hasClose := extractFrontmatter(content)
	if !hasOpen || !hasClose {
		body = content
	}
	stripped := stripCodeFenceBlocks(body)
	matches := indexEntryPattern.FindAllStringSubmatch(stripped, -1)
	res := parsedIndex{
		descriptions: make(map[string]string, len(matches)),
	}
	seenDup := make(map[string]bool)
	for _, m := range matches {
		path := m[1]
		desc := strings.TrimSpace(m[2])
		if _, exists := res.descriptions[path]; exists {
			if !seenDup[path] {
				res.duplicates = append(res.duplicates, path)
				seenDup[path] = true
			}
			continue
		}
		res.descriptions[path] = desc
	}
	return res
}

func parseRootCustomTypes(rootMap *yaml.Node, customTypes map[string]int, errf func(code, rel, msg string)) []string {
	typesNode, hasTypes := lookupField(rootMap, "types")
	if !hasTypes {
		return nil
	}
	if typesNode.Kind != yaml.SequenceNode || len(typesNode.Content) == 0 {
		errf("E3", "index.md", "root index.md 'types' must be a non-empty list of custom type names")
		return nil
	}
	canonicalNorm := make(map[string]string, len(canonicalTypes))
	for k := range canonicalTypes {
		canonicalNorm[normalizeTypeKey(k)] = k
	}
	seenLower := make(map[string]string, len(typesNode.Content))
	var order []string
	for _, item := range typesNode.Content {
		val, ok := scalarString(item)
		if !ok || val == "" {
			errf("E3", "index.md", "root index.md 'types' entries must be non-empty strings")
			continue
		}
		if !customTypePattern.MatchString(val) {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' must match Title-Case or Hyphenated-Title-Case format (^[A-Z][A-Za-z0-9]*(-[A-Z0-9][A-Za-z0-9]*)*$)", val))
			continue
		}
		lower := strings.ToLower(val)
		if canon, isAlias := resolveTypeAlias(val); isAlias {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' collides with alias for canonical type '%s'", val, canon))
			continue
		}
		if canon, isCanon := canonicalNorm[normalizeTypeKey(val)]; isCanon {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' duplicates built-in canonical type '%s'", val, canon))
			continue
		}
		if prev, dup := seenLower[lower]; dup {
			errf("E3", "index.md", fmt.Sprintf("duplicate custom type '%s' (already declared as '%s')", val, prev))
			continue
		}
		seenLower[lower] = val
		customTypes[val] = 0
		order = append(order, val)
	}
	return order
}

func validateReservedFile(rel, base, content, fmText string, hasOpen, hasClose bool, rep *bundleReport, errf func(code, rel, msg string)) {
	if base == "index.md" {
		if rel == "index.md" {
			if !hasOpen || !hasClose {
				errf("E3", rel, "bundle-root index.md missing YAML frontmatter for okf_version and bundle")
				return
			}
			fmMap, err := parseYAMLMapping(fmText)
			if err != nil {
				errf("E3", rel, fmt.Sprintf("bundle-root index.md has invalid YAML frontmatter: %v", err))
				return
			}
			checkAllowedKeys("E3", rel, "root index.md", fmMap, allowedRootIndexKeys, errf)
			verNode, hasVer := lookupField(fmMap, "okf_version")
			verStr, verOK := scalarString(verNode)
			if !hasVer || !verOK || verStr != "0.2" {
				errf("E3", rel, `bundle-root index.md must declare okf_version: "0.2"`)
			}
			bNode, hasBundle := lookupField(fmMap, "bundle")
			bundleStr, bundleOK := scalarString(bNode)
			if !hasBundle || !bundleOK || bundleStr == "" {
				errf("E3", rel, "bundle-root index.md must declare non-empty 'bundle'")
			} else if !slugPattern.MatchString(bundleStr) {
				errf("E3", rel, fmt.Sprintf("bundle '%s' must match slug format ^[a-z0-9][a-z0-9_-]*$ for Knowledge Catalog", bundleStr))
			}
			return
		}
		if hasOpen {
			errf("E3", rel, "subdirectory index.md should not have frontmatter")
		}
		return
	}

	if base == "log.md" {
		if rel != "log.md" {
			errf("E3", rel, "reserved file log.md is only allowed at the bundle root")
			return
		}
		if hasOpen {
			errf("E3", rel, "log.md should not have frontmatter")
		}
		strippedLog := stripCodeFenceBlocks(content)
		matches := logHeadingPattern.FindAllStringSubmatch(strippedLog, -1)
		rep.LogEntries = len(matches)
		if len(matches) == 0 {
			errf("E3", rel, "log.md has no ISO 8601 date headings")
			return
		}
		prevDate := ""
		for _, m := range matches {
			d := m[1]
			if !isValidISODate(d) {
				errf("E3", rel, fmt.Sprintf("log.md date heading '%s' is not a valid YYYY-MM-DD calendar date", d))
				continue
			}
			if prevDate != "" && d > prevDate {
				errf("E3", rel, fmt.Sprintf("log.md date heading '%s' is out of reverse-chronological order (follows '%s')", d, prevDate))
			}
			prevDate = d
		}
	}
}

func checkConceptSkillBoundary(rel, content string, errf func(code, rel, msg string)) {
	if rel == "tooling/skills.md" {
		return
	}
	if strings.Contains(content, ".agents/skills") {
		errf("E8", rel, "bundle file references '.agents/skills' (skills cite the bundle one-way; only tooling/skills.md may reference .agents/skills)")
	}
}

func validateConceptFrontmatter(rel string, fmMap *yaml.Node, bodyText, dirLabel string, pIdx parsedIndex, hasIdx bool, bundleAbs, repoRoot string, now time.Time, nowDate string, diffStates map[string]diffFileState, rep *bundleReport, errf func(code, rel, msg string)) {
	// E1: Reject unknown top-level frontmatter keys.
	checkAllowedKeys("E1", rel, "frontmatter", fmMap, allowedConceptKeys, errf)

	// E2: Non-empty scalar 'type' field from canonical taxonomy or root custom types.
	typeNode, hasType := lookupField(fmMap, "type")
	typeVal, typeOK := scalarString(typeNode)
	if !hasType || !typeOK || typeVal == "" {
		errf("E2", rel, "missing or empty 'type' field")
		return
	}
	validateConceptType(rel, typeVal, rep, errf)

	// E4: House-required scalar fields: title, description, sensitivity, bundle.
	var titleVal, descVal string
	for _, field := range []string{"title", "description", "sensitivity", "bundle"} {
		n, exists := lookupField(fmMap, field)
		val, ok := scalarString(n)
		if !exists || !ok || val == "" {
			errf("E4", rel, fmt.Sprintf("missing or empty required '%s' field", field))
			continue
		}
		switch field {
		case "title":
			titleVal = val
		case "description":
			descVal = val
		}
	}

	// E7: Progressive disclosure sync: concept # H1 matches title (except type: Template),
	// and directory index.md entry description matches frontmatter description.
	if titleVal != "" && typeVal != "Template" {
		strippedBody := stripCodeFenceBlocks(bodyText)
		if m := h1HeadingPattern.FindStringSubmatch(strippedBody); len(m) < 2 {
			errf("E7", rel, fmt.Sprintf("concept body missing '# %s' H1 heading", titleVal))
		} else if h1 := strings.TrimSpace(m[1]); h1 != titleVal {
			errf("E7", rel, fmt.Sprintf("concept H1 '%s' does not match frontmatter title '%s'", h1, titleVal))
		}
	}
	if descVal != "" && hasIdx {
		if idxDesc, listed := pIdx.descriptions["/"+rel]; listed {
			if idxDesc == "" {
				errf("E7", rel, fmt.Sprintf("index entry in %s is missing '- <description>'", dirLabel))
			} else if idxDesc != descVal {
				errf("E7", rel, fmt.Sprintf("description in %s ('%s') does not match frontmatter description ('%s')", dirLabel, idxDesc, descVal))
			}
		}
	}

	// E4: Required non-empty 'tags' sequence of unique lowercase kebab-case strings.
	tagsNode, hasTags := lookupField(fmMap, "tags")
	if !hasTags || !isValidStringList(tagsNode) {
		errf("E4", rel, "missing or empty required 'tags' field")
	} else {
		seenTags := make(map[string]bool, len(tagsNode.Content))
		for _, item := range tagsNode.Content {
			tag, _ := scalarString(item)
			if !tagPattern.MatchString(tag) {
				errf("E4", rel, fmt.Sprintf("tag '%s' must be lowercase kebab-case (^[a-z0-9]+(-[a-z0-9]+)*$)", tag))
			} else {
				rep.UniqueTags[tag] = true
			}
			if seenTags[tag] {
				errf("E4", rel, fmt.Sprintf("duplicate tag '%s'", tag))
			}
			seenTags[tag] = true
		}
	}

	// E4: Validate 'bundle' slug and match against root index.md.
	if bNode, hasBundle := lookupField(fmMap, "bundle"); hasBundle {
		if bundleVal, ok := scalarString(bNode); ok && bundleVal != "" {
			if !slugPattern.MatchString(bundleVal) {
				errf("E4", rel, fmt.Sprintf("bundle '%s' must match slug format ^[a-z0-9][a-z0-9_-]*$ for Knowledge Catalog", bundleVal))
			} else if rep.RootBundle != "" && bundleVal != rep.RootBundle {
				errf("E4", rel, fmt.Sprintf("bundle '%s' does not match root index.md bundle '%s'", bundleVal, rep.RootBundle))
			}
		}
	}

	// E4: Validate 'sensitivity' enum.
	if sNode, hasSens := lookupField(fmMap, "sensitivity"); hasSens {
		if sensVal, ok := scalarString(sNode); ok && sensVal != "" {
			if !allowedSensitivities[sensVal] {
				errf("E4", rel, fmt.Sprintf("invalid sensitivity '%s' (expected: public|internal|confidential|restricted)", sensVal))
			} else {
				rep.SensitivityCounts[sensVal]++
			}
		}
	}

	// E4: Reject legacy v0.1 'timestamp' key.
	if _, hasLegacyTS := lookupField(fmMap, "timestamp"); hasLegacyTS {
		errf("E4", rel, "legacy 'timestamp' field is not allowed; use 'generated: { by, at }'")
	}

	// E4: Validate required 'generated: { by, at }'.
	var genTime time.Time
	var hasValidGenTime bool
	var genAtStr string
	if genNode, hasGen := lookupField(fmMap, "generated"); hasGen {
		rep.WithGenerated++
		if genNode.Kind == yaml.MappingNode {
			checkAllowedKeys("E4", rel, "generated", genNode, allowedActorEventKeys, errf)
		}
		genBy, genAt, ok := parseActorEvent(genNode)
		if !ok {
			errf("E4", rel, "'generated' field must include non-empty 'by' and 'at'")
		} else {
			if !actorPattern.MatchString(genBy) {
				errf("E4", rel, fmt.Sprintf("generated.by '%s' must match actor format 'human:<id>', 'agent:<id>', 'process:<name>', or '<agent>/<model>'", genBy))
			} else {
				switch {
				case strings.HasPrefix(genBy, "human:"):
					rep.GeneratedActors["human"]++
				case strings.HasPrefix(genBy, "process:"):
					rep.GeneratedActors["process"]++
				default:
					rep.GeneratedActors["agent"]++
				}
			}
			if !isValidISOTimestamp(genAt) {
				errf("E4", rel, fmt.Sprintf("generated.at '%s' must be a valid ISO-8601 calendar date/timestamp (YYYY-MM-DD or YYYY-MM-DDTHH:MM:SSZ)", genAt))
			} else if t, perr := parseISOTimeStart(genAt); perr == nil {
				genTime = t
				hasValidGenTime = true
				genAtStr = genAt
			}
		}
	} else {
		errf("E4", rel, "missing required 'generated: { by, at }' field")
	}

	// E4: Validate optional 'verified' (single { by, at } mapping or non-empty sequence of { by, at } mappings).
	var latestVerTime time.Time
	var latestVerAtStr string
	verNode, hasVer := lookupField(fmMap, "verified")
	if hasVer {
		rep.WithVerified++
		events, validShape := parseVerifiedEvents(rel, verNode, errf)
		if !validShape || len(events) == 0 {
			errf("E4", rel, "'verified' entry must include non-empty 'by' and 'at'")
		} else {
			hasHuman := false
			allValid := true
			var prevVerStart time.Time
			var prevVerAtStr string
			for _, ev := range events {
				if ev.by == "" || ev.at == "" {
					errf("E4", rel, "'verified' entry must include non-empty 'by' and 'at'")
					allValid = false
					continue
				}
				if !actorPattern.MatchString(ev.by) {
					errf("E4", rel, fmt.Sprintf("verified.by '%s' must match actor format 'human:<id>', 'agent:<id>', 'process:<name>', or '<agent>/<model>'", ev.by))
					allValid = false
				}
				if !isValidISOTimestamp(ev.at) {
					errf("E4", rel, fmt.Sprintf("verified.at '%s' must be a valid ISO-8601 calendar date/timestamp (YYYY-MM-DD or YYYY-MM-DDTHH:MM:SSZ)", ev.at))
					allValid = false
				} else if vt, perr := parseISOTimeEnd(ev.at); perr == nil {
					if prevVerAtStr != "" && vt.Before(prevVerStart) {
						errf("E4", rel, fmt.Sprintf("verified entry '%s' is out of chronological order (follows '%s')", ev.at, prevVerAtStr))
						allValid = false
					}
					if vs, serr := parseISOTimeStart(ev.at); serr == nil {
						if prevVerAtStr == "" || !vs.Before(prevVerStart) {
							prevVerStart = vs
							prevVerAtStr = ev.at
						}
					}
					if latestVerAtStr == "" || vt.After(latestVerTime) {
						latestVerTime = vt
						latestVerAtStr = ev.at
					}
				}
				if strings.HasPrefix(ev.by, "human:") {
					hasHuman = true
				}
			}
			if allValid {
				if hasHuman {
					rep.HumanVerified++
				} else {
					rep.MachineVerified++
				}
				if hasValidGenTime && latestVerAtStr != "" && latestVerTime.Before(genTime) {
					errf("E4", rel, fmt.Sprintf("latest verified.at '%s' is earlier than generated.at '%s' (cannot be verified before creation)", latestVerAtStr, genAtStr))
				}
			} else {
				latestVerAtStr = ""
			}
		}
	}

	// Track last change baseline across generated.at and sources[].last_modified.
	lastChangeTime := genTime
	lastChangeLabel := fmt.Sprintf("generated.at '%s'", genAtStr)
	hasLastChange := hasValidGenTime

	// E5: Validate optional 'resource' path.
	if resNode, hasRes := lookupField(fmMap, "resource"); hasRes {
		rep.WithResource++
		resVal, ok := scalarString(resNode)
		if !ok || resVal == "" {
			errf("E5", rel, fmt.Sprintf("declared resource '%s' does not exist in repo", resVal))
		} else {
			target := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(resVal)))
			if strings.Contains(resVal, "..") || !isWithinDir(repoRoot, target) {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' escapes repo root", resVal))
			} else if _, statErr := os.Stat(target); statErr != nil {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' does not exist in repo", resVal))
			} else if !isWithinDirResolved(repoRoot, target) {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' escapes repo root", resVal))
			}
		}
	}

	// E5: Validate optional 'sources' provenance list.
	_, hasSrc := lookupField(fmMap, "sources")
	if srcNode, ok := lookupField(fmMap, "sources"); ok {
		rep.WithSources++
		srcModTime, srcModStr := validateSources(rel, srcNode, bundleAbs, repoRoot, rep, errf)
		if srcModStr != "" && (!hasLastChange || srcModTime.After(lastChangeTime)) {
			lastChangeTime = srcModTime
			lastChangeLabel = fmt.Sprintf("sources.last_modified '%s'", srcModStr)
			hasLastChange = true
		}
	}

	// E5: Validate optional 'usage_window: { from, to }'.
	if uwNode, hasUW := lookupField(fmMap, "usage_window"); hasUW {
		if !hasSrc {
			errf("E5", rel, "'usage_window' requires 'sources' to be present")
		}
		if uwNode.Kind != yaml.MappingNode {
			errf("E5", rel, "'usage_window' must be a mapping with 'from' and 'to'")
		} else {
			checkAllowedKeys("E5", rel, "usage_window", uwNode, allowedUsageWindowKeys, errf)
			fromNode, hasFrom := lookupField(uwNode, "from")
			toNode, hasTo := lookupField(uwNode, "to")
			fromVal, fromOK := scalarDateOrString(fromNode)
			toVal, toOK := scalarDateOrString(toNode)
			if !hasFrom || !fromOK || !isValidISOTimestamp(fromVal) || !hasTo || !toOK || !isValidISOTimestamp(toVal) {
				errf("E5", rel, "'usage_window' must include valid ISO-8601 'from' and 'to' dates/timestamps")
			} else {
				fromT, ferr := parseISOTimeStart(fromVal)
				toT, terr := parseISOTimeEnd(toVal)
				if ferr == nil && terr == nil && fromT.After(toT) {
					errf("E5", rel, fmt.Sprintf("usage_window 'from' (%s) must not be later than 'to' (%s)", fromVal, toVal))
				}
			}
		}
	}

	// E6: Lifecycle 'status' check, verification-vs-last-change gate for 'stable', and diff-based freshness.
	var stVal string
	stNode, hasStatus := lookupField(fmMap, "status")
	if hasStatus {
		rep.WithStatus++
		var ok bool
		stVal, ok = scalarString(stNode)
		if !ok || stVal == "" {
			errf("E6", rel, "unknown status value '' (expected: draft|stable|deprecated)")
		} else {
			switch stVal {
			case "draft":
				rep.DraftCount++
			case "deprecated":
				rep.DeprecatedCount++
			case "stable":
				rep.StableCount++
			default:
				errf("E6", rel, fmt.Sprintf("unknown status value '%s' (expected: draft|stable|deprecated)", stVal))
			}
		}
	} else {
		rep.StableCount++
	}

	if latestVerAtStr != "" && hasLastChange {
		if latestVerTime.Before(lastChangeTime) {
			rep.PendingReverifyCount++
		} else {
			rep.VerifiedCurrentCount++
		}
	}
	if stVal == "stable" || !hasStatus {
		if !hasVer {
			errf("E6", rel, "status cannot be 'stable' without 'verified' field; verify or set 'status: draft'")
		} else if latestVerAtStr != "" && hasLastChange && latestVerTime.Before(lastChangeTime) {
			errf("E6", rel, fmt.Sprintf("status cannot be 'stable' when latest verified.at '%s' predates %s; re-verify or set 'status: draft'", latestVerAtStr, lastChangeLabel))
		}
	}

	if diffState, inDiff := diffStates[rel]; inDiff {
		rep.DiffConceptsChecked++
		floorDate := diffState.minDate
		if floorDate == "" || floorDate > nowDate {
			floorDate = nowDate
		}
		if diffState.added {
			if hasValidGenTime && len(genAtStr) >= 10 {
				if genAtStr[:10] < floorDate {
					errf("E6", rel, fmt.Sprintf("newly added concept in diff has stale generated.at '%s' (must be >= %s)", genAtStr, floorDate))
				}
			}
		} else if (stVal == "stable" || !hasStatus) && hasVer && latestVerAtStr != "" && len(latestVerAtStr) >= 10 {
			if !isVerifiedFreshForDiff(latestVerAtStr, latestVerTime, nowDate, floorDate, diffState) {
				errf("E6", rel, fmt.Sprintf("concept modified in diff with status 'stable' must update 'verified.at' (currently '%s') or set 'status: draft'", latestVerAtStr))
			}
		}
	}

	// E6: Lifecycle 'stale_after' check.
	if staleNode, hasStale := lookupField(fmMap, "stale_after"); hasStale {
		staleVal, ok := scalarDateOrString(staleNode)
		switch {
		case !ok || !isValidISOTimestamp(staleVal):
			errf("E6", rel, fmt.Sprintf("stale_after '%s' must be a valid YYYY-MM-DD calendar date or YYYY-MM-DDTHH:MM:SSZ timestamp", staleVal))
		case isValidISODate(staleVal):
			if nowDate >= staleVal {
				rep.StaleCount++
				errf("E6", rel, fmt.Sprintf("content is STALE (stale_after: %s)", staleVal))
			}
		default:
			if staleT, err := parseISOTimeStart(staleVal); err == nil && !now.UTC().Before(staleT) {
				rep.StaleCount++
				errf("E6", rel, fmt.Sprintf("content is STALE (stale_after: %s)", staleVal))
			}
		}
	}
}

func isVerifiedFreshForDiff(latestVerAtStr string, latestVerTime time.Time, nowDate, floorDate string, diffState diffFileState) bool {
	verDate := latestVerAtStr[:10]
	if !diffState.hasBaseInfo {
		return verDate >= nowDate
	}
	if !diffState.baseHasVerified || len(diffState.baseLatestVerAtStr) < 10 {
		return verDate >= floorDate
	}
	baseVerDate := diffState.baseLatestVerAtStr[:10]
	if verDate < baseVerDate || latestVerTime.Before(diffState.baseLatestVerTime) {
		return false
	}
	return latestVerTime.After(diffState.baseLatestVerTime)
}

func validateConceptType(rel, typeVal string, rep *bundleReport, errf func(code, rel, msg string)) {
	if canonicalTypes[typeVal] {
		rep.TypeCounts[typeVal]++
		return
	}
	if _, isCustom := rep.CustomTypes[typeVal]; isCustom {
		rep.CustomTypes[typeVal]++
		rep.TypeCounts[typeVal]++
		return
	}
	if canon, isAlias := resolveTypeAlias(typeVal); isAlias {
		errf("E2", rel, fmt.Sprintf("type '%s' is an alias; use canonical type '%s'", typeVal, canon))
		return
	}
	// Separator- and case-insensitive fallback against canonical and custom
	// types (e.g. "standard" -> "Standard", "Type-Script" -> "TypeScript",
	// "DesignSpec" -> "Design-Spec") so authors get a "did you mean" hint
	// without growing typeAliases for every separator permutation.
	norm := normalizeTypeKey(typeVal)
	for k := range canonicalTypes {
		if normalizeTypeKey(k) == norm {
			errf("E2", rel, fmt.Sprintf("unknown type '%s' (did you mean '%s'?)", typeVal, k))
			return
		}
	}
	for k := range rep.CustomTypes {
		if normalizeTypeKey(k) == norm {
			errf("E2", rel, fmt.Sprintf("unknown type '%s' (did you mean custom type '%s'?)", typeVal, k))
			return
		}
	}
	errf("E2", rel, fmt.Sprintf("unknown type '%s' (not in canonical taxonomy or root index.md 'types')", typeVal))
}

func validateSources(rel string, srcNode *yaml.Node, bundleAbs, repoRoot string, rep *bundleReport, errf func(code, rel, msg string)) (time.Time, string) {
	if srcNode.Kind != yaml.SequenceNode || len(srcNode.Content) == 0 {
		errf("E5", rel, "sources must be a non-empty list of provenance entries with 'resource'")
		return time.Time{}, ""
	}
	var latestModTime time.Time
	var latestModStr string
	missing := 0
	for _, item := range srcNode.Content {
		if item.Kind != yaml.MappingNode {
			missing++
			continue
		}
		checkAllowedKeys("E5", rel, "sources entry", item, allowedSourceKeys, errf)
		rNode, hasR := lookupField(item, "resource")
		rVal, rOK := scalarString(rNode)
		if !hasR || !rOK || rVal == "" {
			missing++
		} else {
			rep.SourceEntries++
			switch {
			case strings.HasPrefix(rVal, "http://") || strings.HasPrefix(rVal, "https://"):
				rep.ExternalSources++
				if !isValidHTTPURL(rVal) {
					errf("E5", rel, fmt.Sprintf("sources resource URL '%s' is invalid", rVal))
				}
			case strings.HasPrefix(rVal, "/"):
				rep.InternalSources++
				target := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(rVal)))
				if strings.Contains(rVal, "..") || !isRegularFile(target) || !isWithinDirResolved(bundleAbs, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' does not resolve in bundle", rVal))
				}
			default:
				rep.InternalSources++
				target := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(rVal)))
				if strings.Contains(rVal, "..") || !isWithinDir(repoRoot, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' escapes repo root", rVal))
				} else if _, statErr := os.Stat(target); statErr != nil {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' does not exist in repo", rVal))
				} else if !isWithinDirResolved(repoRoot, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' escapes repo root", rVal))
				}
			}
		}

		for _, optStrField := range []string{"id", "title", "author"} {
			if fNode, exists := lookupField(item, optStrField); exists {
				if fVal, ok := scalarString(fNode); !ok || fVal == "" {
					errf("E5", rel, fmt.Sprintf("sources '%s' must be a non-empty string", optStrField))
				}
			}
		}
		if ucNode, exists := lookupField(item, "usage_count"); exists {
			if !isNonNegativeIntScalar(ucNode) {
				errf("E5", rel, "sources 'usage_count' must be a non-negative integer")
			}
		}
		if lmNode, exists := lookupField(item, "last_modified"); exists {
			if lmVal, ok := scalarDateOrString(lmNode); !ok || !isValidISOTimestamp(lmVal) {
				errf("E5", rel, fmt.Sprintf("sources 'last_modified' '%s' must be a valid ISO-8601 date/timestamp", lmVal))
			} else if lmTime, perr := parseISOTimeStart(lmVal); perr == nil {
				if latestModStr == "" || lmTime.After(latestModTime) {
					latestModTime = lmTime
					latestModStr = lmVal
				}
			}
		}
	}
	if missing > 0 {
		errf("E5", rel, fmt.Sprintf("%d sources entry/entries missing 'resource' field", missing))
	}
	return latestModTime, latestModStr
}
