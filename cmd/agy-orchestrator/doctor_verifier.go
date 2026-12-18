package main

import (
	"cmp"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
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

// verifierChecks checks local UI verification prerequisites (Maestro CLI,
// Java 17+, platform simulator/emulator tools, and registered MCP server in
// agy mcp list without ever printing raw agy mcp list output) whenever at least
// one repository enables ui_verify.
func verifierChecks(ctx context.Context, global *uiverify.GlobalConfig, repos []repoconfig.Config) []doctor.Result {
	if len(repos) == 0 {
		return nil
	}
	var wantMaestro, wantIOS, wantAndroid bool
	mcpServers := map[string]bool{}
	defServer := (uiverify.GlobalConfig{}).EffectiveMCPServer()
	if global != nil {
		defServer = global.EffectiveMCPServer()
	}
	for _, cfg := range repos {
		uv := cfg.UIVerify
		if uv == nil || !uv.Enabled() {
			continue
		}
		if uv.Provider == uiverify.ProviderMaestro {
			wantMaestro = true
		}
		switch uv.Platform {
		case uiverify.PlatformIOS:
			wantIOS = true
		case uiverify.PlatformAndroid:
			wantAndroid = true
		}
		srv := cmp.Or(strings.TrimSpace(uv.MCPServer), defServer)
		mcpServers[srv] = true
	}

	var results []doctor.Result
	if wantMaestro {
		results = append(results, checkBinary("maestro", "install Maestro CLI (curl -Ls https://get.maestro.mobile.dev | bash)"))
		results = append(results, checkJava17(ctx))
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
	for srv := range mcpServers {
		results = append(results, checkAgyMCPServer(ctx, srv))
	}
	return results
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

// checkAgyMCPServer checks whether serverName is listed by `agy mcp list`
// without ever printing or echoing the command output (which may contain API keys).
func checkAgyMCPServer(ctx context.Context, serverName string) doctor.Result {
	name := "verifier mcp (" + serverName + ")"
	fix := fmt.Sprintf("register the Maestro MCP server in agy (for example: agy mcp add %s -- maestro mcp)", serverName)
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
