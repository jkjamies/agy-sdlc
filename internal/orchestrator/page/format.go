package page

import (
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

// navView is what the bar's links need: the view open now, which the bar
// marks as current, and whether there is a setup page to lead to.
type navView struct {
	Key, View string
	Setup     bool
}

// icons are the symbols the page's sprite holds.
var icons = map[string]bool{
	"hand": true, "run": true, "pr": true, "check": true, "x": true, "pause": true, "play": true, "out": true, "retry": true,
	"back": true, "github": true, "ticket": true, "repo": true, "bell": true, "pulse": true, "shield": true, "power": true, "tray": true,
	"plus": true, "stop": true, "sun": true, "moon": true, "star": true, "search": true, "skip": true, "dot": true, "unlink": true,
}

// icon draws one of the sprite's symbols, as decoration: the words beside
// it say what it means. Only the page's own names are drawn, so nothing a
// ticket says can reach the markup.
func icon(name string) template.HTML {
	if !icons[name] {
		return ""
	}
	return template.HTML(`<svg class="i" aria-hidden="true" focusable="false"><use href="#i-` + name + `"/></svg>`)
}

// glyph is the icon for a record in state s.
func glyph(s store.State) string {
	switch s {
	case store.Approval, store.Waiting:
		return "hand"
	case store.Published:
		return "pr"
	case store.Merged:
		return "check"
	case store.Closed, store.Declined, store.Dropped:
		return "x"
	}
	return "run"
}

// mark is the icon for one of doctor's results.
func mark(status string) string {
	switch status {
	case "ok":
		return "check"
	case "warn":
		return "hand"
	}
	return "x"
}

// plain drops what could make text a ticket or the agent wrote look like
// something else on screen: control characters but line breaks and tabs,
// and format characters, such as those that reorder text right to left.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// short is plain text cut to n characters, on one line.
func short(n int, s string) string {
	s = strings.Join(strings.Fields(plain(s)), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// httpsURL is s when it is an https URL to link to, and empty otherwise.
func httpsURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// repoFilterURL builds a setup URL targeting the Repos section while keeping
// the selected view, account filter, and search query.
func repoFilterURL(key, view, account, q string) string {
	v := url.Values{}
	if view != "" && view != "setup" {
		v.Set("repos", view)
	}
	if account != "" {
		v.Set("account", account)
	}
	if q != "" {
		v.Set("q", q)
	}
	base := "/" + key + "/setup"
	if enc := v.Encode(); enc != "" {
		return base + "?" + enc + "#repos"
	}
	return base + "#repos"
}

// RetryCooldown formats how long remains until after at now, or returns ""
// when after is zero or not in the future.
func RetryCooldown(now, after time.Time) string {
	if after.IsZero() || !after.After(now) {
		return ""
	}
	return dur(max(after.Sub(now), time.Second))
}

// dur is a duration to the second, as a person would write it: 2m, not
// 2m0s.
func dur(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour && d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return d.String()
}

// thousands is n with its thousands marked, as 198,228.
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return sign + b.String()
}

// Ago says how long before now t was, in the page's words.
func Ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case t.IsZero():
		return "never"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
