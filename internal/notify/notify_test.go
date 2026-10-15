package notify

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// call is one command a notification ran.
type call struct {
	argv  []string
	stdin string
}

// recording is a Mac that records what it runs, with terminal-notifier at
// notifier, or none when notifier is empty. fail lists the programs that
// fail.
func recording(notifier string, fail ...string) (*Mac, *[]call) {
	var calls []call
	m := &Mac{
		Run: func(_ context.Context, argv []string, stdin string) error {
			calls = append(calls, call{argv, stdin})
			if slices.Contains(fail, argv[0]) {
				return errors.New(argv[0] + " failed")
			}
			return nil
		},
		Find: func() (string, bool) { return notifier, notifier != "" },
	}
	return m, &calls
}

func TestTheTextReachesTheScriptAsData(t *testing.T) {
	m, calls := recording("")
	evil := `x" & (do shell script "echo pwned") & "y`
	if err := m.Notify(context.Background(), Notice{Subtitle: "KW-1 needs you", Message: evil}); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0].argv
	if len(*calls) != 1 || len(got) != len(script)+4 || got[0] != "osascript" || strings.Join(got[1:len(script)+1], " ") != strings.Join(script, " ") {
		t.Fatalf("calls = %q; the script is fixed", *calls)
	}
	// The title comes first, so no text of a ticket's is ever where
	// osascript reads its options.
	if args := got[len(script)+1:]; args[0] != Title || args[1] != "KW-1 needs you" || args[2] != evil {
		t.Fatalf("arguments = %q", args)
	}
}

func TestAClickOnTerminalNotifiersOpensTheLink(t *testing.T) {
	m, calls := recording("/opt/homebrew/bin/terminal-notifier")
	n := Notice{Subtitle: "KW-12 is ready for review", Message: "CodeRabbit reviewed 59cee3c",
		Link: "https://github.com/o/r/pull/7", Group: "KW-12"}
	if err := m.Notify(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	want := []string{"/opt/homebrew/bin/terminal-notifier", "-title", Title, "-subtitle", "KW-12 is ready for review",
		"-group", "agy-sdlc.KW-12", "-open", "https://github.com/o/r/pull/7"}
	if len(*calls) != 1 || !slices.Equal((*calls)[0].argv, want) || (*calls)[0].stdin != "CodeRabbit reviewed 59cee3c" {
		t.Fatalf("calls = %q", *calls)
	}
}

func TestNoTextFromATicketBecomesAnOption(t *testing.T) {
	m, calls := recording("/usr/local/bin/terminal-notifier")
	// A message that would run a command on a click, were it an option.
	n := Notice{Subtitle: "-execute open -a Calculator", Message: "-execute rm -rf ~",
		Link: "javascript:alert(1)", Group: "-execute"}
	if err := m.Notify(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	argv := (*calls)[0].argv
	for _, a := range argv {
		if a == "-execute" || a == "-open" || a == "-group" || strings.Contains(a, "rm -rf") {
			t.Fatalf("argv = %q; a ticket's text reached the options", argv)
		}
	}
	if argv[4] != "‑execute open -a Calculator" || (*calls)[0].stdin != "-execute rm -rf ~" {
		t.Fatalf("argv = %q, stdin = %q", argv, (*calls)[0].stdin)
	}
}

func TestOnlyAPlainHTTPSLinkIsOpened(t *testing.T) {
	for link, ok := range map[string]bool{
		"https://github.com/o/r/pull/7":           true,
		"https://example.atlassian.net/browse/KW": true,
		"http://github.com/o/r/pull/7":            false,
		"file:///etc/passwd":                      false,
		"https://user:pw@github.com/o/r":          false,
		"https:///no-host":                        false,
		"":                                        false,
	} {
		if _, got := safeLink(link); got != ok {
			t.Errorf("safeLink(%q) = %v, want %v", link, got, ok)
		}
	}
}

func TestAFailedNotifierFallsBackToOsascript(t *testing.T) {
	// As on the first run, before the owner allows terminal-notifier.
	m, calls := recording("/opt/homebrew/bin/terminal-notifier", "/opt/homebrew/bin/terminal-notifier")
	if err := m.Notify(context.Background(), Notice{Subtitle: "KW-12 needs you", Message: "why"}); err != nil {
		t.Fatalf("Notify() = %v", err)
	}
	if len(*calls) != 2 || (*calls)[1].argv[0] != "osascript" {
		t.Fatalf("calls = %q", *calls)
	}
}

func TestTheFallbackGetsItsOwnTime(t *testing.T) {
	// terminal-notifier's first run waits for the owner's permission, and
	// can use all its time.
	saved := timeout
	timeout = 50 * time.Millisecond
	t.Cleanup(func() { timeout = saved })
	var fallback error
	m := &Mac{
		Run: func(ctx context.Context, argv []string, _ string) error {
			if argv[0] != "osascript" {
				<-ctx.Done()
				return ctx.Err()
			}
			fallback = ctx.Err()
			return fallback
		},
		Find: func() (string, bool) { return "/opt/homebrew/bin/terminal-notifier", true },
	}
	if err := m.Notify(context.Background(), Notice{Subtitle: "KW-12 needs you", Message: "why"}); err != nil || fallback != nil {
		t.Fatalf("Notify() = %v, the fallback's context: %v", err, fallback)
	}
}

func TestAFailureSaysWhy(t *testing.T) {
	m, _ := recording("/opt/homebrew/bin/terminal-notifier", "/opt/homebrew/bin/terminal-notifier", "osascript")
	err := m.Notify(context.Background(), Notice{Subtitle: "s", Message: "m"})
	if err == nil || !strings.Contains(err.Error(), "show a notification") || !strings.Contains(err.Error(), "osascript failed") {
		t.Fatalf("Notify() = %v", err)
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
		{"evil‮gnp.exe", 80, "evil gnp.exe"},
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

func TestASubtitleNeverReadsAsAList(t *testing.T) {
	// terminal-notifier reads its arguments as macOS reads settings, where
	// a leading bracket or brace starts a property list.
	for _, sub := range []string{"{evil = 1;}", "[a, b]", "(a, b)", "<abcd>", `"quoted"`} {
		m, calls := recording("/opt/homebrew/bin/terminal-notifier", "/opt/homebrew/bin/terminal-notifier")
		if err := m.Notify(context.Background(), Notice{Subtitle: sub, Message: "m"}); err != nil {
			t.Fatal(err)
		}
		if got := (*calls)[0].argv[4]; got != "⁠"+sub {
			t.Errorf("terminal-notifier's subtitle = %q", got)
		}
		// osascript reads arguments as plain data, so it gets the subtitle
		// as it is.
		if got := (*calls)[1].argv[len(script)+2]; got != sub {
			t.Errorf("osascript's subtitle = %q", got)
		}
	}
}
