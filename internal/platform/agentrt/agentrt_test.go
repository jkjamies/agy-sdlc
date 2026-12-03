package agentrt

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestResolveSchemaExtendsTheReportSchema(t *testing.T) {
	type schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var report, resolve schema
	if err := json.Unmarshal([]byte(ReportSchema), &report); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(ResolveSchema), &resolve); err != nil {
		t.Fatal(err)
	}
	compact := func(b []byte) string {
		var out bytes.Buffer
		if err := json.Compact(&out, b); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for name, def := range report.Properties {
		if compact(resolve.Properties[name]) != compact(def) {
			t.Errorf("property %s differs between the schemas", name)
		}
	}
	for _, r := range append(report.Required, "threads") {
		if !slices.Contains(resolve.Required, r) {
			t.Errorf("ResolveSchema doesn't require %s", r)
		}
	}
}

func TestSchemasDeclareEveryNodeType(t *testing.T) {
	type node struct {
		Type       string          `json:"type"`
		Properties map[string]node `json:"properties"`
		Items      *node           `json:"items"`
	}
	var check func(path string, n node)
	check = func(path string, n node) {
		if n.Type == "" {
			t.Errorf("%s omits \"type\" (required by Gemini functionDeclaration)", path)
		}
		for k, prop := range n.Properties {
			check(path+"."+k, prop)
		}
		if n.Items != nil {
			check(path+"[]", *n.Items)
		}
	}
	for name, raw := range map[string]string{
		"ReportSchema":  ReportSchema,
		"ResolveSchema": ResolveSchema,
	} {
		var root node
		if err := json.Unmarshal([]byte(raw), &root); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, root)
	}
}

func TestEnvelopeErrorDetailAndProblem(t *testing.T) {
	tok := "gh" + "p_" + strings.Repeat("d4E5", 9)
	cases := map[string]struct {
		raw  json.RawMessage
		want string
	}{
		"empty":           {nil, ""},
		"null":            {json.RawMessage(`null`), ""},
		"blank string":    {json.RawMessage(`"  \n\t "`), ""},
		"empty object":    {json.RawMessage(`{}`), ""},
		"non message":     {json.RawMessage(`123`), ""},
		"string":          {json.RawMessage(`"failed to start conversation:\n\tbackend returned an empty conversation id"`), "failed to start conversation: backend returned an empty conversation id"},
		"message object":  {json.RawMessage(`{"message":"503 Service Unavailable"}`), "503 Service Unavailable"},
		"long string":     {json.RawMessage(`"` + strings.Repeat("a", maxErrorDetailRunes+10) + `"`), strings.Repeat("a", maxErrorDetailRunes) + "..."},
		"secret past cap": {json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + " " + tok + `"`), withheldText},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := (Envelope{Error: tc.raw}).ErrorDetail(); got != tc.want {
				t.Fatalf("ErrorDetail(%s) mismatched expected output", name)
			}
		})
	}

	rExitNoErr := Run{ExitCode: 2, Envelope: Envelope{Status: "ERROR"}}
	if got := rExitNoErr.Problem(); got != "agy exited 2" {
		t.Fatalf("Problem(exit without error) = %q, want %q", got, "agy exited 2")
	}
	rExitWithErr := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"503 Service Unavailable"`)}}
	if got := rExitWithErr.Problem(); got != "agy exited 1: 503 Service Unavailable" {
		t.Fatalf("Problem(exit with error) = %q, want %q", got, "agy exited 1: 503 Service Unavailable")
	}
	rStatusNoErr := Run{Envelope: Envelope{Status: "ERROR"}}
	if got := rStatusNoErr.Problem(); got != `agy status "ERROR"` {
		t.Fatalf("Problem(status without error) = %q, want %q", got, `agy status "ERROR"`)
	}
	rStatusWithErr := Run{Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`{"message":"backend down"}`)}}
	if got := rStatusWithErr.Problem(); got != `agy status "ERROR": backend down` {
		t.Fatalf("Problem(status with error) = %q, want %q", got, `agy status "ERROR": backend down`)
	}
	validOutput := json.RawMessage(`{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]}`)
	scrubCases := map[string]struct {
		run  Run
		want string
	}{
		"status secret": {
			Run{Envelope: Envelope{Status: "bad " + tok}},
			`agy status "` + withheldText + `"`,
		},
		"status secret with detail": {
			Run{Envelope: Envelope{Status: "bad " + tok, Error: json.RawMessage(`"backend down"`)}},
			`agy status "` + withheldText + `": backend down`,
		},
		"outcome secret": {
			Run{
				Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: validOutput},
				Report:   Report{Outcome: "bad " + tok},
			},
			`agy report has outcome "` + withheldText + `"`,
		},
		"status whitespace not accepted": {
			Run{Envelope: Envelope{Status: " SUCCESS \n"}},
			`agy status "SUCCESS"`,
		},
		"outcome whitespace not accepted": {
			Run{
				Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: validOutput},
				Report:   Report{Outcome: " done\t"},
			},
			`agy report has outcome "done"`,
		},
	}
	for name, tc := range scrubCases {
		t.Run(name, func(t *testing.T) {
			if got := tc.run.Problem(); got != tc.want {
				t.Fatalf("Problem(%s) mismatched expected output", name)
			}
		})
	}
}

func TestProblems(t *testing.T) {
	validOutput := json.RawMessage(`{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]}`)
	cases := map[string]struct {
		run  Run
		want string
	}{
		"trusted": {
			Run{
				Envelope: Envelope{ConversationID: "c1", Status: "SUCCESS", StructuredOutput: validOutput, Usage: &Usage{TotalTokens: 10}},
				Report:   Report{Outcome: "done"},
			},
			"",
		},
		"stalled turn":              {Run{ExitCode: -1, Stalled: 20 * time.Minute}, "agy stalled for 20m0s without output"},
		"max duration turn":         {Run{ExitCode: -1, TimedOut: 2 * time.Hour}, "agy exceeded 2h0m0s max duration"},
		"adk incomplete reason":     {Run{Runtime: "adk", Incomplete: true, IncompleteReason: "reached max_steps (150)"}, "adk turn incomplete: reached max_steps (150)"},
		"adk incomplete env detail": {Run{Runtime: "adk", Incomplete: true, Envelope: Envelope{Error: json.RawMessage(`"429 rate limit"`)}}, "adk turn incomplete: 429 rate limit"},
		"adk incomplete bare":       {Run{Runtime: "adk", Incomplete: true}, "adk turn incomplete"},
		"adk missing usage":         {Run{Runtime: "adk", Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: validOutput}, Report: Report{Outcome: "done"}}, "adk reported no token usage"},
		"no conversation id":        {Run{Envelope: Envelope{Status: "SUCCESS", StructuredOutput: validOutput, Usage: &Usage{TotalTokens: 1}}, Report: Report{Outcome: "done"}}, "no conversation id"},
		"null structured output":    {Run{Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: json.RawMessage(`null`)}}, "no structured output"},
		"missing structured output": {Run{Envelope: Envelope{ConversationID: "c", Status: "SUCCESS"}}, "no structured output"},
		"unknown outcome":           {Run{Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: validOutput}, Report: Report{Outcome: "maybe"}}, `outcome "maybe"`},
		"no usage":                  {Run{Envelope: Envelope{ConversationID: "c", Status: "SUCCESS", StructuredOutput: validOutput}, Report: Report{Outcome: "done"}}, "no token usage"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := tc.run.Problem()
			if tc.want == "" {
				if got != "" {
					t.Fatalf("Problem() = %q, want empty", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("Problem() = %q, want it to mention %q", got, tc.want)
			}
		})
	}
}

func TestParseReport(t *testing.T) {
	if rep, err := ParseReport(nil); err != nil || rep.Outcome != "" {
		t.Fatalf("ParseReport(nil) = %+v, %v", rep, err)
	}
	if rep, err := ParseReport(json.RawMessage(`null`)); err != nil || rep.Outcome != "" {
		t.Fatalf("ParseReport(null) = %+v, %v", rep, err)
	}
	raw := json.RawMessage(`{"outcome":"done","summary":"s","files_changed":["a.go"],"checks_run":["go test ./..."],"threads":[{"id":"T1","verdict":"fixed","note":"done"}]}`)
	rep, err := ParseReport(raw)
	if err != nil || rep.Outcome != "done" || rep.Summary != "s" || len(rep.Threads) != 1 || rep.Threads[0].ID != "T1" {
		t.Fatalf("ParseReport(valid) = %+v, %v", rep, err)
	}
	if _, err := ParseReport(json.RawMessage(`{invalid`)); err == nil {
		t.Fatal("ParseReport(invalid) = nil error, want error")
	}
}

func TestAgentSpecModelResolution(t *testing.T) {
	for _, tc := range []struct {
		taskModel, cfgModel, fallback, want string
	}{
		{"task-model", "repo-model", "adk-default", "task-model"},
		{"", "repo-model", "adk-default", "repo-model"},
		{"", "", "adk-default", "adk-default"},
		{"", "", "", task.DefaultModel},
	} {
		spec := AgentSpec{
			Task:   task.Task{Budget: task.Budget{Model: tc.taskModel}},
			Config: repoconfig.Config{Model: tc.cfgModel},
		}
		if got := spec.ModelWithDefault(tc.fallback); got != tc.want {
			t.Errorf("AgentSpec.ModelWithDefault(%q, %q, %q) = %q, want %q", tc.taskModel, tc.cfgModel, tc.fallback, got, tc.want)
		}
	}
	if got := (AgentSpec{}).Model(); got != task.DefaultModel {
		t.Errorf("AgentSpec{}.Model() = %q, want %q", got, task.DefaultModel)
	}
}
