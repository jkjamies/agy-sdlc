package agy

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

type inlineSettings struct {
	ToolPermission string            `json:"toolPermission,omitempty"`
	Permissions    inlinePermissions `json:"permissions"`
}

type inlinePermissions struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// ReadOnlySettings returns inline --settings JSON that denies file writes,
// shell commands, and MCP tools for a read-only agy turn.
func ReadOnlySettings() string {
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Deny: []string{"write_file(*)", "command(*)", "mcp(*)"},
		},
	})
	return string(b)
}

// NoToolsSettings returns inline --settings JSON for a headless agy turn that
// must not invoke any filesystem, shell, URL, or MCP tools (such as
// zero-checkout routing or PR authoring). It explicitly emits "allow": [] to
// override any global permissions.allow entries.
func NoToolsSettings() string {
	type noToolsPermissions struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	}
	type noToolsSettings struct {
		ToolPermission string             `json:"toolPermission"`
		Permissions    noToolsPermissions `json:"permissions"`
	}
	b, _ := json.Marshal(noToolsSettings{
		ToolPermission: "request-review",
		Permissions: noToolsPermissions{
			Allow: []string{},
			Deny: []string{
				"*",
				"bash(*)",
				"command(*)",
				"read_file(*)",
				"write_file(*)",
				"mcp(*)",
				"execute_url(*)",
				"read_url(*)",
				"download_url(*)",
			},
		},
	})
	return string(b)
}

// ReadOnlySettingsWithDirs returns inline --settings JSON for a read-only agy
// turn that also grants surgical read_file access to clean staged readOnlyDirs
// outside stateRoot and workRoot while denying writes to those directories.
func ReadOnlySettingsWithDirs(stateRoot, workRoot string, readOnlyDirs ...string) (string, error) {
	if len(readOnlyDirs) == 0 {
		return ReadOnlySettings(), nil
	}
	states, err := cleanOptionalRoot("state root", stateRoot)
	if err != nil {
		return "", err
	}
	works, err := cleanOptionalRoot("work root", workRoot)
	if err != nil {
		return "", err
	}
	allow, extraDeny, err := readOnlyDirRules(readOnlyDirs, states, works)
	if err != nil {
		return "", err
	}
	deny := append([]string{"write_file(*)", "command(*)", "mcp(*)"}, extraDeny...)
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

// HydratorReadScope configures optional read-only checkout and staged-context
// directories alongside state, work, and own roots for HydratorSettingsWithScope.
type HydratorReadScope struct {
	Checkout     string
	ReadOnlyDirs []string
	StateRoot    string
	WorkRoot     string
	OwnRoot      string
}

var hydratorSecretDenyRules = []string{
	"read_file(.env*)",
	"read_file(**/.env*)",
	"read_file(*.pem)",
	"read_file(**/*.pem)",
	"read_file(*.key)",
	"read_file(**/*.key)",
}

var hydratorStateSubdirs = []string{
	"copies",
	layout.LocksDir,
	"schemas",
	layout.LogsDir,
	layout.TableDir,
	"queue",
	"context",
}

// HydratorSettings returns inline --settings JSON for a headless context
// hydrator turn without filesystem access, setting toolPermission to
// request-review, allowing only exact mcp(<server>/<tool>) calls, and denying
// local file, command, and URL built-ins without adding mcp(*) to deny.
func HydratorSettings(allowedMCPTools []string) (string, error) {
	return HydratorSettingsWithScope(allowedMCPTools, HydratorReadScope{})
}

// VerifySettings returns inline --settings JSON for a headless blind UI
// verification turn. It sets toolPermission to request-review, allows only the
// exact mcp(<server>/<tool>) calls listed in allowedMCPTools, and denies all
// local file, command, and URL built-ins without adding mcp(*) to deny (because
// Deny takes precedence over Allow). Completely separate from HydratorSettings
// and coding SlotSettings.
func VerifySettings(allowedMCPTools []string) (string, error) {
	return VerifySettingsWithDirs(allowedMCPTools, "", "")
}

// VerifyOptions configures inline --settings JSON for a headless blind UI
// verifier or reproducer turn.
type VerifyOptions struct {
	StateRoot    string
	WorkRoot     string
	ReadOnlyDirs []string
	// AllowedExecuteURLs lists exact host or host:port targets (such as
	// "127.0.0.1:49886") permitted for execute_url(...) when a web verifier
	// calls Playwright MCP navigation tools. When non-empty, exact
	// execute_url(<target>) allow rules are emitted and execute_url(*) is
	// omitted from Deny while toolPermission="request-review" keeps every other
	// host auto-denied in headless mode.
	AllowedExecuteURLs []string
}

// VerifySettingsWithDirs returns inline --settings JSON for a headless blind
// UI verifier or reproducer turn. When readOnlyDirs is empty it denies
// read_file(*) completely; when validated readOnlyDirs (such as a 0400 staged
// ticket-screenshot directory outside state and work) are supplied, it grants
// scoped read_file access only to those directories while keeping
// toolPermission at request-review and denying write_file(*), command(*), URL
// tools, and secret-shaped paths.
func VerifySettingsWithDirs(allowedMCPTools []string, stateRoot, workRoot string, readOnlyDirs ...string) (string, error) {
	return VerifySettingsWithOptions(allowedMCPTools, VerifyOptions{
		StateRoot:    stateRoot,
		WorkRoot:     workRoot,
		ReadOnlyDirs: readOnlyDirs,
	})
}

// VerifySettingsWithOptions returns inline --settings JSON for a headless blind
// UI verifier or reproducer turn, optionally scoping read_file to validated
// readOnlyDirs and execute_url to exact host[:port] web target origins.
func VerifySettingsWithOptions(allowedMCPTools []string, opts VerifyOptions) (string, error) {
	allow, seenAllow, err := parseExactMCPAllow("verifier", allowedMCPTools)
	if err != nil {
		return "", err
	}
	execAllow, err := parseAllowedExecuteURLs(opts.AllowedExecuteURLs)
	if err != nil {
		return "", err
	}
	allow = appendUniqueRules(allow, seenAllow, execAllow...)
	deny := []string{
		"write_file(*)",
		"command(*)",
	}
	if len(opts.ReadOnlyDirs) == 0 {
		deny = append(deny, "read_file(*)")
	}
	deny = append(deny, "read_url(*)")
	if len(execAllow) == 0 {
		deny = append(deny, "execute_url(*)")
	}
	deny = append(deny, "download_url(*)")
	if len(opts.ReadOnlyDirs) > 0 {
		states, err := cleanOptionalRoot("state root", opts.StateRoot)
		if err != nil {
			return "", err
		}
		works, err := cleanOptionalRoot("work root", opts.WorkRoot)
		if err != nil {
			return "", err
		}
		roAllow, roDeny, err := readOnlyDirRules(opts.ReadOnlyDirs, states, works)
		if err != nil {
			return "", err
		}
		allow = appendUniqueRules(allow, seenAllow, roAllow...)
		deny = append(deny, hydratorSecretDenyRules...)
		for _, st := range states {
			deny = append(deny, "read_file("+st+")")
		}
		for _, w := range works {
			deny = append(deny, "read_file("+w+")")
		}
		deny = append(deny, roDeny...)
	}
	b, _ := json.Marshal(inlineSettings{
		ToolPermission: "request-review",
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

func parseAllowedExecuteURLs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	rules := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		host := strings.ToLower(strings.TrimSpace(entry))
		if host == "" || strings.ContainsAny(host, " \t\r\n*?()/\\@#%") {
			return nil, fmt.Errorf("verifier: invalid execute_url host target")
		}
		u, err := url.Parse("http://" + host)
		if err != nil || u.Host != host || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("verifier: invalid execute_url host target")
		}
		rule := "execute_url(" + host + ")"
		if !seen[rule] {
			seen[rule] = true
			rules = append(rules, rule)
		}
	}
	slices.Sort(rules)
	return rules, nil
}

// HydratorSettingsWithScope returns inline --settings JSON for a headless
// context hydrator turn. When Checkout or ReadOnlyDirs is non-empty, it grants
// scoped read_file access to the read-only checkout and validated staged
// directories while keeping write_file(*), command(*), URL tools, secret-shaped
// filenames (.env*, *.pem, *.key), workRoot, ownRoot, and non-checkout state
// siblings denied (never denying stateRoot or stateRoot/plans wholesale when
// Checkout lives inside stateRoot/plans/... because Deny > Allow).
func HydratorSettingsWithScope(allowedMCPTools []string, scope HydratorReadScope) (string, error) {
	allow, seenAllow, err := parseExactMCPAllow("hydrator", allowedMCPTools)
	if err != nil {
		return "", err
	}
	hasCheckout := strings.TrimSpace(scope.Checkout) != ""
	if !hasCheckout && len(scope.ReadOnlyDirs) == 0 {
		b, _ := json.Marshal(inlineSettings{
			ToolPermission: "request-review",
			Permissions: inlinePermissions{
				Allow: allow,
				Deny: []string{
					"write_file(*)",
					"command(*)",
					"read_file(*)",
					"read_url(*)",
					"execute_url(*)",
					"download_url(*)",
				},
			},
		})
		return string(b), nil
	}

	states, err := cleanOptionalRoot("state root", scope.StateRoot)
	if err != nil {
		return "", err
	}
	works, err := cleanOptionalRoot("work root", scope.WorkRoot)
	if err != nil {
		return "", err
	}
	owns, err := cleanOptionalRoot("own root", scope.OwnRoot)
	if err != nil {
		return "", err
	}
	var checkouts []string
	if hasCheckout {
		checkouts, err = validateHydratorCheckout(scope.Checkout, works, owns, states)
		if err != nil {
			return "", err
		}
	}

	protectedRoots := append(append([]string(nil), works...), owns...)
	roAllow, roDeny, err := readOnlyDirRules(scope.ReadOnlyDirs, states, protectedRoots)
	if err != nil {
		return "", err
	}
	for _, co := range checkouts {
		allow = appendUniqueRules(allow, seenAllow, "read_file("+co+")")
	}
	allow = appendUniqueRules(allow, seenAllow, roAllow...)
	deny := buildHydratorDeny(scope, checkouts, works, owns, states, roDeny)
	b, _ := json.Marshal(inlineSettings{
		ToolPermission: "request-review",
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

func parseExactMCPAllow(role string, allowedMCPTools []string) ([]string, map[string]bool, error) {
	if len(allowedMCPTools) == 0 {
		return nil, nil, fmt.Errorf("%s settings require at least one allowed MCP tool", role)
	}
	seenAllow := make(map[string]bool, len(allowedMCPTools))
	allow := make([]string, 0, len(allowedMCPTools)+4)
	for i, raw := range allowedMCPTools {
		srv, tl, ok := ctxbundle.ParseMCPTool(raw)
		if !ok {
			return nil, nil, fmt.Errorf("invalid %s MCP tool at index %d (want exact server/tool)", role, i)
		}
		allow = appendUniqueRules(allow, seenAllow, "mcp("+srv+"/"+tl+")")
	}
	slices.Sort(allow)
	return allow, seenAllow, nil
}

func validateHydratorCheckout(rawCheckout string, works, owns, states []string) ([]string, error) {
	checkouts, err := cleanOptionalRoot("checkout", rawCheckout)
	if err != nil {
		return nil, err
	}
	for _, co := range checkouts {
		if overlapsAny(co, works) {
			return nil, fmt.Errorf("hydrator checkout %q overlaps work root", rawCheckout)
		}
		if overlapsAny(co, owns) {
			return nil, fmt.Errorf("hydrator checkout %q overlaps own root", rawCheckout)
		}
		for _, st := range states {
			if co == st || co == filepath.Join(st, layout.PlansDir) {
				return nil, fmt.Errorf("hydrator checkout %q must sit strictly below state plans dir", rawCheckout)
			}
		}
	}
	return checkouts, nil
}

func buildHydratorDeny(scope HydratorReadScope, checkouts, works, owns, states, roDeny []string) []string {
	deny := []string{
		"write_file(*)",
		"command(*)",
		"read_url(*)",
		"execute_url(*)",
		"download_url(*)",
	}
	seenDeny := make(map[string]bool, len(deny)+len(hydratorSecretDenyRules)+len(roDeny)+16)
	for _, r := range deny {
		seenDeny[r] = true
	}
	addDeny := func(rule string) {
		deny = appendUniqueRules(deny, seenDeny, rule)
	}
	allowedReadTargets := append([]string(nil), checkouts...)
	for _, rawDir := range scope.ReadOnlyDirs {
		allowedReadTargets = append(allowedReadTargets, resolveAlso(filepath.Clean(rawDir))...)
	}
	addDenyPath := func(p string) {
		p = filepath.Clean(p)
		if !filepath.IsAbs(p) || p == "/" || strings.ContainsAny(p, "()\r\n") {
			return
		}
		for _, target := range allowedReadTargets {
			if hasPathPrefix(target, p) {
				return
			}
		}
		addDeny("read_file(" + p + ")")
	}
	for _, r := range hydratorSecretDenyRules {
		addDeny(r)
	}
	for _, w := range works {
		addDenyPath(w)
	}
	for _, o := range owns {
		addDenyPath(o)
	}
	for _, st := range states {
		if !slices.ContainsFunc(checkouts, func(co string) bool { return hasPathPrefix(co, st) }) {
			addDenyPath(st)
			continue
		}
		for _, sub := range hydratorStateSubdirs {
			addDenyPath(filepath.Join(st, sub))
		}
		for _, co := range checkouts {
			if hasPathPrefix(co, st) {
				denyStateSiblings(st, co, addDenyPath)
			}
		}
	}
	for _, r := range roDeny {
		addDeny(r)
	}
	return deny
}

func denyStateSiblings(stateRoot, checkout string, addDenyPath func(string)) {
	rel, err := filepath.Rel(stateRoot, checkout)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := stateRoot
	for i := range len(parts) {
		entries, rerr := os.ReadDir(cur)
		if rerr == nil {
			for _, ent := range entries {
				child := filepath.Join(cur, ent.Name())
				if !hasPathPrefix(checkout, child) {
					addDenyPath(child)
				}
			}
		}
		// Explicitly deny the sibling git dir alongside work/ inside plan-* dirs
		// even if git has not been created yet or the directory listing was empty.
		if i == 1 && parts[0] == layout.PlansDir {
			planDir := filepath.Join(cur, parts[1])
			addDenyPath(filepath.Join(planDir, "git"))
		}
		cur = filepath.Join(cur, parts[i])
	}
}

const (
	// dotPathSeg allows dot-prefixed segments like .gitignore, .github,
	// .agents, and .coderabbit.yaml while rejecting ".", "..", and any
	// case-insensitive ".git" (or ".git.") segment that could target the
	// checkout's .git gitfile.
	dotPathSeg  = `\.([A-FH-Za-fh-z0-9_][A-Za-z0-9_.-]*|[gG]([A-HJ-Za-hj-z0-9_.-][A-Za-z0-9_.-]*)?|[gG][iI]([A-SU-Za-su-z0-9_.-][A-Za-z0-9_.-]*)?|[gG][iI][tT][A-Za-z0-9_-][A-Za-z0-9_.-]*)`
	relPathSeg  = `([A-Za-z0-9_][A-Za-z0-9_.-]*|` + dotPathSeg + `)`
	relPathExpr = relPathSeg + `(/` + relPathSeg + `)*/?`

	// grep pattern forms use RE2- and ECMAScript-compatible printable-ASCII
	// character classes (no control chars, NUL, or newlines).
	// Single-quoted patterns exclude only '\'' (0x27).
	// Double-quoted patterns exclude '!' (0x21), '"' (0x22), '$' (0x24),
	// '\\' (0x5c), and '`' (0x60) so the shell performs zero expansion or escaping.
	// Without "--", quoted patterns forbid leading '-' (0x2d) so shell quote
	// stripping cannot smuggle grep options such as '-f', '-R', or '--file=...'.
	grepFlags    = `( -([rnliEFwc]+([ABC] ?[0-9]+)?|[ABC] ?[0-9]+))+`
	grepUnquoted = `[A-Za-z0-9_./:@][A-Za-z0-9_./:@-]*`
	grepSQChar   = `[\x20-\x26\x28-\x7e]`
	grepSQFirst  = `[\x20-\x26\x28-\x2c\x2e-\x7e]`
	grepDQChar   = `[\x20\x23\x25-\x5b\x5d-\x5f\x61-\x7e]`
	grepDQFirst  = `[\x20\x23\x25-\x2c\x2e-\x5b\x5d-\x5f\x61-\x7e]`
	grepPattern  = `(` + grepUnquoted + `|'` + grepSQFirst + grepSQChar + `*'|"` + grepDQFirst + grepDQChar + `*"|-- (` + grepUnquoted + `|'` + grepSQChar + `+'|"` + grepDQChar + `+"))`
)

// TreeCommandRules returns session-scoped command(regex:...) allow rules
// permitting read-only repo navigation/search (ls, find, grep) and tree edits
// (mkdir, mv, and non-interactive rm -f, -rf, or -fr) on clean repo-relative
// paths inside the active checkout, rejecting leading slashes, "..", ".git"
// segments, flag-prefixed paths or unguarded patterns, symlink-dereferencing
// flags (-L, -H, grep -R), globs, quotes outside grep patterns, and shell
// metacharacters. On grep, -E, numeric context flags (-A, -B, -C with attached
// or space-separated digits, standalone or trailing a short-flag cluster), and
// -- are permitted alongside single-quoted printable-ASCII patterns (excluding
// ') and safe double-quoted patterns (excluding ", $, `, \, and !), with
// leading '-' inside quoted patterns allowed only after --. Requiring -f on rm
// and at least one path operand on grep prevents interactive or stdin-reading
// hangs in headless mode. Headless agy runs under --sandbox with ln and git
// denied and exebox Seatbelt scoping writes to the resolved real checkout path
// (<workRoot>/slot-<slot>/<task-id>), while internal/run verifies checkouts
// against escaping symlinks before and after every turn.
func TreeCommandRules() []string {
	return []string{
		"command(regex:^ls( -[1alFR]+)*( (\\.|" + relPathExpr + "))*$)",
		"command(regex:^find (\\.|" + relPathExpr + ")( (\\.|" + relPathExpr + "))*( -(maxdepth|mindepth) [0-9]+| -type [fd]| -name " + relPathSeg + ")*$)",
		"command(regex:^grep" + grepFlags + " " + grepPattern + "( (\\.|" + relPathExpr + "))+$)",
		"command(regex:^mkdir (-p )?" + relPathExpr + "( " + relPathExpr + ")*$)",
		"command(regex:^mv (-f )?" + relPathExpr + "( " + relPathExpr + ")+$)",
		"command(regex:^rm -(f|rf|fr) " + relPathExpr + "( " + relPathExpr + ")*$)",
	}
}

// SlotSettings returns inline --settings JSON for a sandboxed (--sandbox)
// worker slot's agy turn, scoping writes to its task checkout directory
// <workRoot>/slot-<slot>/<lower(taskID)> (or <workRoot>/slot-<slot> when
// taskID is empty), including repo-relative TreeCommandRules (ls, find, grep,
// mkdir, mv, and rm -f|-rf|-fr),
// while denying MCP tools, sibling slots, and the state root. Path targets
// omit trailing slashes so agy's exebox Seatbelt sandbox mounts the active
// checkout read-write even when workRoot sits under a dot-directory such as
// ~/.agy-sdlc/work. Any worker-staged readOnlyDirs outside the checkout are
// granted scoped read_file(<dir>) access, denied write_file(<dir>), and (when
// shell-safe) granted regex-escaped ls allow rules for each validated directory
// and clean relative subpaths beneath it while host-wide reads stay closed.
func SlotSettings(workRoot, stateRoot, taskID string, slot, maxSlots int, readOnlyDirs ...string) (string, error) {
	return SlotSettingsForMode(true, workRoot, stateRoot, taskID, slot, maxSlots, readOnlyDirs...)
}

// SlotSettingsForMode returns inline --settings JSON for a worker slot's agy
// turn. When sandbox is false (--sandbox=false, where exebox Seatbelt is not
// active), TreeCommandRules (ls, find, grep, mkdir, mv, rm) and staged-dir ls
// command rules are omitted so shell commands cannot follow relocated symlinks
// outside the checkout without kernel confinement.
func SlotSettingsForMode(sandbox bool, workRoot, stateRoot, taskID string, slot, maxSlots int, readOnlyDirs ...string) (string, error) {
	work, err := cleanRequiredRoot("work root", workRoot)
	if err != nil {
		return "", err
	}
	state, err := cleanRequiredRoot("state root", stateRoot)
	if err != nil {
		return "", err
	}
	if taskID != "" && !task.ValidID(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	if maxSlots < 1 || slot < 1 || slot > maxSlots {
		return "", fmt.Errorf("slot %d out of range 1..%d", slot, maxSlots)
	}
	own := filepath.Join(work, fmt.Sprintf("slot-%d", slot))
	writeTarget := own
	if taskID != "" {
		writeTarget = filepath.Join(own, strings.ToLower(taskID))
	}
	var treeRules []string
	if sandbox {
		treeRules = TreeCommandRules()
	}
	allow := make([]string, 0, 1+len(treeRules)+2*len(readOnlyDirs))
	seenAllow := make(map[string]bool, 1+len(treeRules)+2*len(readOnlyDirs))
	allow = appendUniqueRules(allow, seenAllow, "write_file("+writeTarget+")")
	allow = appendUniqueRules(allow, seenAllow, treeRules...)

	deny := make([]string, 0, 1+2*(maxSlots-1)+2*len(readOnlyDirs)+2)
	deny = append(deny, "mcp(*)")
	seenDeny := map[string]bool{"mcp(*)": true}
	for j := 1; j <= maxSlots; j++ {
		if j == slot {
			continue
		}
		sibling := filepath.Join(work, fmt.Sprintf("slot-%d", j))
		deny = append(deny, "write_file("+sibling+")", "read_file("+sibling+")")
	}
	roDirs, err := validateReadOnlyDirs(readOnlyDirs, resolveAlso(state), resolveAlso(work))
	if err != nil {
		return "", err
	}
	for _, dir := range roDirs {
		allow = appendUniqueRules(allow, seenAllow, "read_file("+dir+")")
		deny = appendUniqueRules(deny, seenDeny, "write_file("+dir+")")
	}
	if sandbox {
		for _, dir := range roDirs {
			if lsRule := readOnlyDirLSRule(dir); lsRule != "" {
				allow = appendUniqueRules(allow, seenAllow, lsRule)
			}
		}
	}
	deny = append(deny, "read_file("+filepath.Join(state, layout.PlansDir)+")", "write_file("+state+")")
	b, _ := json.Marshal(inlineSettings{
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

// ReadOnlySlotSettings returns inline --settings JSON for a read-only agy
// adversarial review turn in slot 1..maxSlots. It sets toolPermission to
// "request-review", allows read_file only on the active slot's task checkout
// and validated readOnlyDirs outside workRoot and stateRoot, and explicitly
// denies writes, shell commands, MCP tools, URL tools, secret-shaped files,
// .git metadata, sibling slots, and stateRoot.
func ReadOnlySlotSettings(workRoot, stateRoot, taskID string, slot, maxSlots int, readOnlyDirs ...string) (string, error) {
	work, err := cleanRequiredRoot("work root", workRoot)
	if err != nil {
		return "", err
	}
	state, err := cleanRequiredRoot("state root", stateRoot)
	if err != nil {
		return "", err
	}
	if taskID != "" && !task.ValidID(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	if maxSlots < 1 || slot < 1 || slot > maxSlots {
		return "", fmt.Errorf("slot %d out of range 1..%d", slot, maxSlots)
	}
	states := resolveAlso(state)
	works := resolveAlso(work)
	roDirs, err := validateReadOnlyDirs(readOnlyDirs, states, works)
	if err != nil {
		return "", err
	}

	allow := make([]string, 0, 2*len(works)+len(roDirs))
	seenAllow := make(map[string]bool, 2*len(works)+len(roDirs))
	slotName := fmt.Sprintf("slot-%d", slot)
	for _, w := range works {
		checkout := filepath.Join(w, slotName)
		if taskID != "" {
			checkout = filepath.Join(checkout, strings.ToLower(taskID))
		}
		for _, co := range resolveAlso(checkout) {
			allow = appendUniqueRules(allow, seenAllow, "read_file("+co+")")
		}
	}
	for _, dir := range roDirs {
		allow = appendUniqueRules(allow, seenAllow, "read_file("+dir+")")
	}

	deny := make([]string, 0, 16+2*(maxSlots-1)*len(works)+2*len(states)+len(roDirs))
	seenDeny := make(map[string]bool, 16+2*(maxSlots-1)*len(works)+2*len(states)+len(roDirs))
	deny = appendUniqueRules(deny, seenDeny,
		"write_file(*)",
		"bash(*)",
		"command(*)",
		"mcp(*)",
		"execute_url(*)",
		"read_url(*)",
		"download_url(*)",
		"read_file(.git)",
		"read_file(**/.git)",
		"read_file(.git/**)",
		"read_file(**/.git/**)",
	)
	deny = appendUniqueRules(deny, seenDeny, hydratorSecretDenyRules...)
	for j := 1; j <= maxSlots; j++ {
		if j == slot {
			continue
		}
		sibName := fmt.Sprintf("slot-%d", j)
		for _, w := range works {
			sibling := filepath.Join(w, sibName)
			for _, sib := range resolveAlso(sibling) {
				deny = appendUniqueRules(deny, seenDeny, "write_file("+sib+")", "read_file("+sib+")")
			}
		}
	}
	for _, st := range states {
		deny = appendUniqueRules(deny, seenDeny, "read_file("+st+")", "write_file("+st+")")
	}
	for _, dir := range roDirs {
		deny = appendUniqueRules(deny, seenDeny, "write_file("+dir+")")
	}
	b, _ := json.Marshal(inlineSettings{
		ToolPermission: "request-review",
		Permissions: inlinePermissions{
			Allow: allow,
			Deny:  deny,
		},
	})
	return string(b), nil
}

func cleanRequiredRoot(label, raw string) (string, error) {
	cleaned := filepath.Clean(raw)
	if !filepath.IsAbs(cleaned) || cleaned == "/" || strings.ContainsAny(cleaned, "()\r\n") {
		return "", fmt.Errorf("invalid %s %q", label, raw)
	}
	return cleaned, nil
}

func cleanOptionalRoot(label, raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	cleaned, err := cleanRequiredRoot(label, raw)
	if err != nil {
		return nil, err
	}
	return resolveAlso(cleaned), nil
}

func appendUniqueRules(dst []string, seen map[string]bool, rules ...string) []string {
	for _, r := range rules {
		if !seen[r] {
			seen[r] = true
			dst = append(dst, r)
		}
	}
	return dst
}

func validateReadOnlyDirs(readOnlyDirs, states, works []string) ([]string, error) {
	var dirs []string
	seen := make(map[string]bool, 2*len(readOnlyDirs))
	for _, rawDir := range readOnlyDirs {
		cleaned := filepath.Clean(rawDir)
		if rawDir == "" || !filepath.IsAbs(cleaned) {
			return nil, fmt.Errorf("invalid read-only dir %q", rawDir)
		}
		for _, dir := range resolveAlso(cleaned) {
			if dir == "/" || strings.ContainsAny(dir, "()\r\n") {
				return nil, fmt.Errorf("invalid read-only dir %q", rawDir)
			}
			if overlapsAny(dir, states) {
				return nil, fmt.Errorf("read-only dir %q overlaps state root", rawDir)
			}
			if overlapsAny(dir, works) {
				return nil, fmt.Errorf("read-only dir %q overlaps work root", rawDir)
			}
			dirs = appendUniqueRules(dirs, seen, dir)
		}
	}
	return dirs, nil
}

func readOnlyDirRules(readOnlyDirs, states, works []string) (allow, deny []string, err error) {
	dirs, err := validateReadOnlyDirs(readOnlyDirs, states, works)
	if err != nil {
		return nil, nil, err
	}
	allow = make([]string, 0, len(dirs))
	deny = make([]string, 0, len(dirs))
	for _, dir := range dirs {
		allow = append(allow, "read_file("+dir+")")
		deny = append(deny, "write_file("+dir+")")
	}
	return allow, deny, nil
}

func readOnlyDirLSRule(dir string) string {
	if !safeReadOnlyLSDir(dir) {
		return ""
	}
	return "command(regex:^ls( -[1alFR]+)*( " + regexp.QuoteMeta(dir) + "(/(" + relPathExpr + ")?)?)+$)"
}

func safeReadOnlyLSDir(dir string) bool {
	if !strings.HasPrefix(dir, "/") || dir == "/" {
		return false
	}
	for i := range len(dir) {
		c := dir[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && !strings.ContainsRune("_./:@+-", rune(c)) {
			return false
		}
	}
	for seg := range strings.SplitSeq(dir[1:], "/") {
		lower := strings.ToLower(seg)
		if seg == "" || seg == "." || seg == ".." || lower == ".git" || strings.HasPrefix(lower, ".git.") {
			return false
		}
	}
	return true
}

func resolveAlso(dir string) []string {
	out := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		out = append(out, resolved)
	}
	for _, p := range out {
		if alias := tmpAlias(p); alias != "" && !slices.Contains(out, alias) {
			out = append(out, alias)
		}
	}
	return out
}

func tmpAlias(dir string) string {
	switch {
	case dir == "/tmp" || strings.HasPrefix(dir, "/tmp/"):
		return "/private" + dir
	case dir == "/private/tmp" || strings.HasPrefix(dir, "/private/tmp/"):
		return strings.TrimPrefix(dir, "/private")
	default:
		return ""
	}
}

func overlapsAny(dir string, targets []string) bool {
	for _, target := range targets {
		if hasPathPrefix(dir, target) || hasPathPrefix(target, dir) {
			return true
		}
	}
	return false
}

func hasPathPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+string(filepath.Separator))
}
