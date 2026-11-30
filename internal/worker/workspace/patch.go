package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// PatchSection holds the parsed paths, headers, hunks, and mode flags of one
// file section in a git unified diff.
type PatchSection struct {
	OldPath      string
	NewPath      string
	Paths        []string
	Headers      string
	BeforeHunk   []byte
	AfterHunk    []byte
	ContextHunk  []byte
	PlusHunk     []byte
	MinusHunk    []byte
	HasSymlink   bool
	HasSubmodule bool
	HasBinary    bool
}

// ParsePatch parses a git unified diff into its preamble and per-file
// sections, rejecting malformed headers, unsupported file modes, and invalid
// paths.
func ParsePatch(raw []byte) (string, []PatchSection, error) {
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return "", nil, errors.New("saved patch is empty")
	}
	lines := strings.Split(text, "\n")
	var preamble strings.Builder
	var sections []PatchSection
	var cur *PatchSection
	var hdr, beforeBuf, afterBuf, contextBuf, plusBuf, minusBuf bytes.Buffer
	var oldMode, newMode string
	var deleted, inHunk, inBinary bool
	var lastOp byte
	var hunkOldRem, hunkNewRem int

	flush := func() error {
		if cur == nil {
			return nil
		}
		if inHunk && (hunkOldRem != 0 || hunkNewRem != 0) {
			return errors.New("incomplete hunk in saved patch")
		}
		if !deleted && oldMode == "120000" && (newMode == "" || newMode == "120000") {
			cur.HasSymlink = true
		}
		if len(cur.Paths) == 0 || (cur.OldPath == "" && cur.NewPath == "") {
			return errors.New("malformed diff header in saved patch")
		}
		for _, p := range cur.Paths {
			if !validPatchPath(p) {
				return fmt.Errorf("invalid path %q in saved patch", p)
			}
		}
		cur.Headers = hdr.String()
		cur.BeforeHunk = append([]byte(nil), beforeBuf.Bytes()...)
		cur.AfterHunk = append([]byte(nil), afterBuf.Bytes()...)
		cur.ContextHunk = append([]byte(nil), contextBuf.Bytes()...)
		cur.PlusHunk = append([]byte(nil), plusBuf.Bytes()...)
		cur.MinusHunk = append([]byte(nil), minusBuf.Bytes()...)
		sections = append(sections, *cur)
		return nil
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "diff --git ") {
			if err := flush(); err != nil {
				return "", nil, err
			}
			cur = &PatchSection{}
			hdr.Reset()
			beforeBuf.Reset()
			afterBuf.Reset()
			contextBuf.Reset()
			plusBuf.Reset()
			minusBuf.Reset()
			oldMode, newMode, deleted, inHunk, inBinary, lastOp = "", "", false, false, false, 0
			hunkOldRem, hunkNewRem = 0, 0
			hdr.WriteString(line + "\n")
			p1, p2, ambiguous, err := parseDiffGitPaths(strings.TrimPrefix(line, "diff --git "))
			if err != nil {
				return "", nil, err
			}
			if !ambiguous {
				cur.OldPath, cur.NewPath = p1, p2
				cur.Paths = append(cur.Paths, p1, p2)
			}
			continue
		}
		if cur == nil {
			if looksLikePatchDirective(line) {
				return "", nil, errors.New("saved patch is not a git diff")
			}
			preamble.WriteString(line + "\n")
			continue
		}
		if inBinary {
			hdr.WriteString(line + "\n")
			continue
		}
		if inHunk {
			switch {
			case strings.HasPrefix(line, "@@ "):
				if hunkOldRem != 0 || hunkNewRem != 0 {
					return "", nil, errors.New("incomplete hunk in saved patch")
				}
				oldCnt, newCnt, herr := parseHunkHeader(line)
				if herr != nil {
					return "", nil, herr
				}
				hunkOldRem, hunkNewRem = oldCnt, newCnt
				lastOp = 0
				hdr.WriteString(line + "\n")
			case line == `\ No newline at end of file`:
				if lastOp == ' ' || lastOp == '-' {
					trimTrailingLF(&beforeBuf)
				}
				if lastOp == ' ' || lastOp == '+' {
					trimTrailingLF(&afterBuf)
				}
				switch lastOp {
				case ' ':
					trimTrailingLF(&contextBuf)
				case '+':
					trimTrailingLF(&plusBuf)
				case '-':
					trimTrailingLF(&minusBuf)
				}
				lastOp = 0
			case strings.HasPrefix(line, " "):
				if hunkOldRem <= 0 || hunkNewRem <= 0 {
					return "", nil, errors.New("extra hunk line in saved patch")
				}
				hunkOldRem--
				hunkNewRem--
				lastOp = ' '
				s := line[1:] + "\n"
				beforeBuf.WriteString(s)
				afterBuf.WriteString(s)
				contextBuf.WriteString(s)
			case strings.HasPrefix(line, "+"):
				if hunkNewRem <= 0 {
					return "", nil, errors.New("extra hunk line in saved patch")
				}
				hunkNewRem--
				lastOp = '+'
				s := line[1:] + "\n"
				afterBuf.WriteString(s)
				plusBuf.WriteString(s)
			case strings.HasPrefix(line, "-"):
				if hunkOldRem <= 0 {
					return "", nil, errors.New("extra hunk line in saved patch")
				}
				hunkOldRem--
				lastOp = '-'
				s := line[1:] + "\n"
				beforeBuf.WriteString(s)
				minusBuf.WriteString(s)
			default:
				return "", nil, errors.New("malformed hunk line in saved patch")
			}
			continue
		}
		hdr.WriteString(line + "\n")
		if err := applyPatchHeaderLine(cur, line, &oldMode, &newMode, &deleted, &inHunk, &inBinary, &hunkOldRem, &hunkNewRem); err != nil {
			return "", nil, err
		}
	}
	if err := flush(); err != nil {
		return "", nil, err
	}
	if len(sections) == 0 {
		return "", nil, errors.New("saved patch is not a git diff")
	}
	return preamble.String(), sections, nil
}

func parseHunkHeader(line string) (oldCount, newCount int, err error) {
	rest, ok := strings.CutPrefix(line, "@@ ")
	if !ok {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	end := strings.Index(rest, " @@")
	if end < 0 {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	after := rest[end+3:]
	if after != "" && after[0] != ' ' {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	fields := strings.Fields(rest[:end])
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "-") || !strings.HasPrefix(fields[1], "+") {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	oldCount, err = parseHunkRange(fields[0][1:])
	if err != nil {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	newCount, err = parseHunkRange(fields[1][1:])
	if err != nil {
		return 0, 0, errors.New("malformed hunk header in saved patch")
	}
	return oldCount, newCount, nil
}

func parseHunkRange(spec string) (int, error) {
	startStr, countStr, hasCount := strings.Cut(spec, ",")
	if startStr == "" {
		return 0, errors.New("missing start")
	}
	start, err := strconv.Atoi(startStr)
	if err != nil || start < 0 {
		return 0, errors.New("invalid start")
	}
	if !hasCount {
		return 1, nil
	}
	count, err := strconv.Atoi(countStr)
	if err != nil || count < 0 {
		return 0, errors.New("invalid count")
	}
	return count, nil
}

func looksLikePatchDirective(line string) bool {
	for _, pfx := range []string{"--- ", "+++ ", "@@ ", "GIT binary patch", "Binary files ", "rename from ", "rename to ", "copy from ", "copy to ", "new file mode ", "deleted file mode ", "new mode ", "old mode "} {
		if strings.HasPrefix(line, pfx) {
			return true
		}
	}
	return false
}

func applyPatchHeaderLine(cur *PatchSection, line string, oldMode, newMode *string, deleted, inHunk, inBinary *bool, hunkOldRem, hunkNewRem *int) error {
	switch {
	case strings.HasPrefix(line, "@@ "):
		oldCnt, newCnt, err := parseHunkHeader(line)
		if err != nil {
			return err
		}
		*hunkOldRem, *hunkNewRem = oldCnt, newCnt
		*inHunk = true
	case line == "GIT binary patch" || strings.HasPrefix(line, "Binary files "):
		cur.HasBinary, *inBinary = true, true
	case strings.HasPrefix(line, "old mode "):
		m := strings.TrimPrefix(line, "old mode ")
		if err := checkPatchMode(cur, m, false); err != nil {
			return err
		}
		*oldMode = m
	case strings.HasPrefix(line, "new mode "):
		m := strings.TrimPrefix(line, "new mode ")
		if err := checkPatchMode(cur, m, true); err != nil {
			return err
		}
		*newMode = m
	case strings.HasPrefix(line, "new file mode "):
		m := strings.TrimPrefix(line, "new file mode ")
		if err := checkPatchMode(cur, m, true); err != nil {
			return err
		}
		*newMode = m
	case strings.HasPrefix(line, "deleted file mode "):
		m := strings.TrimPrefix(line, "deleted file mode ")
		if err := checkPatchMode(cur, m, false); err != nil {
			return err
		}
		*deleted = true
	case strings.HasPrefix(line, "rename from "), strings.HasPrefix(line, "copy from "):
		spec := strings.TrimPrefix(strings.TrimPrefix(line, "rename from "), "copy from ")
		p, err := parseHeaderPath(spec, "")
		if err != nil {
			return err
		}
		cur.OldPath = p
		cur.Paths = append(cur.Paths, p)
	case strings.HasPrefix(line, "rename to "), strings.HasPrefix(line, "copy to "):
		spec := strings.TrimPrefix(strings.TrimPrefix(line, "rename to "), "copy to ")
		p, err := parseHeaderPath(spec, "")
		if err != nil {
			return err
		}
		cur.NewPath = p
		cur.Paths = append(cur.Paths, p)
	case strings.HasPrefix(line, "--- "):
		spec := strings.TrimPrefix(line, "--- ")
		if spec != "/dev/null" {
			p, err := parseHeaderPath(spec, "a/")
			if err != nil {
				return err
			}
			cur.OldPath = p
			cur.Paths = append(cur.Paths, p)
		}
	case strings.HasPrefix(line, "+++ "):
		spec := strings.TrimPrefix(line, "+++ ")
		if spec != "/dev/null" {
			p, err := parseHeaderPath(spec, "b/")
			if err != nil {
				return err
			}
			cur.NewPath = p
			cur.Paths = append(cur.Paths, p)
		}
	}
	return nil
}

func checkPatchMode(cur *PatchSection, m string, addedOrChanged bool) error {
	switch m {
	case "100644", "100755":
		return nil
	case "120000":
		if addedOrChanged {
			cur.HasSymlink = true
		}
		return nil
	case "160000":
		cur.HasSubmodule = true
		return nil
	default:
		return fmt.Errorf("unsupported file mode %q in saved patch", m)
	}
}

func parseDiffGitPaths(rest string) (oldPath, newPath string, ambiguous bool, err error) {
	if strings.HasPrefix(rest, `"`) {
		tok1, tail, qerr := takeQuotedGitToken(rest)
		if qerr != nil || !strings.HasPrefix(tail, " ") {
			return "", "", false, errors.New("malformed diff header in saved patch")
		}
		tail = tail[1:]
		var tok2 string
		if strings.HasPrefix(tail, `"`) {
			var rem string
			tok2, rem, qerr = takeQuotedGitToken(tail)
			if qerr != nil || rem != "" {
				return "", "", false, errors.New("malformed diff header in saved patch")
			}
		} else {
			if strings.ContainsAny(tail, `"\`) {
				return "", "", false, errors.New("malformed diff header in saved patch")
			}
			tok2 = tail
		}
		if !strings.HasPrefix(tok1, "a/") || !strings.HasPrefix(tok2, "b/") {
			return "", "", false, errors.New("malformed diff header in saved patch")
		}
		return tok1[2:], tok2[2:], false, nil
	}
	if strings.HasSuffix(rest, `"`) {
		q := strings.IndexByte(rest, '"')
		if q <= 0 || rest[q-1] != ' ' {
			return "", "", false, errors.New("malformed diff header in saved patch")
		}
		tok1 := rest[:q-1]
		if strings.ContainsAny(tok1, `"\`) {
			return "", "", false, errors.New("malformed diff header in saved patch")
		}
		tok2, rem, qerr := takeQuotedGitToken(rest[q:])
		if qerr != nil || rem != "" || !strings.HasPrefix(tok1, "a/") || !strings.HasPrefix(tok2, "b/") {
			return "", "", false, errors.New("malformed diff header in saved patch")
		}
		return tok1[2:], tok2[2:], false, nil
	}
	if strings.ContainsAny(rest, `"\`) || !strings.HasPrefix(rest, "a/") {
		return "", "", false, errors.New("malformed diff header in saved patch")
	}
	mid := len(rest) / 2
	if len(rest) >= 5 && len(rest)%2 == 1 && rest[mid] == ' ' {
		left, right := rest[:mid], rest[mid+1:]
		if strings.HasPrefix(left, "a/") && strings.HasPrefix(right, "b/") && left[2:] == right[2:] {
			return left[2:], right[2:], false, nil
		}
	}
	if strings.Count(rest, " b/") == 1 {
		i := strings.Index(rest, " b/")
		return rest[2:i], rest[i+3:], false, nil
	}
	return "", "", true, nil
}

func parseHeaderPath(spec, prefix string) (string, error) {
	var decoded string
	if strings.HasPrefix(spec, `"`) {
		tok, rem, err := takeQuotedGitToken(spec)
		if err != nil || (rem != "" && !strings.HasPrefix(rem, "\t")) {
			return "", errors.New("malformed path in saved patch")
		}
		decoded = tok
	} else {
		if t := strings.IndexByte(spec, '\t'); t >= 0 {
			spec = spec[:t]
		}
		if strings.ContainsAny(spec, `"\`) {
			return "", errors.New("malformed path in saved patch")
		}
		decoded = spec
	}
	if prefix != "" {
		if !strings.HasPrefix(decoded, prefix) {
			return "", errors.New("malformed path in saved patch")
		}
		decoded = decoded[len(prefix):]
	}
	return decoded, nil
}

func takeQuotedGitToken(s string) (decoded, rest string, err error) {
	if len(s) < 2 || s[0] != '"' {
		return "", "", errors.New("unquoted path")
	}
	var out []byte
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			return string(out), s[i+1:], nil
		}
		if ch != '\\' {
			out = append(out, ch)
			continue
		}
		i++
		if i >= len(s) {
			return "", "", errors.New("unterminated escape")
		}
		switch s[i] {
		case '\\':
			out = append(out, '\\')
		case '"':
			out = append(out, '"')
		case 'a':
			out = append(out, '\a')
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'v':
			out = append(out, '\v')
		default:
			if s[i] < '0' || s[i] > '7' {
				return "", "", errors.New("unknown escape")
			}
			val := int(s[i] - '0')
			for digits := 1; digits < 3 && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; digits++ {
				i++
				val = val*8 + int(s[i]-'0')
			}
			if val > 0xff {
				return "", "", errors.New("octal escape out of range")
			}
			out = append(out, byte(val))
		}
	}
	return "", "", errors.New("unterminated quoted path")
}

func validPatchPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if (p[i] < 0x20 && p[i] != '\t') || p[i] == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return false
		}
	}
	return true
}

func trimTrailingLF(b *bytes.Buffer) {
	if raw := b.Bytes(); len(raw) > 0 && raw[len(raw)-1] == '\n' {
		b.Truncate(len(raw) - 1)
	}
}
