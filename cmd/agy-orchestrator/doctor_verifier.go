package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

var (
	javaVersionRE   = regexp.MustCompile(`version "(\d+)(?:\.(\d+))?`)
	nodeVersionRE   = regexp.MustCompile(`v(\d+)\.`)
	ansiStripRE     = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	verifierProbeFn = runVerifierProbe
	verifierLookFn  = exec.LookPath
	verifierGOOS    = func() string { return runtime.GOOS }
)

func runVerifierProbe(ctx context.Context, argv ...string) ([]byte, error) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(pctx, argv[0], argv[1:]...)
	proc.Group(cmd, 3*time.Second)
	cmd.Env = proc.CleanEnv()
	out, err := cmd.CombinedOutput()
	proc.KillGroup(cmd)
	return out, err
}

// verifierChecks dispatches local UI verification prerequisite checks per
// enabled provider (Maestro CLI/Java/simulator/adb for mobile; Node 18+/npx/
// Playwright replay package for web) plus masked `agy mcp list` server checks
// without ever printing raw `agy mcp list` output.
func verifierChecks(ctx context.Context, global *uiverify.GlobalConfig, repos []repoconfig.Config) []doctor.Result {
	if len(repos) == 0 {
		return nil
	}
	var g uiverify.GlobalConfig
	if global != nil {
		g = *global
	}

	var wantMaestro, wantPlaywright, wantIOS, wantAndroid bool
	mcpServers := map[string]string{} // serverName -> provider
	for _, cfg := range repos {
		uv := cfg.UIVerify
		if uv == nil || !uv.Enabled() {
			continue
		}
		switch uv.Provider {
		case uiverify.ProviderMaestro:
			wantMaestro = true
		case uiverify.ProviderPlaywright:
			wantPlaywright = true
		}
		switch uv.Platform {
		case uiverify.PlatformIOS:
			wantIOS = true
		case uiverify.PlatformAndroid:
			wantAndroid = true
		}
		srv := strings.TrimSpace(uv.MCPServer)
		if srv == "" {
			srv = g.EffectiveMCPServerFor(uv.Provider)
		}
		if _, exists := mcpServers[srv]; !exists {
			mcpServers[srv] = uv.Provider
		}
	}

	var results []doctor.Result
	if wantMaestro {
		results = append(results, maestroDoctorChecks(ctx, wantIOS, wantAndroid)...)
	}
	if wantPlaywright {
		results = append(results, playwrightDoctorChecks(ctx)...)
	}

	servers := make([]string, 0, len(mcpServers))
	for srv := range mcpServers {
		servers = append(servers, srv)
	}
	sort.Strings(servers)
	for _, srv := range servers {
		results = append(results, checkAgyMCPServerFor(ctx, srv, mcpServers[srv]))
	}
	return results
}

func maestroDoctorChecks(ctx context.Context, wantIOS, wantAndroid bool) []doctor.Result {
	results := []doctor.Result{
		checkBinary("maestro", "install Maestro CLI (curl -Ls https://get.maestro.mobile.dev | bash)"),
		checkJava17(ctx),
	}
	if wantIOS {
		if verifierGOOS() != "darwin" {
			results = append(results, doctor.Result{
				Name:   "ios simulator",
				Status: doctor.Warn,
				Detail: "iOS Simulator verification requires macOS (current OS: " + verifierGOOS() + ")",
				Fix:    "run the worker on a Mac with Xcode Command Line Tools for iOS UI verification",
			})
		} else {
			results = append(results, checkBinary("xcrun", "install Xcode and Xcode Command Line Tools (xcode-select --install)"))
		}
	}
	if wantAndroid {
		results = append(results, checkBinary("adb", "install Android SDK Platform-Tools and ensure adb is on PATH"))
	}
	return results
}

func playwrightDoctorChecks(ctx context.Context) []doctor.Result {
	return []doctor.Result{
		checkNode18(ctx),
		checkBinary("npx", "install Node.js 18+ (which bundles npx) so @playwright/mcp can run"),
		checkPlaywrightReplay(ctx),
	}
}

func checkBinary(name, fix string) doctor.Result {
	path, err := verifierLookFn(name)
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "not found on the path", Fix: fix}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: path}
}

func checkJava17(ctx context.Context) doctor.Result {
	const name, fix = "java (maestro)", "install Java 17 or newer (for example: brew install openjdk@17)"
	if _, err := verifierLookFn("java"); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "java not found on the path", Fix: fix}
	}
	out, err := verifierProbeFn(ctx, "java", "-version")
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "java -version failed", Fix: fix}
	}
	major, ok := parseJavaMajor(string(out))
	if !ok {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "could not parse java version", Fix: fix}
	}
	if major < 17 {
		return doctor.Result{
			Name:   name,
			Status: doctor.Fail,
			Detail: fmt.Sprintf("Java %d found; Maestro requires Java 17+", major),
			Fix:    fix,
		}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: fmt.Sprintf("Java %d", major)}
}

func parseJavaMajor(s string) (int, bool) {
	m := javaVersionRE.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	if major == 1 && len(m) >= 3 && m[2] != "" {
		if minor, err := strconv.Atoi(m[2]); err == nil {
			return minor, true
		}
	}
	return major, true
}

func checkNode18(ctx context.Context) doctor.Result {
	const name, fix = "node (playwright)", "install Node.js 18 or newer (for example: brew install node)"
	if _, err := verifierLookFn("node"); err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "node not found on the path", Fix: fix}
	}
	out, err := verifierProbeFn(ctx, "node", "--version")
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "node --version failed", Fix: fix}
	}
	major, ok := parseNodeMajor(string(out))
	if !ok {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "could not parse node version", Fix: fix}
	}
	if major < 18 {
		return doctor.Result{
			Name:   name,
			Status: doctor.Fail,
			Detail: fmt.Sprintf("Node %d found; Playwright requires Node 18+", major),
			Fix:    fix,
		}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: fmt.Sprintf("Node %d", major)}
}

func parseNodeMajor(s string) (int, bool) {
	m := nodeVersionRE.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) < 2 {
		return 0, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return major, true
}

func checkPlaywrightReplay(ctx context.Context) doctor.Result {
	const name = "playwright (replay)"
	const fix = "install playwright and Chromium into Node's install prefix (or Homebrew prefix on macOS) for deterministic .pw.json replay (for example: npm install -g playwright && npx playwright install chromium; if npm uses a custom global prefix, pass --prefix matching your Node prefix)"
	if _, err := verifierLookFn("node"); err != nil {
		return doctor.Result{Name: name, Status: doctor.Warn, Detail: "node unavailable; deterministic .pw.json replay unavailable", Fix: fix}
	}
	const probeScript = `const fs=require("node:fs"),path=require("node:path"),{createRequire}=require("node:module");const dirs=[path.resolve(path.dirname(process.execPath),"..","lib","node_modules")];const cm=/^(.*)\/Cellar\/node(?:@[^/]+)?\/[^/]+\/bin\/node$/.exec(process.execPath);if(cm&&cm[1])dirs.push(path.resolve(cm[1],"lib","node_modules"));for(const d of dirs){let root;try{root=fs.realpathSync(d);}catch{continue;}const req=createRequire(path.join(root,"__agy_probe__.cjs"));for(const m of ["playwright","playwright-core"]){try{const p=fs.realpathSync(req.resolve(m,{paths:[root]}));const rel=path.relative(root,p);if(rel&&!rel.startsWith("..")&&!path.isAbsolute(rel))process.exit(0);}catch{}}}process.exit(1);`
	if _, err := verifierProbeFn(ctx, "node", "-e", probeScript); err != nil {
		return doctor.Result{
			Name:   name,
			Status: doctor.Warn,
			Detail: "playwright Node package not found in trusted Node prefix (MCP verification still works, but deterministic .pw.json replay will report unverifiable)",
			Fix:    fix,
		}
	}
	return doctor.Result{Name: name, Status: doctor.OK, Detail: "playwright package resolvable in trusted Node prefix"}
}

// checkAgyMCPServer checks whether serverName is listed by `agy mcp list`
// without ever printing or echoing the command output (which may contain API keys).
func checkAgyMCPServer(ctx context.Context, serverName string) doctor.Result {
	return checkAgyMCPServerFor(ctx, serverName, uiverify.ProviderMaestro)
}

func checkAgyMCPServerFor(ctx context.Context, serverName, provider string) doctor.Result {
	name := "verifier mcp (" + serverName + ")"
	fix := fmt.Sprintf("register the Maestro MCP server in agy (for example: agy mcp add %s -- maestro mcp)", serverName)
	if strings.EqualFold(strings.TrimSpace(provider), uiverify.ProviderPlaywright) {
		fix = fmt.Sprintf("register the Playwright MCP server in agy (for example: agy mcp add %s -- npx -y @playwright/mcp@latest --headless --caps=devtools)", serverName)
	}
	out, err := verifierProbeFn(ctx, "agy", "mcp", "list")
	if err != nil {
		return doctor.Result{Name: name, Status: doctor.Fail, Detail: "agy mcp list failed", Fix: fix}
	}
	if containsMCPServer(string(out), serverName) {
		return doctor.Result{Name: name, Status: doctor.OK, Detail: "registered in agy mcp list"}
	}
	return doctor.Result{Name: name, Status: doctor.Fail, Detail: "not registered in agy mcp list", Fix: fix}
}

func containsMCPServer(raw, serverName string) bool {
	want := strings.ToLower(strings.TrimSpace(serverName))
	if want == "" {
		return false
	}
	clean := ansiStripRE.ReplaceAllString(raw, "")
	for line := range strings.SplitSeq(clean, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) == 0 {
			continue
		}
		head := strings.ToLower(strings.TrimRight(fields[0], ":"))
		if head == want {
			return true
		}
	}
	return false
}
