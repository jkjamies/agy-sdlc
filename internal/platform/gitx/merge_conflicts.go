package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

func recordMarkerlessConflicts(ctx context.Context, prep Repo, headSHA, baseSHA string, conflicts []string, markerSizes map[string]int, headTree, baseTree map[string]string) (map[string]MarkerlessConflict, error) {
	marked, err := prep.conflictMarkers(ctx, headSHA, baseSHA, conflicts, markerSizes, nil, false)
	if err != nil {
		return nil, err
	}
	markedSet := make(map[string]bool, len(marked))
	for _, p := range marked {
		markedSet[p] = true
	}
	var out map[string]MarkerlessConflict
	for _, p := range conflicts {
		if markedSet[p] {
			continue
		}
		prepEntry, err := prep.workTreeEntry(ctx, p)
		if err != nil {
			return nil, err
		}
		mc := MarkerlessConflict{PrepEntry: prepEntry}
		headOID, baseOID := entryOID(headTree[p]), entryOID(baseTree[p])
		if headOID != "" && headOID != baseOID {
			mc.HeadOID = headOID
		}
		if out == nil {
			out = map[string]MarkerlessConflict{}
		}
		out[p] = mc
	}
	return out, nil
}

func recordConflictSeparators(ctx context.Context, prep Repo, headSHA, baseSHA string, conflicts []string, markerSizes map[string]int, markerless map[string]MarkerlessConflict) (map[string]ConflictSeparator, error) {
	if len(conflicts) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(filepath.Clean(prep.WorkTree))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out map[string]ConflictSeparator
	for _, p := range conflicts {
		if _, isMarkerless := markerless[p]; isMarkerless {
			continue
		}
		cleanRel, err := cleanMergeRel(p)
		if err != nil {
			return nil, err
		}
		data, _, ok, err := readRegularInRoot(ctx, root, cleanRel)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		width := markerSizes[p]
		if width <= 0 {
			width = 7
		}
		var parentData [2][]byte
		for idx, rev := range [2]string{headSHA, baseSHA} {
			if rev == "" {
				continue
			}
			parentData[idx], err = prep.Blob(ctx, rev, p)
			if err != nil {
				return nil, err
			}
		}
		spec, hasConflictSep := analyzeConflictSeparators(data, parentData[0], parentData[1], width)
		if !hasConflictSep {
			continue
		}
		if out == nil {
			out = map[string]ConflictSeparator{}
		}
		out[p] = spec
	}
	return out, nil
}

func entryOID(entry string) string {
	if strings.HasPrefix(entry, "other:") {
		return ""
	}
	_, oid, ok := strings.Cut(entry, ":")
	if !ok {
		return ""
	}
	return oid
}

// ConflictMarkers checks paths in r.WorkTree (such as merge-conflicted and
// changed files) for unresolved 3-way conflict markers not already present at
// headSHA or baseSHA, without flagging whitespace issues.
func (r Repo) ConflictMarkers(ctx context.Context, headSHA, baseSHA string, paths []string) ([]string, error) {
	return r.conflictMarkers(ctx, headSHA, baseSHA, paths, nil, nil, true)
}

// ConflictMarkersWithSeparators checks paths in r.WorkTree for unresolved
// 3-way conflict markers not already present at headSHA or baseSHA, plus
// leftover conflict-introduced separator lines matching sepBaselines.
func (r Repo) ConflictMarkersWithSeparators(ctx context.Context, headSHA, baseSHA string, paths []string, sepBaselines map[string][]ConflictSeparator) ([]string, error) {
	return r.conflictMarkers(ctx, headSHA, baseSHA, paths, nil, sepBaselines, true)
}

func (r Repo) conflictMarkers(ctx context.Context, headSHA, baseSHA string, paths []string, prepSizes map[string]int, sepBaselines map[string][]ConflictSeparator, checkHeadAttrs bool) ([]string, error) {
	seen := map[string]bool{}
	var cleanPaths []string
	for _, p := range paths {
		if p != "" && !seen[p] {
			seen[p] = true
			cleanPaths = append(cleanPaths, p)
		}
	}
	if len(cleanPaths) == 0 {
		return nil, nil
	}
	sort.Strings(cleanPaths)
	if checkHeadAttrs && prepSizes == nil && headSHA != "" {
		headSizes, err := r.conflictMarkerSizesAt(ctx, headSHA, cleanPaths)
		if err != nil {
			return nil, err
		}
		for _, p := range cleanPaths {
			if headSizes[p] <= 0 {
				headSizes[p] = 7
			}
		}
		prepSizes = headSizes
	}
	sizes, err := r.conflictMarkerSizes(ctx, cleanPaths)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Clean(r.WorkTree))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var hits []string
	for _, p := range cleanPaths {
		cleanRel, err := cleanMergeRel(p)
		if err != nil {
			return nil, err
		}
		data, _, ok, err := readRegularInRoot(ctx, root, cleanRel)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		prepSize := prepSizes[p]
		if prepSize > 0 {
			unresolved, err := r.hasUnresolvedMarkers(ctx, headSHA, baseSHA, p, data, prepSize)
			if err != nil {
				return nil, err
			}
			if unresolved {
				hits = append(hits, p)
				continue
			}
		}
		curSize := sizes[p]
		if curSize <= 0 {
			curSize = 7
		}
		if prepSize <= 0 || curSize != prepSize {
			unresolved, err := r.hasUnresolvedMarkers(ctx, headSHA, baseSHA, p, data, curSize)
			if err != nil {
				return nil, err
			}
			if unresolved {
				hits = append(hits, p)
				continue
			}
		}
		for _, spec := range sepBaselines[p] {
			sepWidth := spec.MarkerSize
			if sepWidth <= 0 {
				sepWidth = prepSize
			}
			if sepWidth <= 0 {
				sepWidth = curSize
			}
			if hasLeftoverSeparator(data, sepWidth, spec) {
				hits = append(hits, p)
				break
			}
		}
	}
	return hits, nil
}

func (r Repo) hasUnresolvedMarkers(ctx context.Context, headSHA, baseSHA, p string, data []byte, markerSize int) (bool, error) {
	markers := extractMarkerLines(data, markerSize)
	if len(markers) == 0 {
		return false, nil
	}
	allowed := map[string]bool{}
	for _, rev := range []string{headSHA, baseSHA} {
		if rev == "" {
			continue
		}
		prev, err := r.Blob(ctx, rev, p)
		if err != nil {
			return false, err
		}
		for _, m := range extractMarkerLines(prev, markerSize) {
			allowed[m] = true
		}
	}
	for _, m := range markers {
		if !allowed[m] {
			return true, nil
		}
	}
	return false, nil
}

// UnresolvedConflicts reports paths in r.WorkTree that still carry 3-way
// conflict markers (markers) and non-protected markerless conflicted paths
// from prep whose working-tree state still matches their unresolved post-merge
// or head-side content (markerless).
func (r Repo) UnresolvedConflicts(ctx context.Context, headSHA, baseSHA string, prep MergePrep, paths []string) (markers, markerless []string, err error) {
	markers, err = r.conflictMarkers(ctx, headSHA, baseSHA, paths, prep.ConflictMarkerSizes, singleSeparatorBaselines(prep.ConflictSeparators), false)
	if err != nil || len(prep.MarkerlessConflicts) == 0 {
		return markers, nil, err
	}
	markedSet := make(map[string]bool, len(markers))
	for _, p := range markers {
		markedSet[p] = true
	}
	keys := make([]string, 0, len(prep.MarkerlessConflicts))
	for p := range prep.MarkerlessConflicts {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		if markedSet[p] {
			continue
		}
		mc := prep.MarkerlessConflicts[p]
		got, err := r.workTreeEntry(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		samePrep := got == mc.PrepEntry
		sameHead := mc.HeadOID != "" && entryOID(got) == mc.HeadOID
		isSpecial := strings.HasPrefix(got, "other:")
		if samePrep || sameHead || isSpecial {
			markerless = append(markerless, p)
		}
	}
	return markers, markerless, nil
}

func (r Repo) conflictMarkerSizes(ctx context.Context, paths []string) (map[string]int, error) {
	return r.checkAttrMarkerSizes(ctx, proc.CleanEnv(safeEnv...), paths, false)
}

func (r Repo) conflictMarkerSizesAt(ctx context.Context, rev string, paths []string) (map[string]int, error) {
	if len(paths) == 0 || rev == "" {
		return map[string]int{}, nil
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(r.GitDir), "attr-index-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	env := proc.CleanEnv(append(append([]string{}, safeEnv...), "GIT_INDEX_FILE="+filepath.Join(tmpDir, "index"))...)
	if _, err := run(ctx, env, "--git-dir="+r.GitDir, "read-tree", rev); err != nil {
		return nil, err
	}
	return r.checkAttrMarkerSizes(ctx, env, paths, true)
}

func (r Repo) checkAttrMarkerSizes(ctx context.Context, env []string, paths []string, cached bool) (map[string]int, error) {
	sizes := map[string]int{}
	if len(paths) == 0 {
		return sizes, nil
	}
	stdin := []byte(strings.Join(paths, "\x00") + "\x00")
	args := []string{"-C", r.WorkTree, "--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree, "check-attr"}
	if cached {
		args = append(args, "--cached")
	}
	args = append(args, "--stdin", "-z", "conflict-marker-size")
	out, err := runInput(ctx, env, stdin, args...)
	if err != nil {
		return nil, err
	}
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		if n, err := strconv.Atoi(fields[i+2]); err == nil && n > 0 {
			sizes[fields[i]] = n
		}
	}
	return sizes, nil
}

func extractMarkerLines(data []byte, markerSize int) []string {
	if markerSize <= 0 {
		markerSize = 7
	}
	var markers []string
	var sawOpen, sawSep, sawClose bool
	var sepLines []string
	for _, raw := range bytes.Split(data, []byte("\n")) {
		line := string(bytes.TrimSuffix(raw, []byte("\r")))
		switch {
		case matchMarkerLine(line, '<', markerSize, true):
			sawOpen = true
			markers = append(markers, line)
		case matchMarkerLine(line, '|', markerSize, true):
			markers = append(markers, line)
		case matchMarkerLine(line, '=', markerSize, false):
			sawSep = true
			sepLines = append(sepLines, line)
		case matchMarkerLine(line, '>', markerSize, true):
			sawClose = true
			markers = append(markers, line)
		}
	}
	if sawSep && (sawOpen || sawClose) {
		markers = append(markers, sepLines...)
	}
	return markers
}

func analyzeConflictSeparators(prepData, headData, baseData []byte, markerSize int) (ConflictSeparator, bool) {
	if markerSize <= 0 {
		markerSize = 7
	}
	prepLines := splitLines(prepData)
	headLines := splitLines(headData)
	baseLines := splitLines(baseData)

	allowedMarkers := map[string]bool{}
	for _, lines := range [][]string{headLines, baseLines} {
		for _, line := range lines {
			if matchMarkerLine(line, '<', markerSize, true) || matchMarkerLine(line, '>', markerSize, true) {
				allowedMarkers[line] = true
			}
		}
	}

	spec := ConflictSeparator{MarkerSize: markerSize}
	headCount := recordParentSeparatorContexts(headLines, markerSize, &spec)
	baseCount := recordParentSeparatorContexts(baseLines, markerSize, &spec)

	outside := 0
	insideParent := 0
	conflictSeps := 0
	depth := 0
	hunkStart := -1
	seenHunk := map[SeparatorContext]bool{}
	for i, line := range prepLines {
		isOpen := matchMarkerLine(line, '<', markerSize, true) && !allowedMarkers[line]
		isClose := matchMarkerLine(line, '>', markerSize, true) && !allowedMarkers[line]
		switch {
		case isOpen:
			if depth == 0 {
				hunkStart = i
			}
			depth++
		case isClose:
			if depth == 0 {
				continue
			}
			depth--
			if depth == 0 {
				hunk := prepLines[hunkStart+1 : i]
				var sepIndices []int
				for j, hl := range hunk {
					if isExactSeparatorLine(hl, markerSize) {
						sepIndices = append(sepIndices, j)
					}
				}
				if len(sepIndices) > 0 {
					conflictSeps++
					insideParent += len(sepIndices) - 1
					if sepIdx, ok := findHunkSeparator(hunk, sepIndices, headLines, baseLines); ok {
						h := hunkSeparatorContext(prepLines, hunkStart, i, sepIdx)
						if !seenHunk[h] {
							seenHunk[h] = true
							spec.Hunks = append(spec.Hunks, h)
						}
					}
				}
				hunkStart = -1
			}
		case depth == 0 && isExactSeparatorLine(line, markerSize):
			outside++
			addParentSeparatorContext(&spec, separatorContextAt(prepLines, i))
		}
	}
	if conflictSeps == 0 {
		return ConflictSeparator{}, false
	}
	spec.MaxParentLines = max(outside+insideParent, headCount, baseCount)
	return spec, true
}

// NewHashedConflictSeparator builds a hashed ConflictSeparator from persisted
// checkpoint metadata, reconstructing the parent lookup sets from parents.
func NewHashedConflictSeparator(markerSize, maxParentLines int, hunks, parents []SeparatorContext) ConflictSeparator {
	spec := ConflictSeparator{
		MarkerSize:     markerSize,
		MaxParentLines: maxParentLines,
		Hashed:         true,
	}
	if len(hunks) > 0 {
		seenHunk := make(map[SeparatorContext]bool, len(hunks))
		spec.Hunks = make([]SeparatorContext, 0, len(hunks))
		for _, h := range hunks {
			if !seenHunk[h] {
				seenHunk[h] = true
				spec.Hunks = append(spec.Hunks, h)
			}
		}
	}
	for _, pc := range parents {
		addParentSeparatorContext(&spec, pc)
	}
	return spec
}

// HashedSnapshot returns a copy of c with every non-empty neighbor line
// replaced by its lowercase hex SHA-256 digest so checkpoints never persist raw
// repository lines. Already-hashed snapshots are cloned without re-hashing.
func (c ConflictSeparator) HashedSnapshot() ConflictSeparator {
	hunks := make([]SeparatorContext, len(c.Hunks))
	for i, h := range c.Hunks {
		if c.Hashed {
			hunks[i] = h
		} else {
			hunks[i] = hashSeparatorContext(h)
		}
	}
	parents := make([]SeparatorContext, len(c.Parents))
	for i, pc := range c.Parents {
		if c.Hashed {
			parents[i] = pc
		} else {
			parents[i] = hashSeparatorContext(pc)
		}
	}
	return NewHashedConflictSeparator(c.MarkerSize, c.MaxParentLines, hunks, parents)
}

// AdaptForBase returns a copy of c updated for an upstream base change from
// oldBaseData to newBaseData by recording separator contexts from newBaseData
// as parent contexts and absorbing exact-width separator lines whose heading
// line (Before) was added or replaced in newBaseData compared to oldBaseData,
// without inflating MaxParentLines when only neighboring body text changes.
func (c ConflictSeparator) AdaptForBase(oldBaseData, newBaseData []byte) ConflictSeparator {
	out := ConflictSeparator{
		MarkerSize:     c.MarkerSize,
		MaxParentLines: c.MaxParentLines,
		Hunks:          slices.Clone(c.Hunks),
		Hashed:         c.Hashed,
	}
	for _, pc := range c.Parents {
		addParentSeparatorContext(&out, pc)
	}
	width := normalizedMarkerSize(out.MarkerSize)
	oldLines := splitLines(oldBaseData)
	oldHeadingCounts := map[string]int{}
	for i, line := range oldLines {
		if !isExactSeparatorLine(line, width) {
			continue
		}
		oldHeadingCounts[separatorHeadingKey(separatorContextAt(oldLines, i))]++
	}
	newLines := splitLines(newBaseData)
	newCount := 0
	added := 0
	for i, line := range newLines {
		if !isExactSeparatorLine(line, width) {
			continue
		}
		newCount++
		rawSC := separatorContextAt(newLines, i)
		key := separatorHeadingKey(rawSC)
		if oldHeadingCounts[key] > 0 {
			oldHeadingCounts[key]--
		} else {
			added++
		}
		sc := rawSC
		if out.Hashed {
			sc = hashSeparatorContext(rawSC)
		}
		addParentSeparatorContext(&out, sc)
	}
	out.MaxParentLines += added
	out.MaxParentLines = max(out.MaxParentLines, newCount)
	return out
}

func separatorHeadingKey(sc SeparatorContext) string {
	if !sc.HasBefore {
		return ""
	}
	return strings.TrimSpace(sc.Before)
}

// CombineConflictSeparators merges prior checkpoint separator baselines with
// newer baselines for the same path. Baselines with the same normalized marker
// width are merged (preserving both hunk sets without letting a leftover
// separator in the prior seed commit enter Parents), while distinct marker
// widths are preserved as separate entries sorted by MarkerSize.
func CombineConflictSeparators(prior, newer []ConflictSeparator) []ConflictSeparator {
	byWidth := make(map[int]ConflictSeparator, len(prior)+len(newer))
	add := func(spec ConflictSeparator) {
		width := normalizedMarkerSize(spec.MarkerSize)
		if existing, ok := byWidth[width]; ok {
			byWidth[width] = combineSameWidthSeparator(existing, spec)
			return
		}
		hashed := spec.HashedSnapshot()
		hashed.MarkerSize = width
		byWidth[width] = hashed
	}
	for _, spec := range prior {
		add(spec)
	}
	for _, spec := range newer {
		add(spec)
	}
	if len(byWidth) == 0 {
		return nil
	}
	widths := make([]int, 0, len(byWidth))
	for w := range byWidth {
		widths = append(widths, w)
	}
	sort.Ints(widths)
	out := make([]ConflictSeparator, 0, len(widths))
	for _, w := range widths {
		out = append(out, byWidth[w])
	}
	return out
}

func combineSameWidthSeparator(prior, newer ConflictSeparator) ConflictSeparator {
	p := prior.HashedSnapshot()
	n := newer.HashedSnapshot()
	width := normalizedMarkerSize(p.MarkerSize)
	hunks := make([]SeparatorContext, 0, len(p.Hunks)+len(n.Hunks))
	hunks = append(hunks, p.Hunks...)
	hunks = append(hunks, n.Hunks...)
	out := NewHashedConflictSeparator(width, p.MaxParentLines, hunks, p.Parents)
	for _, rawPC := range newer.Parents {
		blankBefore := !rawPC.HasBefore || strings.TrimSpace(rawPC.Before) == ""
		pc := rawPC
		if !newer.Hashed {
			pc = hashSeparatorContext(rawPC)
		}
		if matchesConflictSeparator(pc, blankBefore, p) {
			continue
		}
		addParentSeparatorContext(&out, pc)
	}
	return out
}

func normalizedMarkerSize(n int) int {
	if n <= 0 {
		return 7
	}
	return n
}

func singleSeparatorBaselines(src map[string]ConflictSeparator) map[string][]ConflictSeparator {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]ConflictSeparator, len(src))
	for p, spec := range src {
		out[p] = []ConflictSeparator{spec}
	}
	return out
}

func hashSeparatorLine(line string) string {
	if line == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:])
}

func hashSeparatorContext(sc SeparatorContext) SeparatorContext {
	return SeparatorContext{
		Before:    hashSeparatorLine(sc.Before),
		HasBefore: sc.HasBefore,
		After:     hashSeparatorLine(sc.After),
		HasAfter:  sc.HasAfter,
	}
}

func hasLeftoverSeparator(data []byte, markerSize int, spec ConflictSeparator) bool {
	if markerSize <= 0 {
		markerSize = 7
	}
	lines := splitLines(data)
	count := 0
	for i, line := range lines {
		if !isExactSeparatorLine(line, markerSize) {
			continue
		}
		count++
		rawSC := separatorContextAt(lines, i)
		blankBefore := !rawSC.HasBefore || strings.TrimSpace(rawSC.Before) == ""
		sc := rawSC
		if spec.Hashed {
			sc = hashSeparatorContext(rawSC)
		}
		if matchesConflictSeparator(sc, blankBefore, spec) {
			return true
		}
	}
	return count > spec.MaxParentLines
}

func matchesConflictSeparator(sc SeparatorContext, blankBefore bool, spec ConflictSeparator) bool {
	if spec.parentPairs[sc] {
		return false
	}
	for _, h := range spec.Hunks {
		if sc == h {
			return true
		}
		if h.HasBefore && h.Before != "" && sc.HasBefore && sc.Before == h.Before && !spec.parentBefore[sc.Before] {
			return true
		}
		if h.HasAfter && h.After != "" && sc.HasAfter && sc.After == h.After && blankBefore && !spec.parentAfter[sc.After] {
			return true
		}
	}
	return false
}

func recordParentSeparatorContexts(lines []string, markerSize int, spec *ConflictSeparator) int {
	count := 0
	for i, line := range lines {
		if !isExactSeparatorLine(line, markerSize) {
			continue
		}
		count++
		addParentSeparatorContext(spec, separatorContextAt(lines, i))
	}
	return count
}

func addParentSeparatorContext(spec *ConflictSeparator, sc SeparatorContext) {
	if spec.parentPairs[sc] {
		return
	}
	if sc.HasBefore {
		if spec.parentBefore == nil {
			spec.parentBefore = map[string]bool{}
		}
		spec.parentBefore[sc.Before] = true
	}
	if sc.HasAfter {
		if spec.parentAfter == nil {
			spec.parentAfter = map[string]bool{}
		}
		spec.parentAfter[sc.After] = true
	}
	if spec.parentPairs == nil {
		spec.parentPairs = map[SeparatorContext]bool{}
	}
	spec.parentPairs[sc] = true
	spec.Parents = append(spec.Parents, sc)
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	raw := bytes.Split(data, []byte("\n"))
	if len(raw[len(raw)-1]) == 0 {
		raw = raw[:len(raw)-1]
	}
	lines := make([]string, len(raw))
	for i, line := range raw {
		lines[i] = string(bytes.TrimSuffix(line, []byte("\r")))
	}
	return lines
}

func separatorContextAt(lines []string, idx int) SeparatorContext {
	var sc SeparatorContext
	if idx > 0 {
		sc.Before = lines[idx-1]
		sc.HasBefore = true
	}
	if idx+1 < len(lines) {
		sc.After = lines[idx+1]
		sc.HasAfter = true
	}
	return sc
}

func hunkSeparatorContext(prepLines []string, hunkStart, hunkEnd, sepIdx int) SeparatorContext {
	var sc SeparatorContext
	hunkLen := hunkEnd - hunkStart - 1
	if sepIdx > 0 {
		sc.Before = prepLines[hunkStart+sepIdx]
		sc.HasBefore = true
	} else if hunkStart > 0 {
		sc.Before = prepLines[hunkStart-1]
		sc.HasBefore = true
	}
	if sepIdx+1 < hunkLen {
		sc.After = prepLines[hunkStart+2+sepIdx]
		sc.HasAfter = true
	} else if hunkEnd+1 < len(prepLines) {
		sc.After = prepLines[hunkEnd+1]
		sc.HasAfter = true
	}
	return sc
}

func findHunkSeparator(hunkLines []string, sepIndices []int, headLines, baseLines []string) (int, bool) {
	if len(sepIndices) == 1 {
		return sepIndices[0], true
	}
	headMatch := prefixMatchesAt(headLines, hunkLines, sepIndices)
	baseMatch := suffixMatchesAt(baseLines, hunkLines, sepIndices)
	found := -1
	for k, idx := range sepIndices {
		if headMatch[k] && baseMatch[k] {
			if found >= 0 {
				return 0, false
			}
			found = idx
		}
	}
	if found < 0 {
		return 0, false
	}
	return found, true
}

func prefixMatchesAt(parent, hunk []string, sepIndices []int) []bool {
	matches := make([]bool, len(sepIndices))
	var starts []int
	for s, line := range parent {
		if line == hunk[0] {
			starts = append(starts, s)
		}
	}
	k := 0
	for i := 0; i < len(hunk) && k < len(sepIndices); i++ {
		if i == sepIndices[k] {
			matches[k] = i == 0 || len(starts) > 0
			k++
			if k >= len(sepIndices) {
				break
			}
		}
		if len(starts) == 0 {
			break
		}
		kept := starts[:0]
		for _, s := range starts {
			if s+i < len(parent) && parent[s+i] == hunk[i] {
				kept = append(kept, s)
			}
		}
		starts = kept
	}
	return matches
}

func suffixMatchesAt(parent, hunk []string, sepIndices []int) []bool {
	matches := make([]bool, len(sepIndices))
	last := len(hunk) - 1
	var ends []int
	for e, line := range parent {
		if line == hunk[last] {
			ends = append(ends, e)
		}
	}
	k := len(sepIndices) - 1
	for i := last; i >= 0 && k >= 0; i-- {
		if i == sepIndices[k] {
			matches[k] = i == last || len(ends) > 0
			k--
			if k < 0 {
				break
			}
		}
		if len(ends) == 0 {
			break
		}
		offset := last - i
		kept := ends[:0]
		for _, e := range ends {
			if e-offset >= 0 && parent[e-offset] == hunk[i] {
				kept = append(kept, e)
			}
		}
		ends = kept
	}
	return matches
}

func isExactSeparatorLine(line string, markerSize int) bool {
	if markerSize <= 0 {
		markerSize = 7
	}
	if len(line) != markerSize {
		return false
	}
	for i := 0; i < len(line); i++ {
		if line[i] != '=' {
			return false
		}
	}
	return true
}

func matchMarkerLine(line string, ch byte, markerSize int, allowLabel bool) bool {
	n := 0
	for n < len(line) && line[n] == ch {
		n++
	}
	if n != markerSize && n < 7 {
		return false
	}
	if !allowLabel {
		return n == len(line)
	}
	return n == len(line) || line[n] == ' '
}
