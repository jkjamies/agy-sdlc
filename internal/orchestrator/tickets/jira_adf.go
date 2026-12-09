package tickets

import (
	"encoding/json"
	"regexp"
	"strings"
)

// adfText flattens an Atlassian Document Format value to plain text: blocks
// on their own lines, list items with a dash, and mentions and links by
// their text. Code and quotes keep markdown's markers, so quoted or example
// text never reads as what the writer said. Anything it doesn't recognize
// contributes its children, and an attribute or mark of an unexpected type
// is skipped rather than losing the rest.
func adfText(raw json.RawMessage) string {
	text, _, _ := adfExtract(raw)
	return text
}

func adfExtract(raw json.RawMessage) (string, []ADFLink, []string) {
	text, links, media := adfExtractMedia(raw)
	if len(media) == 0 {
		return text, links, nil
	}
	ids := make([]string, 0, len(media))
	for _, m := range media {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return text, links, ids
}

func adfExtractMedia(raw json.RawMessage) (string, []ADFLink, []ADFMedia) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var root adfNode
	if json.Unmarshal(raw, &root) != nil {
		return "", nil, nil
	}
	var b strings.Builder
	var links []ADFLink
	var media []ADFMedia
	root.writeWith(&b, &links, &media)
	return strings.TrimSpace(blankLines.ReplaceAllString(b.String(), "\n\n")), links, media
}

// blankLines are more than one blank line in a row, which adfText makes one.
var blankLines = regexp.MustCompile(`\n{3,}`)

type adfNode struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Content []adfNode       `json:"content"`
	Attrs   map[string]any  `json:"attrs"`
	Marks   json.RawMessage `json:"marks"`
}

func (n adfNode) attr(name string) string {
	s, _ := n.Attrs[name].(string)
	return s
}

// marked reports whether the node carries a mark, such as code.
func (n adfNode) marked(mark string) bool {
	var marks []struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(n.Marks, &marks)
	for _, m := range marks {
		if m.Type == mark {
			return true
		}
	}
	return false
}

func (n adfNode) linkHref() string {
	var marks []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	}
	_ = json.Unmarshal(n.Marks, &marks)
	for _, m := range marks {
		if m.Type == "link" {
			if href, _ := m.Attrs["href"].(string); strings.TrimSpace(href) != "" {
				return strings.TrimSpace(href)
			}
		}
	}
	return ""
}

func (n adfNode) writeWith(b *strings.Builder, links *[]ADFLink, media *[]ADFMedia) {
	switch n.Type {
	case "text":
		href := n.linkHref()
		if href != "" && links != nil {
			*links = append(*links, ADFLink{Text: n.Text, URL: href})
		}
		if n.marked("code") {
			b.WriteString("`" + n.Text + "`")
		} else if href != "" && !strings.Contains(n.Text, href) {
			b.WriteString(n.Text + " (" + href + ")")
		} else {
			b.WriteString(n.Text)
		}
		return
	case "codeBlock", "blockquote":
		var inner strings.Builder
		for _, c := range n.Content {
			c.writeWith(&inner, links, media)
		}
		text := strings.Trim(inner.String(), "\n")
		if n.Type == "codeBlock" {
			b.WriteString("```\n" + text + "\n```\n")
			return
		}
		for _, line := range strings.Split(text, "\n") {
			b.WriteString("> " + line + "\n")
		}
		return
	case "hardBreak":
		b.WriteString("\n")
		return
	case "mention", "emoji":
		b.WriteString(n.attr("text"))
		return
	case "inlineCard", "blockCard":
		u := strings.TrimSpace(n.attr("url"))
		if u != "" && links != nil {
			*links = append(*links, ADFLink{URL: u})
		}
		b.WriteString(u)
		return
	case "media":
		id := strings.TrimSpace(n.attr("id"))
		alt := strings.TrimSpace(n.attr("alt"))
		if (id != "" || alt != "") && media != nil {
			*media = append(*media, ADFMedia{ID: id, Alt: alt})
		}
		if alt != "" {
			b.WriteString("[" + alt + "]")
		}
		return
	case "listItem":
		b.WriteString("- ")
	case "bulletList", "orderedList", "table":
		// A blank line sets a list or table off from the text before it.
		b.WriteString("\n")
	}
	for _, c := range n.Content {
		c.writeWith(b, links, media)
	}
	switch n.Type {
	case "paragraph", "heading", "rule":
		b.WriteString("\n")
	}
}

var pullURLSpan = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`)

// adfDoc wraps plain text as an ADF document, converting closed fenced code
// blocks into ADF codeBlock nodes and rendering other lines as paragraphs. Pull
// request URLs on github.com outside code fences carry an ADF link mark so
// they are clickable in Jira while quoted text inside fences stays plain.
func adfDoc(text string) map[string]any {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	var nodes []map[string]any
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if ticks, rest := fenceRun(line); ticks >= 3 && !strings.ContainsRune(rest, '`') {
			if closeIdx := findClosingFence(lines, i+1, ticks); closeIdx >= 0 {
				lang := "text"
				if fields := strings.Fields(rest); len(fields) > 0 {
					lang = fields[0]
				}
				body := strings.Join(lines[i+1:closeIdx], "\n")
				node := map[string]any{
					"type":  "codeBlock",
					"attrs": map[string]any{"language": lang},
				}
				if body != "" {
					node["content"] = []map[string]any{{"type": "text", "text": body}}
				}
				nodes = append(nodes, node)
				i = closeIdx
				continue
			}
			// Unclosed fence: fall back to plain unmarked paragraphs without linkification.
			for j := i; j < len(lines); j++ {
				nodes = append(nodes, plainParagraph(lines[j]))
			}
			break
		}
		p := map[string]any{"type": "paragraph"}
		if line != "" {
			p["content"] = adfRuns(line)
		}
		nodes = append(nodes, p)
	}
	return map[string]any{"type": "doc", "version": 1, "content": nodes}
}

func findClosingFence(lines []string, start, openTicks int) int {
	for i := start; i < len(lines); i++ {
		if ticks, rest := fenceRun(lines[i]); ticks >= openTicks && strings.TrimSpace(rest) == "" {
			return i
		}
	}
	return -1
}

func plainParagraph(line string) map[string]any {
	p := map[string]any{"type": "paragraph"}
	if line != "" {
		p["content"] = []map[string]any{{"type": "text", "text": line}}
	}
	return p
}

func fenceRun(line string) (ticks int, rest string) {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	if spaces == 4 {
		return 0, ""
	}
	s := line[spaces:]
	for ticks < len(s) && s[ticks] == '`' {
		ticks++
	}
	if ticks < 3 {
		return 0, ""
	}
	return ticks, s[ticks:]
}

func adfRuns(line string) []map[string]any {
	matches := pullURLSpan.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return []map[string]any{{"type": "text", "text": line}}
	}
	var runs []map[string]any
	appendPlain := func(s string) {
		if s == "" {
			return
		}
		if n := len(runs); n > 0 && runs[n-1]["marks"] == nil {
			runs[n-1]["text"] = runs[n-1]["text"].(string) + s
			return
		}
		runs = append(runs, map[string]any{"type": "text", "text": s})
	}
	pos := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		u := line[start:end]
		if !pullLinkBoundary(line, start, end) || checkPullURL(u) != nil {
			continue
		}
		appendPlain(line[pos:start])
		runs = append(runs, map[string]any{
			"type":  "text",
			"text":  u,
			"marks": []map[string]any{{"type": "link", "attrs": map[string]any{"href": u}}},
		})
		pos = end
	}
	appendPlain(line[pos:])
	return runs
}

func pullLinkBoundary(line string, start, end int) bool {
	leftOK := start == 0 || isLinkSpace(line[start-1]) ||
		(line[start-1] == '(' && (start == 1 || isLinkSpace(line[start-2])))
	if !leftOK {
		return false
	}
	i := end
	for i < len(line) && strings.ContainsRune(".,;:!?)", rune(line[i])) {
		i++
	}
	return i == len(line) || isLinkSpace(line[i])
}

func isLinkSpace(b byte) bool { return b == ' ' || b == '\t' }
