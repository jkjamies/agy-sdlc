package agy

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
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

func TestParseReadsThreadAnswers(t *testing.T) {
	out := `{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"done","summary":"s","files_changed":[],"checks_run":[],
	  "threads":[{"id":"T1","verdict":"fixed","note":"done"},{"id":"T2","verdict":"invalid","note":"disagree"}]},"usage":{"total_tokens":10}}`
	run := Parse(Run{Stdout: []byte(out)})
	if run.Problem() != "" || len(run.Report.Threads) != 2 || run.Report.Threads[0].Verdict != "fixed" || run.Report.Threads[1].Note != "disagree" {
		t.Fatalf("Parse() = %+v (%s)", run.Report, run.Problem())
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
