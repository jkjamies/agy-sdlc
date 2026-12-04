package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/hydrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/doctor"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/planner/planner"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubauth"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func writeRuntimeSecret(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeRuntimeSA(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	raw, err := json.Marshal(map[string]any{
		"type":         "service_account",
		"project_id":   "demo-proj",
		"private_key":  string(pemBlock),
		"client_email": "worker@demo-proj.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	return writeRuntimeSecret(t, dir, "sa.json", string(raw), mode)
}

func ssePlanCall(name string, args map[string]any, inTok, outTok int) string {
	payload := map[string]any{
		"candidates": []any{map[string]any{
			"content": map[string]any{
				"role": "model",
				"parts": []any{map[string]any{
					"functionCall": map[string]any{
						"name": name,
						"args": args,
					},
				}},
			},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":     inTok,
			"candidatesTokenCount": outTok,
			"totalTokenCount":      inTok + outTok,
		},
	}
	b, _ := json.Marshal(payload)
	return fmt.Sprintf("data: %s\n\n", b)
}

func gitExec(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRuntimeConfigParsingInheritanceSecretsAndHydrateActive(t *testing.T) {
	dir := t.TempDir()
	key0400 := writeRuntimeSecret(t, dir, "gemini-0400.key", "synthetic-key\n", 0o400)
	key0600 := writeRuntimeSecret(t, dir, "gemini-0600.key", "synthetic-key\n", 0o600)
	key0644 := writeRuntimeSecret(t, dir, "gemini-0644.key", "synthetic-key\n", 0o644)
	sa0400 := writeRuntimeSA(t, dir, 0o400)

	// Default config (omitting runtime) resolves every stage to agy.
	defCfg, err := parseConfig([]byte(`{}`), "o.json")
	if err != nil {
		t.Fatalf("parseConfig({}) = %v", err)
	}
	if defCfg.planRuntime() != runtimeAgy || defCfg.codeRuntime() != runtimeAgy || defCfg.hydrateRuntime() != runtimeAgy || !defCfg.usesRuntime(runtimeAgy) || defCfg.usesRuntime(runtimeADK) {
		t.Fatalf("default runtimes = %+v", defCfg)
	}

	// ADK-only with 0400 and 0600 keys passes, and plan+code ADK without default/MCP does not activate agy.
	for _, keyPath := range []string{key0400, key0600} {
		raw := fmt.Sprintf(`{"runtime":{"plan":"adk","code":"adk","adk":{"provider":"gemini","api_key_file":%q,"default_model":"gemini-2.5-pro","plan_model":"gemini-2.5-pro","hydrator_model":"gemini-2.5-flash","max_steps":120}}}`, keyPath)
		c, err := parseConfig([]byte(raw), "o.json")
		if err != nil {
			t.Fatalf("parseConfig(%s) = %v", keyPath, err)
		}
		if c.usesRuntime(runtimeAgy) || !c.usesRuntime(runtimeADK) || c.hydrateActive() {
			t.Fatalf("plan+code adk without MCP: usesAgy=%v usesADK=%v hydrateActive=%v", c.usesRuntime(runtimeAgy), c.usesRuntime(runtimeADK), c.hydrateActive())
		}
		if !slices.Contains(c.secretFiles(), keyPath) {
			t.Fatalf("secretFiles() = %v, want %s", c.secretFiles(), keyPath)
		}
	}

	// Enabling hydrator.mcp tools activates hydrate (which inherits agy when default is omitted).
	mcpRaw := fmt.Sprintf(`{"runtime":{"plan":"adk","code":"adk","adk":{"provider":"gemini","api_key_file":%q}},"hydrator":{"mcp":{"servers":[{"name":"docs","tools":["search"]}]}}}`, key0400)
	mcpCfg, err := parseConfig([]byte(mcpRaw), "o.json")
	if err != nil {
		t.Fatalf("parseConfig(with mcp) = %v", err)
	}
	if !mcpCfg.hydrateActive() || !mcpCfg.usesRuntime(runtimeAgy) || !mcpCfg.usesRuntime(runtimeADK) {
		t.Fatalf("with MCP tools: hydrateActive=%v usesAgy=%v usesADK=%v", mcpCfg.hydrateActive(), mcpCfg.usesRuntime(runtimeAgy), mcpCfg.usesRuntime(runtimeADK))
	}

	// Vertex with credentials_file 0400 passes; Vertex ADC includes ~/.config/gcloud in secretFiles.
	vRaw := fmt.Sprintf(`{"runtime":{"default":"adk","adk":{"provider":"vertex","project":"demo-proj","location":"us-central1","credentials_file":%q}}}`, sa0400)
	vCfg, err := parseConfig([]byte(vRaw), "o.json")
	if err != nil || !slices.Contains(vCfg.secretFiles(), sa0400) {
		t.Fatalf("vertex SA parseConfig = %+v, %v", vCfg, err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", sa0400)
	vADCCfg, err := parseConfig([]byte(`{"runtime":{"default":"adk","adk":{"provider":"vertex","project":"demo-proj","location":"us-central1"}}}`), "o.json")
	if err != nil {
		t.Fatalf("vertex ADC parseConfig = %v", err)
	}
	if !slices.Contains(vADCCfg.secretFiles(), filepath.Join(dir, ".config", "gcloud")) || !slices.Contains(vADCCfg.secretFiles(), sa0400) {
		t.Fatalf("vertex ADC secretFiles = %v", vADCCfg.secretFiles())
	}

	// Invalid configs are rejected: legacy models key, bad runtime, missing runtime.adk, ollama, 0644 key, embedded secret.
	synthKey := "AI" + "za" + strings.Repeat("a", 35)
	for name, body := range map[string]string{
		"legacy models block":  `{"models":{"provider":"gemini"}}`,
		"bad runtime default":  `{"runtime":{"default":"other"}}`,
		"bad runtime plan":     `{"runtime":{"plan":"other"}}`,
		"missing runtime.adk":  `{"runtime":{"default":"adk"}}`,
		"explicit hydrate adk": `{"runtime":{"hydrate":"adk"}}`,
		"ollama dropped":       `{"runtime":{"default":"adk","adk":{"provider":"ollama"}}}`,
		"0644 api_key_file":    fmt.Sprintf(`{"runtime":{"default":"adk","adk":{"provider":"gemini","api_key_file":%q}}}`, key0644),
		"embedded API key":     fmt.Sprintf(`{"label":%q}`, synthKey),
	} {
		if _, err := parseConfig([]byte(body), "o.json"); err == nil {
			t.Errorf("%s: parseConfig accepted invalid config", name)
		}
	}
}

func TestHybridModelDefaultsModelListAndSharedUserADKWiring(t *testing.T) {
	dir := t.TempDir()
	key0400 := writeRuntimeSecret(t, dir, "gemini.key", "synthetic-adk-key\n", 0o400)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","supportedGenerationMethods":["generateContent"]}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	for _, k := range []string{"GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_API_VERSION"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)

	// Hybrid: plan=adk, code=agy.
	e, root := sharedEnv(t)
	hybridCfg := fmt.Sprintf(`{
		"agent_model": {"default": "gemini-4-hydrogen-high", "plan": "gemini-4-neon-high"},
		"runtime": {
			"plan": "adk",
			"code": "agy",
			"adk": {"provider": "gemini", "api_key_file": %q, "plan_model": "gemini-2.5-pro"}
		}
	}`, key0400)
	if err := os.WriteFile(e.orchPath, []byte(hybridCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	model, why, err := e.planModelChoice(planner.Input{Model: "gemini-4-argon"}, repoconfig.Config{Name: "demo", Model: "gemini-4-hydrogen-high"})
	if err != nil || model != "gemini-2.5-pro" || why != "the ADK plan model" {
		t.Fatalf("hybrid planModelChoice = %q, %q, %v; want ADK plan model without agy pick leak", model, why, err)
	}
	if gotModel, err := e.planModel(planner.Input{Model: "gemini-4-argon"}, repoconfig.Config{Name: "demo"}); err != nil || gotModel != "gemini-2.5-pro" {
		t.Fatalf("hybrid planModel = %q, %v", gotModel, err)
	}
	if am, err := e.agentModel(); err != nil || !strings.Contains(describeAgentModel(am), "Planning and triage (adk) use gemini-2.5-pro.") {
		t.Fatalf("describeAgentModel(hybrid) = %q, %v", describeAgentModel(am), err)
	}

	// Pure ADK: model list uses adk ModelLister without spawning agy, and worker wires adk.NewFactory.
	t.Setenv("PATH", t.TempDir())
	adkOnlyCfg := fmt.Sprintf(`{
		"runtime": {
			"default": "adk",
			"adk": {"provider": "gemini", "api_key_file": %q, "default_model": "gemini-2.5-pro", "plan_model": "gemini-2.5-pro", "hydrator_model": "gemini-2.5-flash", "max_steps": 50}
		}
	}`, key0400)
	if err := os.WriteFile(e.orchPath, []byte(adkOnlyCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code, err := printed(t, modelCmd, append([]string{"list"}, cliFlags(e)...)...)
	if code != 0 || err != nil {
		t.Fatalf("model list(adk) = %d, %v", code, err)
	}
	if !strings.Contains(out, "adk can run:\n  gemini-2.5-pro\tGemini 2.5 Pro") || strings.Contains(out, "agy") {
		t.Fatalf("model list(adk) output = %q", out)
	}

	// Serve --shared-user worker wires adk.NewFactory and includes ADK secret file.
	w, release, err := e.worker(filepath.Join(root, "work"), true, false)
	if err != nil {
		t.Fatalf("worker(adk) error = %v", err)
	}
	defer release()
	if !slices.Contains(w.Secrets, key0400) {
		t.Fatalf("worker.Secrets = %v, want %s", w.Secrets, key0400)
	}
	ag, err := w.NewAgent(agentrt.AgentSpec{Layout: w.Layout})
	if err != nil {
		t.Fatalf("w.NewAgent() error = %v", err)
	}
	if _, ok := ag.(*adk.Runner); !ok {
		t.Fatalf("w.NewAgent() returned %T, want *adk.Runner", ag)
	}

	// build() wires ADK planner even without --shared-user.
	appCfg, _ := json.Marshal(map[string]any{"client_id": "Iv23liTEST", "owner": "jkjamies"})
	if err := os.WriteFile(e.appPath, appCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	o, relBuild, err := e.build()
	if err != nil {
		t.Fatalf("build(adk) error = %v", err)
	}
	defer relBuild()
	if o.Triager == nil || o.Planner == nil {
		t.Fatalf("build(adk) did not wire Triager/Planner")
	}
	p, ok := o.Planner.(*planner.Planner)
	if !ok {
		t.Fatalf("o.Planner = %T, want *planner.Planner", o.Planner)
	}
	if _, ok := p.Runner.(*adk.PlanRunner); !ok {
		t.Fatalf("p.Runner = %T, want *adk.PlanRunner", p.Runner)
	}

	// Layer 2b MCP hydration in ADK mode uses adkmcp.Runner (no agy binary needed):
	// fast-skips with no unhydrated links, and degrades softly when adk-mcp.json is absent.
	envSec := writeRuntimeSecret(t, root, "mcp.token", "synthetic-mcp-secret\n", 0o400)
	adkMCPPath := filepath.Join(e.stateRoot, "adk-mcp.json")
	if err := os.WriteFile(adkMCPPath, []byte(fmt.Sprintf(`{"servers":{"docs":{"command":"echo","env_files":{"TOK":%q}}}}`, envSec)), 0o600); err != nil {
		t.Fatal(err)
	}
	mcpADKCfg := fmt.Sprintf(`{
		"runtime": {"default": "adk", "adk": {"provider": "gemini", "api_key_file": %q}},
		"hydrator": {"mcp": {"servers": [{"name": "docs", "tools": ["search"]}]}}
	}`, key0400)
	if err := os.WriteFile(e.orchPath, []byte(mcpADKCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadConfig(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	secAll := e.secretFiles(loaded)
	if !slices.Contains(secAll, adkMCPPath) || !slices.Contains(secAll, envSec) {
		t.Fatalf("e.secretFiles(adk+mcp) = %v, want %s and %s", secAll, adkMCPPath, envSec)
	}
	// Remove adk-mcp.json so syncHydratorMCP returns an empty catalog with a warning (without spawning agy).
	if err := os.Remove(adkMCPPath); err != nil {
		t.Fatal(err)
	}
	syncCat, err := e.syncHydratorMCP(context.Background())
	if err != nil || len(syncCat.Servers) != 0 || len(syncCat.Warnings) == 0 {
		t.Fatalf("syncHydratorMCP(adk missing config) = (%+v, %v), want empty catalog with warning", syncCat, err)
	}
	// Malformed orchestrator.json fails closed before running any discoverer.
	origOrch, err := os.ReadFile(e.orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.orchPath, []byte(`{"runtime":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.syncHydratorMCP(context.Background()); err == nil {
		t.Fatal("syncHydratorMCP(malformed orchestrator.json) = nil, want error")
	}
	if err := os.WriteFile(e.orchPath, origOrch, 0o600); err != nil {
		t.Fatal(err)
	}
	inBundle := &ctxbundle.Bundle{
		Version:         1,
		RecordID:        "KW-1",
		Items:           []ctxbundle.Item{{ID: "c1", Kind: "comment", Body: "hi"}},
		UnresolvedLinks: []ctxbundle.Link{{URL: "https://docs.example.com/a", Host: "docs.example.com"}},
	}
	mcpFn := liveMCPHydrator(e.orchPath, loaded, hydrator.Store{Root: filepath.Join(root, "ctx")}, e.stateRoot, "", filepath.Join(root, "plans"), e.agentModel, true, nil)
	gotBundle, _, _, err := mcpFn(context.Background(), store.Record{ID: "KW-1"}, inBundle, []string{"demo"})
	if err != nil || gotBundle == nil || len(gotBundle.Warnings) == 0 {
		t.Fatalf("liveMCPHydrator(adk missing adk-mcp.json) = (%+v, %v), want soft warning without error", gotBundle, err)
	}
}

func TestDoctorPassesWithZeroAgyBinaryOnPathInADKMode(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on PATH")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Put ONLY git on PATH: no agy, no coderabbit.
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"login": "jkjamies", "id": 1})
		case "/user/installations":
			_ = json.NewEncoder(w).Encode(map[string]any{"installations": []any{
				map[string]any{
					"account":     map[string]any{"login": "jkjamies"},
					"permissions": map[string]any{"actions": "read", "checks": "read", "statuses": "read", "contents": "write"},
				},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ghSrv.Close)

	root := filepath.Join(home, ".agy-sdlc")
	for _, d := range []string{root, filepath.Join(root, "secrets"), filepath.Join(root, "orchestrator"), filepath.Join(root, "state"), filepath.Join(root, "queue"), filepath.Join(root, "work")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	key0400 := writeRuntimeSecret(t, filepath.Join(root, "secrets"), "gemini.key", "synthetic-doctor-key\n", 0o400)
	appRaw, _ := json.Marshal(map[string]any{"client_id": "Iv23liTEST", "owner": "jkjamies", "web": ghSrv.URL, "api": ghSrv.URL})
	if err := os.WriteFile(filepath.Join(root, "github-app.json"), appRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	loginStore := githubauth.Store{Path: filepath.Join(root, "secrets", "github-user.json")}
	toks := githubauth.Tokens{
		Login:          "jkjamies",
		Access:         "gh" + "u_testtoken",
		AccessExpires:  time.Now().Add(time.Hour),
		Refresh:        "gh" + "r_testrefresh",
		RefreshExpires: time.Now().Add(60 * 24 * time.Hour),
	}
	if err := loginStore.Save(toks); err != nil {
		t.Fatal(err)
	}

	orch := fmt.Sprintf(`{
		"github": [{"repo": "demo", "clone_url": "git@github.com:jkjamies/demo.git", "base_branch": "main", "coderabbit_off": true, "checks": [{"name": "t", "command": ["/bin/true"]}]}],
		"runtime": {
			"default": "adk",
			"adk": {"provider": "gemini", "api_key_file": %q}
		}
	}`, key0400)
	if err := os.WriteFile(filepath.Join(root, "orchestrator.json"), []byte(orch), 0o600); err != nil {
		t.Fatal(err)
	}

	_, e := newFlags("doctor")
	e.reach = func(context.Context, string, string) error { return nil }
	results := e.doctor(context.Background(), filepath.Join(root, "work"), filepath.Join(home, "missing-agy-settings.json"))
	if doctor.Failed(results) {
		t.Fatalf("doctor failed in ADK-only mode without agy: %+v", results)
	}
	var names []string
	for _, r := range results {
		names = append(names, r.Name)
	}
	if slices.Contains(names, "agy") || slices.Contains(names, "agy permissions") {
		t.Fatalf("ADK-only doctor ran AGY checks: %v", names)
	}
	if !slices.Contains(names, "adk runtime") || !slices.Contains(names, "adk auth") {
		t.Fatalf("ADK-only doctor missed ADK checks: %v", names)
	}
	if slices.Contains(names, "adk mcp config") {
		t.Fatalf("doctor ran adk mcp config when hydrate stage was inactive: %v", names)
	}

	// Enabling runtime.hydrate=adk runs static adk mcp config checks (0600 passes, 0644 fails).
	mcpCfgPath := filepath.Join(root, "orchestrator", "adk-mcp.json")
	if err := os.WriteFile(mcpCfgPath, []byte(`{"servers":{"docs":{"url":"https://docs.example.com/mcp"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	orchWithMCP := fmt.Sprintf(`{
		"github": [{"repo": "demo", "clone_url": "git@github.com:jkjamies/demo.git", "base_branch": "main", "coderabbit_off": true, "checks": [{"name": "t", "command": ["/bin/true"]}]}],
		"runtime": {
			"default": "adk",
			"hydrate": "adk",
			"adk": {"provider": "gemini", "api_key_file": %q}
		}
	}`, key0400)
	if err := os.WriteFile(filepath.Join(root, "orchestrator.json"), []byte(orchWithMCP), 0o600); err != nil {
		t.Fatal(err)
	}
	resMCP := e.doctor(context.Background(), filepath.Join(root, "work"), filepath.Join(home, "missing-agy-settings.json"))
	if doctor.Failed(resMCP) {
		t.Fatalf("doctor with valid adk-mcp.json failed: %+v", resMCP)
	}
	var mcpNames []string
	for _, r := range resMCP {
		mcpNames = append(mcpNames, r.Name)
	}
	if !slices.Contains(mcpNames, "adk mcp config") {
		t.Fatalf("doctor missed adk mcp config check: %v", mcpNames)
	}
	if err := os.Chmod(mcpCfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	resWeak := e.doctor(context.Background(), filepath.Join(root, "work"), filepath.Join(home, "missing-agy-settings.json"))
	if !doctor.Failed(resWeak) {
		t.Fatalf("doctor with 0644 adk-mcp.json passed, want fail: %+v", resWeak)
	}
}

func TestADKPlannerEndToEndParityAgainstTempGitRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	makeRepo := func(fileName, content string) string {
		t.Helper()
		src := t.TempDir()
		bare := filepath.Join(t.TempDir(), "repo.git")
		gitExec(t, src, "init", "-q", "-b", "main")
		if err := os.WriteFile(filepath.Join(src, fileName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitExec(t, src, "add", "-A")
		gitExec(t, src, "commit", "-q", "-m", "init")
		gitExec(t, src, "clone", "--bare", "-q", src, bare)
		return "file://" + bare
	}
	remoteA := makeRepo("app.go", "package app\nfunc Handle() string { return \"ok\" }\n")
	remoteB := makeRepo("docs.md", "# Docs\n")

	var mu sync.Mutex
	step := 0
	responses := []string{
		// 1. Route: list_dir then submit_route
		ssePlanCall("list_dir", map[string]any{"path": "."}, 40, 10),
		ssePlanCall("submit_route", map[string]any{"repos": []any{"app"}}, 60, 15),
		// 2. Triage: grep_search then submit_triage
		ssePlanCall("grep_search", map[string]any{"query": "Handle"}, 50, 10),
		ssePlanCall("submit_triage", map[string]any{"workable": true, "kind": "feature", "risk": "low", "reason": "Scoped change in app.go."}, 70, 20),
		// 3. TriageAndPlan: read_file then submit_triage_plan
		ssePlanCall("read_file", map[string]any{"path": "app.go"}, 60, 10),
		ssePlanCall("submit_triage_plan", map[string]any{
			"workable":  true,
			"kind":      "feature",
			"risk":      "low",
			"reason":    "Update Handle.",
			"plan":      "Update Handle in app.go to return v2.",
			"questions": []any{"Return uppercase? (Recommended: lowercase)"},
			"targets":   []any{map[string]any{"path": "app.go", "symbols": []any{"Handle"}, "why": "return value"}},
		}, 90, 30),
		// 4. GrillPlan discussion follow-up: submit_plan with resolved questions and verified target
		ssePlanCall("submit_plan", map[string]any{
			"plan":      "Update Handle in app.go to return lowercase v2 per owner reply.",
			"questions": []any{},
			"targets":   []any{map[string]any{"path": "app.go", "symbols": []any{"Handle"}, "why": "return value"}},
		}, 80, 25),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		idx := step
		step++
		mu.Unlock()
		if idx >= len(responses) {
			http.Error(w, "unexpected call", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, responses[idx])
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	key0400 := writeRuntimeSecret(t, dir, "gemini.key", "synthetic-e2e-key\n", 0o400)
	for _, k := range []string{"GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_API_VERSION"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)

	ly, err := layout.New(filepath.Join(dir, "work"), filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	repos := []repoconfig.Config{
		{Name: "app", CloneURL: remoteA, BaseBranch: "main"},
		{Name: "docs", CloneURL: remoteB, BaseBranch: "main"},
	}
	p := &planner.Planner{
		Layout: ly,
		Runner: adk.NewPlanRunner(adk.Config{
			Models:       models.Config{Provider: models.ProviderGemini, APIKeyFile: key0400},
			DefaultModel: models.DefaultPlanModel,
			MaxSteps:     10,
		}),
		Repos: func(name string) (repoconfig.Config, error) {
			for _, r := range repos {
				if r.Name == name {
					return r, nil
				}
			}
			return repoconfig.Config{}, fmt.Errorf("unknown repo %s", name)
		},
		ModelWhy: func(planner.Input, repoconfig.Config) (string, string, error) {
			return models.DefaultPlanModel, "the ADK plan model", nil
		},
	}

	routed, err := p.Route(context.Background(), planner.Input{ID: "KW-92", Key: "KW-92", Title: "Update Handle", Body: "Change Handle."}, repos)
	if err != nil || !slices.Equal(routed, []string{"app"}) {
		t.Fatalf("Route() = %v, %v", routed, err)
	}
	tr, err := p.Triage(context.Background(), planner.Input{ID: "KW-92", Key: "KW-92", Repo: "app", Title: "Update Handle", Body: "Change Handle."})
	if err != nil || !tr.Workable || tr.Kind != "feature" {
		t.Fatalf("Triage() = %+v, %v", tr, err)
	}
	comb, err := p.TriageAndPlan(context.Background(), planner.Input{ID: "KW-92", Key: "KW-92", Repo: "app", Title: "Update Handle", Body: "Change Handle."})
	if err != nil || !comb.Triage.Workable || len(comb.Questions) != 1 || len(comb.Targets) != 1 || comb.Targets[0].BlobSHA == "" {
		t.Fatalf("TriageAndPlan() = %+v, %v", comb, err)
	}
	res, sr, err := p.TargetPlanStage(context.Background(), planner.Input{
		ID:         "KW-92",
		Key:        "KW-92",
		Repo:       "app",
		Title:      "Update Handle",
		Body:       "Change Handle.",
		Kind:       "feature",
		Risk:       "low",
		PriorPlan:  comb.Plan,
		Discussion: []string{"Q: Return uppercase?\nA: Lowercase please."},
	})
	if err != nil || sr == nil || len(res.Questions) != 0 || len(res.Targets) != 1 || res.Targets[0].BlobSHA == "" || res.PlanBaseSHA == "" {
		t.Fatalf("TargetPlanStage() = %+v, %+v, %v", res, sr, err)
	}
}

func TestADKAndHybridModelSetSetupStateModelsListAndInit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1beta/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3.5-flash","displayName":"Gemini 3.5 Flash","supportedGenerationMethods":["generateContent"]}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	for _, k := range []string{"GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_API_VERSION", "GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)
	t.Setenv("PATH", t.TempDir()) // prove zero agy binary needed on ADK-only paths

	e, dir := sharedEnv(t)
	keyPath := writeRuntimeSecret(t, dir, "gemini.key", "synthetic-adk-ui-key\n", 0o400)
	if err := os.WriteFile(e.appPath, []byte(`{"owner":"jkjamies","auth_mode":"token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	orchPath := e.orchPath
	adkJSON := fmt.Sprintf(`{"runtime":{"default":"adk","adk":{"provider":"gemini","api_key_file":%q}}}`, keyPath)
	if err := os.WriteFile(orchPath, []byte(adkJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. ADK-only model set updates runtime.adk.* (never agent_model.{default,plan,hydrator}) while keeping rules
	// and preserving full Vertex resource-path model IDs.
	defM := "gemini-3.5-flash"
	planM := "publishers/google/models/gemini-3.1-pro-preview"
	hydM := "gemini-3.5-flash-lite"
	rules := []string{"docs = gemini-3.5-flash"}
	said, err := e.setAgentModel(agentModelChange{Default: &defM, Plan: &planM, Hydrator: &hydM, Rules: &rules})
	if err != nil {
		t.Fatalf("setAgentModel(adk) error = %v", err)
	}
	for _, want := range []string{"gemini-3.5-flash", "publishers/google/models/gemini-3.1-pro-preview", "gemini-3.5-flash-lite"} {
		if !strings.Contains(said, want) {
			t.Errorf("setAgentModel(adk) reply missing %q: %s", want, said)
		}
	}
	cfg, err := loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig after ADK setAgentModel error = %v", err)
	}
	if cfg.Runtime == nil || cfg.Runtime.ADK == nil || cfg.Runtime.ADK.DefaultModel != defM || cfg.Runtime.ADK.PlanModel != planM || cfg.Runtime.ADK.HydratorModel != hydM {
		t.Fatalf("runtime.adk after setAgentModel = %+v", cfg.Runtime)
	}
	if cfg.AgentModel == nil || cfg.AgentModel.Default != "" || cfg.AgentModel.Plan != "" || cfg.AgentModel.Hydrator != "" || len(cfg.AgentModel.Rules) != 1 {
		t.Fatalf("agent_model after ADK setAgentModel = %+v, want only rules", cfg.AgentModel)
	}

	// 2. Setup state reflects ADK defaults/overrides and marks agy unused; setup.AgyModels lists ADK models without agy.
	s := &setup{e: e, work: filepath.Join(dir, "work"), settings: filepath.Join(dir, "missing-agy-settings.json")}
	st := s.State()
	if !st.Agy.Unused || st.Agy.Problem != "" || len(st.Agy.Missing) != 0 {
		t.Fatalf("setup.State().Agy (adk-only) = %+v, want Unused=true", st.Agy)
	}
	if st.Agent.Default != defM || st.Agent.Plan != planM || st.Agent.Hydrator != hydM || st.Agent.Builtin != models.DefaultModel || st.Agent.BuiltinPlan != models.DefaultPlanModel || st.Agent.BuiltinHydrator != models.DefaultHydratorModel {
		t.Fatalf("setup.State().Agent (adk-only) = %+v", st.Agent)
	}
	listed, err := s.AgyModels(context.Background())
	if err != nil || len(listed) != 1 || listed[0].ID != "gemini-3.5-flash" {
		t.Fatalf("setup.AgyModels(adk-only) = %+v, %v", listed, err)
	}

	// 3. orchestrator init on existing ADK-only config omits agy-rules output.
	initRoot := filepath.Join(dir, "init-home")
	if err := os.MkdirAll(initRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	initOrch := filepath.Join(initRoot, "orchestrator.json")
	initApp := filepath.Join(initRoot, "github-app.json")
	if err := os.WriteFile(initOrch, []byte(adkJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(initApp, []byte(`{"owner":"jkjamies","auth_mode":"token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	initOut := captureStdout(t, func() {
		code, ierr := initCmd([]string{
			"--orchestrator", initOrch,
			"--app", initApp,
			"--state", filepath.Join(initRoot, "own"),
			"--queue", filepath.Join(initRoot, "queue"),
			"--outputs", filepath.Join(initRoot, "state"),
			"--work", filepath.Join(initRoot, "work"),
		})
		if code != 0 || ierr != nil {
			t.Fatalf("initCmd(adk-only) = %d, %v", code, ierr)
		}
	})
	if strings.Contains(initOut, "agy needs exactly these") || strings.Contains(initOut, "agy-rules") {
		t.Errorf("initCmd(adk-only) unexpectedly printed agy-rules guidance:\n%s", initOut)
	}

	// 4. Hybrid mode (code/hydrate=agy, plan=adk) routes each stage strictly to its own config block.
	hybridJSON := fmt.Sprintf(`{"runtime":{"default":"agy","plan":"adk","adk":{"provider":"gemini","api_key_file":%q}}}`, keyPath)
	if err := os.WriteFile(orchPath, []byte(hybridJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	agyDef := "gemini-4-hydrogen-high"
	adkPlan := "gemini-3.1-pro-preview"
	agyHyd := "gemini-3.8-flash-low"
	if _, err := e.setAgentModel(agentModelChange{Default: &agyDef, Plan: &adkPlan, Hydrator: &agyHyd}); err != nil {
		t.Fatalf("setAgentModel(hybrid) error = %v", err)
	}
	hcfg, err := loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig(hybrid) error = %v", err)
	}
	if hcfg.AgentModel == nil || hcfg.AgentModel.Default != agyDef || hcfg.AgentModel.Plan != "" || hcfg.AgentModel.Hydrator != agyHyd {
		t.Fatalf("hybrid agent_model = %+v", hcfg.AgentModel)
	}
	if hcfg.Runtime == nil || hcfg.Runtime.ADK == nil || hcfg.Runtime.ADK.DefaultModel != "" || hcfg.Runtime.ADK.PlanModel != adkPlan || hcfg.Runtime.ADK.HydratorModel != "" {
		t.Fatalf("hybrid runtime.adk = %+v", hcfg.Runtime.ADK)
	}
	hst := s.State()
	if hst.Agy.Unused {
		t.Fatalf("hybrid setup.State().Agy.Unused = true, want false")
	}
	if hst.Agent.Default != agyDef || hst.Agent.Plan != adkPlan || hst.Agent.Hydrator != agyHyd || hst.Agent.Builtin != task.DefaultModel || hst.Agent.BuiltinPlan != models.DefaultPlanModel || hst.Agent.BuiltinHydrator != task.DefaultHydratorModel {
		t.Fatalf("hybrid setup.State().Agent = %+v", hst.Agent)
	}
	// Hybrid model listing returns ADK models alongside the agy error when agy is absent.
	hybridListed, hybridErr := s.AgyModels(context.Background())
	if hybridErr == nil || !strings.Contains(hybridErr.Error(), "agy:") || len(hybridListed) != 1 || hybridListed[0].ID != "gemini-3.5-flash" || !strings.HasPrefix(hybridListed[0].Label, "adk · ") {
		t.Fatalf("setup.AgyModels(hybrid without agy) = %+v, %v", hybridListed, hybridErr)
	}
}
