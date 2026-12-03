package agy

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

// modelAnswer is what agy 1.3.6 printed for agy -p /model --output-format
// json --model gemini-3.8-flash: the name it was given, resolved.
const modelAnswer = `{"conversation_id":"","status":"SUCCESS","response":"gemini-3.8-flash-high\tGemini 3.8 Flash (High)\n","duration_seconds":0,"num_turns":0,` +
	`"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},` +
	`"command":{"name":"model","data":{"id":"gemini-3.8-flash-high","label":"Gemini 3.8 Flash (High)","effort":"high","is_default":false}}}`

func TestResolveAsksAgysModelCommandForTheRunsModel(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret-token")
	r, out := fake(t, "AGY_FAKE_STDOUT="+modelAnswer)
	r.Model = "gemini-3.8-flash"
	dir := t.TempDir()
	m, err := r.Resolve(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if m != (agentrt.Model{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)", Effort: "high"}) {
		t.Fatalf("Resolve() = %+v; want the model agy resolved the name to", m)
	}
	s := startedAs(t, out)
	if want := []string{"-p", "/model", "--output-format", "json", "--model", "gemini-3.8-flash"}; !slices.Equal(s.Args, want) {
		t.Fatalf("args = %q\nwant   %q", s.Args, want)
	}
	got, _ := filepath.EvalSymlinks(s.Dir)
	if want, _ := filepath.EvalSymlinks(dir); got != want {
		t.Errorf("agy ran in %s, not %s", got, want)
	}
	for _, kv := range s.Env {
		if strings.Contains(kv, "secret-") {
			t.Errorf("agy got %s", strings.SplitN(kv, "=", 2)[0])
		}
	}

	// Without a model, agy says which it uses of itself.
	r, out = fake(t, "AGY_FAKE_STDOUT="+modelAnswer)
	if _, err := r.Resolve(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if got, want := startedAs(t, out).Args, []string{"-p", "/model", "--output-format", "json"}; !slices.Equal(got, want) {
		t.Fatalf("args = %q\nwant   %q", got, want)
	}
}

func TestResolveRefusesAnAnswerThatNamesNoModel(t *testing.T) {
	for name, env := range map[string][]string{
		"agy failed":         {"AGY_FAKE_EXIT=3", "AGY_FAKE_STDOUT=" + modelAnswer},
		"not JSON":           {"AGY_FAKE_STDOUT=gemini-3.8-flash-high"},
		"no success":         {`AGY_FAKE_STDOUT={"status":"ERROR","command":{"name":"model","data":{"id":"x"}}}`},
		"another command":    {`AGY_FAKE_STDOUT={"status":"SUCCESS","command":{"name":"effort","data":{"id":"x"}}}`},
		"a model with no ID": {`AGY_FAKE_STDOUT={"status":"SUCCESS","command":{"name":"model","data":{"label":"Gemini"}}}`},
	} {
		r, _ := fake(t, env...)
		if m, err := r.Resolve(t.Context(), t.TempDir()); err == nil {
			t.Errorf("%s: Resolve() = %+v; want an error", name, m)
		}
	}
}

func TestParseReadsEveryKindOfToken(t *testing.T) {
	// A run's usage as agy 1.3.6 reported it: input and output make the
	// total, and thinking is counted in output.
	run := Parse(agentrt.Run{Stdout: []byte(`{"conversation_id":"c1","status":"SUCCESS","structured_output":{"outcome":"done"},` +
		`"usage":{"input_tokens":81723,"output_tokens":7346,"thinking_tokens":5872,"cache_read_tokens":431529,"total_tokens":89069}}`)})
	want := agentrt.Usage{InputTokens: 81723, OutputTokens: 7346, ThinkingTokens: 5872, CacheReadTokens: 431529, TotalTokens: 89069}
	if u := run.Envelope.Usage; u == nil || *u != want {
		t.Fatalf("Usage = %+v; want %+v", u, want)
	}
}

// listed is what agy 1.3.6 printed for agy models: a line saying it is
// fetching them, then each model's ID and label, tab-separated.
const listed = "Fetching available models...\ngemini-3.8-flash-high\tGemini 3.8 Flash (High)\ngemini-3.8-flash-medium\tGemini 3.8 Flash (Medium)\ngemini-3.8-flash-low\tGemini 3.8 Flash (Low)\n"

func TestModelsListsWhatAgyCanRun(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret-token")
	r, out := fake(t, "AGY_FAKE_STDOUT="+listed)
	dir := t.TempDir()
	models, err := r.Models(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []agentrt.Model{{ID: "gemini-3.8-flash-high", Label: "Gemini 3.8 Flash (High)"}, {ID: "gemini-3.8-flash-medium", Label: "Gemini 3.8 Flash (Medium)"},
		{ID: "gemini-3.8-flash-low", Label: "Gemini 3.8 Flash (Low)"}}
	if !slices.Equal(models, want) {
		t.Fatalf("Models() = %+v\nwant %+v", models, want)
	}
	s := startedAs(t, out)
	if !slices.Equal(s.Args, []string{"models"}) {
		t.Fatalf("args = %q", s.Args)
	}
	got, _ := filepath.EvalSymlinks(s.Dir)
	if want, _ := filepath.EvalSymlinks(dir); got != want {
		t.Errorf("agy ran in %s, not %s", got, want)
	}
	for _, kv := range s.Env {
		if strings.Contains(kv, "secret-") {
			t.Errorf("agy got %s", strings.SplitN(kv, "=", 2)[0])
		}
	}
}

func TestModelsRefusesAListOfNone(t *testing.T) {
	for name, env := range map[string][]string{
		"agy failed":               {"AGY_FAKE_EXIT=1", "AGY_FAKE_STDOUT=" + listed},
		"nothing listed":           {"AGY_FAKE_STDOUT=Fetching available models...\n"},
		"names that aren't models": {"AGY_FAKE_STDOUT=-x\tA flag\nnot a model\n"},
	} {
		r, _ := fake(t, env...)
		if models, err := r.Models(t.Context(), t.TempDir()); err == nil {
			t.Errorf("%s: Models() = %+v; want an error", name, models)
		}
	}
}
