package notify

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTheTextReachesTheScriptAsData(t *testing.T) {
	var got []string
	m := Mac{Run: func(_ context.Context, argv []string) error {
		got = argv
		return nil
	}}
	evil := `x" & (do shell script "echo pwned") & "y`
	if err := m.Notify(context.Background(), "KW-1 needs you", evil); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(script)+4 || got[0] != "osascript" || strings.Join(got[1:len(script)+1], " ") != strings.Join(script, " ") {
		t.Fatalf("argv = %q; the script is fixed", got)
	}
	// The title comes first, so no text of a ticket's is ever where
	// osascript reads its options.
	if args := got[len(script)+1:]; args[0] != Title || args[1] != "KW-1 needs you" || args[2] != evil {
		t.Fatalf("arguments = %q", args)
	}
	for _, s := range script {
		if strings.Contains(s, "pwned") {
			t.Fatalf("the text reached the script: %q", s)
		}
	}
}

func TestATicketsTextIsCutToOneShortLine(t *testing.T) {
	cases := []struct {
		in    string
		limit int
		want  string
	}{
		{"  plain  ", 80, "plain"},
		{"two\nlines\r\n\tand a tab", 80, "two lines and a tab"},
		{"a\x1b[31mred\x07", 80, "a [31mred"},
		{"evil\u202egnp.exe", 80, "evil gnp.exe"},
		{"12345", 5, "12345"},
		{"123456", 5, "1234…"},
		{"ééééé", 5, "ééééé"},
		{"éééééé", 5, "éééé…"},
	}
	for _, c := range cases {
		if got := clean(c.in, c.limit); got != c.want {
			t.Errorf("clean(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
	}
	long := strings.Repeat("é", 1000)
	if got := clean(long, maxMessage); utf8.RuneCountInString(got) != maxMessage || !strings.HasSuffix(got, "…") {
		t.Fatalf("clean(1000 runes) has %d runes", utf8.RuneCountInString(got))
	}
}

func TestAFailureSaysWhy(t *testing.T) {
	m := Mac{Run: func(context.Context, []string) error { return errors.New("execution error: no\nsuch thing (-1728)") }}
	err := m.Notify(context.Background(), "s", "m")
	if err == nil || !strings.Contains(err.Error(), "show a notification") {
		t.Fatalf("Notify() = %v", err)
	}
}
