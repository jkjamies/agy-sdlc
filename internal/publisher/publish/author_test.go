package publish

import (
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

func TestSanitizeAndParseAuthoredPR(t *testing.T) {
	t.Parallel()
	raw := `{
		"title": "fix: handle nil user @alice",
		"summary": "<!-- hidden -->\n<!-- unclosed\nSigned-off-by: Fake Bot <fake@example.com>\n> Signed-off-by: Quoted Bot\n- Reviewed-by: Bulleted Bot\n1. Signed-off-by: Numbered Bot\nApproved-by: Owner\nCloses #42\n- [x] Tested manually\n* [X] Deployed to prod\n> - [x] Quoted check\n1) [x] Paren check\n- - [x] Nested check\n1. - [x] Num nested\n1. [x] Reviewed\nUpdated @bob handler.",
		"template_body": "## Checklist\n- [x] I ran QA\nReviewed-by: Nobody\nFixes #99\n"
	}`
	a, err := ParseAuthoredPR(raw)
	if err != nil {
		t.Fatalf("ParseAuthoredPR = %v", err)
	}
	if strings.Contains(a.Title, "@alice") || strings.Contains(a.Title, "@\u200b\u200b") {
		t.Fatalf("title did not single-defuse mention: %q", a.Title)
	}
	for _, forbidden := range []string{"<!--", "Signed-off-by", "Approved-by", "Reviewed-by", "[x]", "[X]", "Closes #42", "Fixes #99", "@bob", "@\u200b\u200b"} {
		if strings.Contains(a.Summary, forbidden) || strings.Contains(a.TemplateBody, forbidden) {
			t.Errorf("sanitized PR leaked %q:\nsummary=%q\ntemplate=%q", forbidden, a.Summary, a.TemplateBody)
		}
	}
	if !strings.Contains(a.Summary, "- [ ] Tested manually") || !strings.Contains(a.Summary, "1) [ ] Paren check") || !strings.Contains(a.Summary, "- - [ ] Nested check") || !strings.Contains(a.Summary, "1. - [ ] Num nested") || !strings.Contains(a.Summary, "> - [ ] Quoted check") || !strings.Contains(a.TemplateBody, "- [ ] I ran QA") {
		t.Fatalf("expected unchecked boxes preserved:\nsummary=%q\ntemplate=%q", a.Summary, a.TemplateBody)
	}
	if _, err := ParseAuthoredPR("not json"); err == nil {
		t.Fatal("expected error on invalid JSON")
	}
	tok := "ghp_" + strings.Repeat("K", 36)
	if _, err := ParseAuthoredPR(`{"title":"fix ` + tok + `","summary":"ok"}`); err == nil {
		t.Fatal("expected ParseAuthoredPR to reject credential-bearing output")
	}
}

func TestTitleWithOverrideAndBodyWithAuthor(t *testing.T) {
	t.Parallel()
	jiraTask := task.Task{
		ID: "t1",
		Ticket: task.Ticket{
			Source: task.SourceJira,
			Key:    "PROJ-42",
			Title:  "Old verbose Jira title",
		},
	}
	if got := TitleWithOverride(jiraTask, "fix: prevent panic on empty list"); got != "fix: prevent panic on empty list (PROJ-42)" {
		t.Fatalf("TitleWithOverride = %q", got)
	}
	clean := SanitizeAuthoredPR(AuthoredPR{Title: "fix: notify @team", Summary: "Pinged @ops"})
	if got := TitleWithOverride(jiraTask, clean.Title); strings.Contains(got, "@team") || strings.Contains(got, "@\u200b\u200b") {
		t.Fatalf("TitleWithOverride double-defused mention: %q", got)
	}
	if got := TitleWithOverride(jiraTask, ""); got != Title(jiraTask) {
		t.Fatalf("empty override = %q, want %q", got, Title(jiraTask))
	}

	res := task.Result{Outcome: task.ReadyForPR, AgentSummary: "Agent edited foo.go."}
	base := Body(jiraTask, res, nil, []string{"critical"}, 5, true)
	if got := BodyWithAuthor(jiraTask, res, nil, []string{"critical"}, 5, true, nil); got != base {
		t.Fatal("nil AuthoredPR must match Body byte-for-byte")
	}
	if gotBody := BodyWithAuthor(jiraTask, res, nil, []string{"critical"}, 5, true, &clean); strings.Contains(gotBody, "@ops") || strings.Contains(gotBody, "@\u200b\u200b") {
		t.Fatalf("BodyWithAuthor double-defused mention:\n%s", gotBody)
	}

	authored := &AuthoredPR{Title: "fix: foo", Summary: "Crisp reviewer walkthrough."}
	gotSum := BodyWithAuthor(jiraTask, res, nil, []string{"critical"}, 5, true, authored)
	if !strings.Contains(gotSum, AgentMarker) || !strings.Contains(gotSum, Banner) || !strings.Contains(gotSum, "Crisp reviewer walkthrough.") || !strings.Contains(gotSum, "### How the worker verified it") {
		t.Fatalf("unexpected summary BodyWithAuthor:\n%s", gotSum)
	}

	withTpl := &AuthoredPR{Title: "fix: foo", TemplateBody: "## What changed\nFixed foo.\n- [x] Human check"}
	gotTpl := BodyWithAuthor(jiraTask, res, nil, []string{"critical"}, 5, true, withTpl)
	if !strings.Contains(gotTpl, "## What changed") || !strings.Contains(gotTpl, "- [ ] Human check") || strings.Contains(gotTpl, "- [x]") {
		t.Fatalf("unexpected template BodyWithAuthor:\n%s", gotTpl)
	}
}
