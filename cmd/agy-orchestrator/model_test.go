package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/orchestrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// printed runs cmd with args and returns what it printed, its code and its
// error.
func printed(t *testing.T, cmd func([]string) (int, error), args ...string) (string, int, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	code, cerr := cmd(args)
	os.Stdout = saved
	w.Close()
	var out bytes.Buffer
	out.ReadFrom(r)
	return out.String(), code, cerr
}

// agentModelIn is the orchestrator config's agent_model, as the file holds
// it, and whether it holds one.
func agentModelIn(t *testing.T, path string) (orchestrator.AgentModel, bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		AgentModel *orchestrator.AgentModel `json:"agent_model"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.AgentModel == nil {
		return orchestrator.AgentModel{}, false
	}
	return *c.AgentModel, true
}

func TestModelSetChangesTheDefaultAndTheRules(t *testing.T) {
	e, _ := setupEnv(t, "")
	flags := cliFlags(e)
	run := func(args ...string) {
		t.Helper()
		if code, err := modelCmd(append(args, flags...)); code != 0 || err != nil {
			t.Fatalf("model %q = %d, %v", args, code, err)
		}
	}
	run("set", "--default", "gemini-3.8-flash-medium", "--route", "gemini-helium-high", "--triage", "gemini-4-neon-medium", "--plan", "gemini-4-neon-high", "--hydrator", "gemini-4-hydrogen-high", "--rule", "feature high = gemini-4-hydrogen-high", "--rule", "docs = gemini-3.8-flash-low")
	m, ok := agentModelIn(t, e.orchPath)
	if !ok || m.Default != "gemini-3.8-flash-medium" || m.Route != "gemini-helium-high" || m.Triage != "gemini-4-neon-medium" || m.Plan != "gemini-4-neon-high" || m.Hydrator != "gemini-4-hydrogen-high" || len(m.Rules) != 2 || m.Rules[0] != (orchestrator.ModelRule{Kind: "feature", Risk: "high", Model: "gemini-4-hydrogen-high"}) {
		t.Fatalf("agent_model = %+v", m)
	}
	// What isn't given stays as it was.
	run("set", "--default", "gemini-3.8-flash-high")
	if m, _ := agentModelIn(t, e.orchPath); m.Default != "gemini-3.8-flash-high" || m.Route != "gemini-helium-high" || m.Triage != "gemini-4-neon-medium" || m.Plan != "gemini-4-neon-high" || m.Hydrator != "gemini-4-hydrogen-high" || len(m.Rules) != 2 {
		t.Fatalf("agent_model = %+v; the route, triage, plan, hydrator, and rules stay", m)
	}
	run("set", "--no-rules")
	if m, _ := agentModelIn(t, e.orchPath); len(m.Rules) != 0 || m.Default != "gemini-3.8-flash-high" || m.Route != "gemini-helium-high" || m.Triage != "gemini-4-neon-medium" || m.Plan != "gemini-4-neon-high" || m.Hydrator != "gemini-4-hydrogen-high" {
		t.Fatalf("agent_model = %+v; the default, route, triage, plan, and hydrator stay", m)
	}
	// With nothing set, the config holds no agent_model at all: its one form.
	run("set", "--default=", "--route=", "--triage=", "--plan=", "--hydrator=")
	if m, ok := agentModelIn(t, e.orchPath); ok {
		t.Fatalf("agent_model = %+v; want none", m)
	}
	before, _ := os.ReadFile(e.orchPath)
	for _, args := range [][]string{
		{"set"},
		{"set", "--rule", "urgent = argon"},
		{"set", "--default", "--sandbox=false"},
		{"set", "--route", "--sandbox=false"},
		{"set", "--triage", "--sandbox=false"},
		{"set", "--plan", "--sandbox=false"},
		{"set", "--hydrator", "--sandbox=false"},
		{"set", "--rule", "docs = flash", "--no-rules"},
		{"set", "extra"},
		{"nope"},
		{},
	} {
		if code, err := modelCmd(append(args, flags...)); code == 0 || err == nil {
			t.Errorf("model %q = %d, %v; want a refusal", args, code, err)
		}
	}
	if after, _ := os.ReadFile(e.orchPath); !bytes.Equal(before, after) {
		t.Errorf("a refused change wrote the config:\n%s", after)
	}
}

func TestModelListSaysHowModelsAreChosenAndWhatAgyRuns(t *testing.T) {
	e, _ := setupEnv(t, "")
	flags := cliFlags(e)
	if code, err := modelCmd(append([]string{"set", "--route", "gemini-helium-high", "--plan", "gemini-4-neon-high", "--rule", "high = gemini-4-hydrogen-high"}, flags...)); code != 0 || err != nil {
		t.Fatal(err)
	}
	// No agy on the path: the rest is still said.
	t.Setenv("PATH", t.TempDir())
	out, code, err := printed(t, modelCmd, append([]string{"list"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("model list = %d, %v", code, err)
	}
	for _, want := range []string{
		"else the 1 rule's, if its triage fits it",
		"high = gemini-4-hydrogen-high",
		"the built-in " + task.DefaultModel,
		"Routing uses gemini-helium-high",
		"Triage uses gemini-4-neon-high (from plan)",
		"Planning uses gemini-4-neon-high",
		"Context hydration uses the built-in " + task.DefaultHydratorModel,
		"agy didn't list its models",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("model list lacks %q, printing:\n%s", want, out)
		}
	}
	// With no orchestrator config yet, nothing is set, and that is said.
	none := append([]string{"list"}, flags...)
	none[2] = filepath.Join(t.TempDir(), "orchestrator.json")
	out, code, err = printed(t, modelCmd, none...)
	if code != 0 || err != nil {
		t.Fatalf("model list with no config = %d, %v, printing:\n%s", code, err, out)
	}
	for _, want := range []string{
		"else the built-in " + task.DefaultModel,
		"Routing uses the model picked for the ticket, else the built-in " + task.DefaultRouteModel + ".",
		"Triage uses the model picked for the ticket, else its repo config's model, else the built-in " + task.DefaultTriageModel + ".",
		"Planning uses the model picked for the ticket, else its repo config's model, else the built-in " + task.DefaultPlanModel + ".",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("model list with no config lacks %q, printing:\n%s", want, out)
		}
	}
	// An agy that lists them.
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf 'Fetching available models...\\ngemini-4-argon\\tGemini 4 Argon\\n'\n"
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if out, _, _ = printed(t, modelCmd, append([]string{"list"}, flags...)...); !strings.Contains(out, "agy can run:\n  gemini-4-argon\tGemini 4 Argon") {
		t.Fatalf("model list printed:\n%s", out)
	}
}

func TestModelPickSetsOneTicketsModel(t *testing.T) {
	root := t.TempDir()
	flags := []string{"--state", filepath.Join(root, "own"), "--outputs", filepath.Join(root, "out")}
	table := store.Dir{Root: filepath.Join(root, "own", "table")}
	if err := table.Put(store.Record{ID: "KW-12", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-12"}}); err != nil {
		t.Fatal(err)
	}
	pick := func(model string) store.Record {
		t.Helper()
		if code, err := modelCmd(append([]string{"pick", "KW-12", model}, flags...)); code != 0 || err != nil {
			t.Fatalf("model pick %s = %d, %v", model, code, err)
		}
		rec, _, _ := table.Get("KW-12")
		return rec
	}
	if rec := pick("gemini-4-argon"); rec.Model != "gemini-4-argon" {
		t.Fatalf("record = %+v", rec)
	}
	if rec := pick("auto"); rec.Model != "" {
		t.Fatalf("record = %+v; auto lets the rules choose", rec)
	}
	for _, args := range [][]string{{"pick", "KW-12"}, {"pick", "KW-12", "--sandbox=false"}, {"pick", "KW-99", "argon"}} {
		if code, err := modelCmd(append(args, flags...)); code == 0 || err == nil {
			t.Errorf("model %q = %d, %v; want a refusal", args, code, err)
		}
	}
	// With the orchestrator running, the pick goes to it as a request, which
	// it takes up between passes; here nothing does.
	quickRequests(t)
	requestWait = 50 * time.Millisecond
	release, err := lock.Acquire(filepath.Join(root, "own", "locks"), "orchestrator")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if code, err := modelCmd(append([]string{"pick", "KW-12", "argon"}, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), "hasn't taken up the model of KW-12") {
		t.Fatalf("model pick while running = %d, %v", code, err)
	}
}

func TestDescribeAgentModelPlanFallback(t *testing.T) {
	e, _ := setupEnv(t, "")
	flags := cliFlags(e)
	setOut, code, err := printed(t, modelCmd, append([]string{"set", "--default", "gemini-3.8-flash-medium", "--plan="}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("model set = %d, %v", code, err)
	}
	wants := []string{
		"Routing uses the model picked for the ticket, else gemini-3.8-flash-medium.",
		"Triage uses the model picked for the ticket, else its repo config's model, else gemini-3.8-flash-medium.",
		"Planning uses the model picked for the ticket, else its repo config's model, else gemini-3.8-flash-medium.",
	}
	for _, want := range wants {
		if !strings.Contains(setOut, want) {
			t.Fatalf("model set confirmation = %q; want %q", setOut, want)
		}
	}
	t.Setenv("PATH", t.TempDir())
	listOut, code, err := printed(t, modelCmd, append([]string{"list"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("model list = %d, %v", code, err)
	}
	for _, want := range wants {
		if !strings.Contains(listOut, want) {
			t.Fatalf("model list output = %q; want %q", listOut, want)
		}
	}
}
