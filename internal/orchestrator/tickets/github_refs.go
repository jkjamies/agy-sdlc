package tickets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// GitHubRefItem summarizes one explicitly cited non-issue GitHub URL (pull
// request, commit, or blob/<sha> permalink).
type GitHubRefItem struct {
	ID    string
	Kind  string // "linked_issue", "commit", or "permalink"
	Title string
	URL   string
	Body  string
}

// GitHubRefData holds deterministically resolved non-issue GitHub URL items.
type GitHubRefData struct {
	Items        []GitHubRefItem
	ResolvedURLs []string
	Warnings     []string
}

var (
	ghPullURLPattern   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)(?:/(?:files|commits))?(?:[?#].*)?$`)
	ghCommitURLPattern = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/commit/([0-9a-fA-F]{7,40})(?:[?#].*)?$`)
	ghBlobURLPattern   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/blob/([0-9a-fA-F]{7,40})/([^\s?#]+)(?:#L([0-9]+)(?:-L?([0-9]+))?)?$`)
)

const (
	maxGitHubLinkedPRs   = 5
	maxGitHubCommits     = 5
	maxGitHubBlobs       = 8
	maxGitHubPRFiles     = 30
	maxGitHubPRDiffBytes = 32 << 10
	maxGitHubCommitBytes = 16 << 10
	maxGitHubBlobBytes   = 16 << 10
	maxGitHubRawBlob     = 64 << 10
	maxGitHubBlobLines   = 200
	blobAnchorContext    = 10
)

// GitHubRefResolver deterministically resolves explicitly cited non-issue
// GitHub URLs (pull requests, commits, and blob/<sha> permalinks) in O(1)
// lookups per URL. When APIFor is set, each repository resolves strictly
// through its bound account without cross-token fallback.
type GitHubRefResolver struct {
	API       API
	APIFor    func(ctx context.Context, owner, repo string) (API, error)
	LocalBlob func(ctx context.Context, owner, repo, sha, filePath string) ([]byte, bool)
}

func (r GitHubRefResolver) hasAPI() bool {
	return r.APIFor != nil || r.API != nil
}

func (r GitHubRefResolver) apiFor(ctx context.Context, owner, repo string) (API, error) {
	if r.APIFor != nil {
		return r.APIFor(ctx, owner, repo)
	}
	return r.API, nil
}

// ResolveURLs resolves explicitly cited non-issue GitHub URLs (pull requests,
// commits, and blob/<sha> permalinks) within strict per-kind count and size bounds.
func (r GitHubRefResolver) ResolveURLs(ctx context.Context, urls []string) (GitHubRefData, error) {
	var out GitHubRefData
	if !r.hasAPI() && r.LocalBlob == nil {
		return out, nil
	}
	seenPR := map[string]bool{}
	seenCommit := map[string]bool{}
	seenBlob := map[string]bool{}
	attemptedBlob := map[string]bool{}
	prCount, commitCount, blobCount := 0, 0, 0
	for _, raw := range urls {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		trimmed := strings.TrimSpace(raw)
		if m := ghPullURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo := m[1], m[2]
			num, err := strconv.Atoi(m[3])
			if err != nil || num <= 0 || !validGHSegment(owner) || !validGHSegment(repo) {
				continue
			}
			key := strings.ToLower(fmt.Sprintf("%s/%s#%d", owner, repo, num))
			if seenPR[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if prCount >= maxGitHubLinkedPRs || !r.hasAPI() {
				continue
			}
			api, aerr := r.apiFor(ctx, owner, repo)
			if aerr != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github PR %s/%s#%d: %v", owner, repo, num, aerr))
				continue
			}
			if api == nil {
				continue
			}
			seenPR[key] = true
			prCount++
			item, err := fetchGitHubPR(ctx, api, owner, repo, num)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github PR %s/%s#%d: %v", owner, repo, num, err))
				continue
			}
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
			if item.URL != "" && item.URL != trimmed {
				out.ResolvedURLs = append(out.ResolvedURLs, item.URL)
			}
			continue
		}
		if m := ghCommitURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo, sha := m[1], m[2], strings.ToLower(m[3])
			if !validGHSegment(owner) || !validGHSegment(repo) {
				continue
			}
			key := strings.ToLower(owner + "/" + repo + "@" + sha)
			if seenCommit[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if commitCount >= maxGitHubCommits || !r.hasAPI() {
				continue
			}
			api, aerr := r.apiFor(ctx, owner, repo)
			if aerr != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github commit %s/%s@%s: %v", owner, repo, shortCommit(sha), aerr))
				continue
			}
			if api == nil {
				continue
			}
			seenCommit[key] = true
			commitCount++
			item, err := fetchGitHubCommit(ctx, api, owner, repo, sha, trimmed)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github commit %s/%s@%s: %v", owner, repo, shortCommit(sha), err))
				continue
			}
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
			continue
		}
		if m := ghBlobURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo, sha, rawPath := m[1], m[2], strings.ToLower(m[3]), m[4]
			decodedPath, derr := url.PathUnescape(rawPath)
			if derr != nil || !validGHSegment(owner) || !validGHSegment(repo) || !validBlobPath(decodedPath) {
				continue
			}
			startLine, _ := strconv.Atoi(m[5])
			endLine, _ := strconv.Atoi(m[6])
			if endLine < startLine {
				endLine = startLine
			}
			key := strings.ToLower(fmt.Sprintf("%s/%s@%s:%s#%d-%d", owner, repo, sha, decodedPath, startLine, endLine))
			if seenBlob[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if attemptedBlob[key] || blobCount >= maxGitHubBlobs {
				continue
			}
			item, attempted, err := r.fetchGitHubBlob(ctx, owner, repo, sha, decodedPath, startLine, endLine, trimmed)
			if attempted {
				attemptedBlob[key] = true
				blobCount++
			}
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github blob %s/%s@%s/%s: %v", owner, repo, shortCommit(sha), decodedPath, err))
				continue
			}
			if !attempted {
				continue
			}
			seenBlob[key] = true
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
		}
	}
	return out, nil
}

func validGHSegment(s string) bool {
	return s != "" && s != "." && s != ".."
}

func validBlobPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func shortCommit(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

func joinSections(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n\n" + b
	}
}

func fetchGitHubPR(ctx context.Context, api API, owner, repo string, num int) (GitHubRefItem, error) {
	var pr struct {
		Number       int    `json:"number"`
		Title        string `json:"title"`
		State        string `json:"state"`
		Merged       bool   `json:"merged"`
		HTMLURL      string `json:"html_url"`
		Body         string `json:"body"`
		Additions    int    `json:"additions"`
		Deletions    int    `json:"deletions"`
		ChangedFiles int    `json:"changed_files"`
	}
	if err := api.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, num), nil, &pr); err != nil {
		return GitHubRefItem{}, err
	}
	state := pr.State
	if pr.Merged {
		state = "merged"
	}
	filesText, _ := fetchPRFilesSummary(ctx, api, owner, repo, num)
	var head strings.Builder
	if pr.ChangedFiles > 0 || pr.Additions > 0 || pr.Deletions > 0 {
		fmt.Fprintf(&head, "Stats: %d files changed (+%d/-%d)", pr.ChangedFiles, pr.Additions, pr.Deletions)
	}
	body := joinSections(joinSections(head.String(), pr.Body), filesText)
	prURL := pr.HTMLURL
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, num)
	}
	return GitHubRefItem{
		ID:    fmt.Sprintf("gh-pr-%s-%s-%d", strings.ToLower(owner), strings.ToLower(repo), num),
		Kind:  "linked_issue",
		Title: fmt.Sprintf("%s/%s#%d (PR, %s): %s", owner, repo, num, state, pr.Title),
		URL:   prURL,
		Body:  body,
	}, nil
}

func fetchPRFilesSummary(ctx context.Context, api API, owner, repo string, num int) (string, error) {
	var files []struct {
		Filename  string `json:"filename"`
		Status    string `json:"status"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
		Patch     string `json:"patch"`
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=%d", owner, repo, num, maxGitHubPRFiles)
	if err := api.Do(ctx, http.MethodGet, path, nil, &files); err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString("## Changed files\n")
	for _, f := range files {
		fmt.Fprintf(&sb, "- %s (%s, +%d/-%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
	}
	for _, f := range files {
		if strings.TrimSpace(f.Patch) == "" {
			continue
		}
		block := fmt.Sprintf("\n### %s\n```diff\n%s\n```\n", f.Filename, strings.TrimRight(f.Patch, "\n"))
		if sb.Len()+len(block) > maxGitHubPRDiffBytes {
			sb.WriteString("\n... [remaining PR patches omitted at size cap]\n")
			break
		}
		sb.WriteString(block)
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

func fetchGitHubCommit(ctx context.Context, api API, owner, repo, sha, rawURL string) (GitHubRefItem, error) {
	var c struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Stats struct {
			Additions int `json:"additions"`
			Deletions int `json:"deletions"`
		} `json:"stats"`
		Files []struct {
			Filename  string `json:"filename"`
			Status    string `json:"status"`
			Additions int    `json:"additions"`
			Deletions int    `json:"deletions"`
			Patch     string `json:"patch"`
		} `json:"files"`
	}
	if err := api.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/commits/%s", owner, repo, sha), nil, &c); err != nil {
		return GitHubRefItem{}, err
	}
	fullSHA := c.SHA
	if fullSHA == "" {
		fullSHA = sha
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\n")
	var sb strings.Builder
	fmt.Fprintf(&sb, "Commit: %s\n", fullSHA)
	if c.Commit.Author.Date != "" {
		fmt.Fprintf(&sb, "Date: %s\n", c.Commit.Author.Date)
	}
	fmt.Fprintf(&sb, "Stats: %d files (+%d/-%d)\n\n%s\n", len(c.Files), c.Stats.Additions, c.Stats.Deletions, strings.TrimSpace(c.Commit.Message))
	if len(c.Files) > 0 {
		sb.WriteString("\n## Changed files\n")
		for i, f := range c.Files {
			if i >= maxGitHubPRFiles {
				fmt.Fprintf(&sb, "... (+%d more files)\n", len(c.Files)-i)
				break
			}
			fmt.Fprintf(&sb, "- %s (%s, +%d/-%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
		}
		for _, f := range c.Files {
			if strings.TrimSpace(f.Patch) == "" {
				continue
			}
			block := fmt.Sprintf("\n### %s\n```diff\n%s\n```\n", f.Filename, strings.TrimRight(f.Patch, "\n"))
			if sb.Len()+len(block) > maxGitHubCommitBytes {
				sb.WriteString("\n... [remaining commit patches omitted at size cap]\n")
				break
			}
			sb.WriteString(block)
		}
	}
	cURL := c.HTMLURL
	if cURL == "" {
		cURL = rawURL
	}
	return GitHubRefItem{
		ID:    fmt.Sprintf("gh-commit-%s-%s-%s", strings.ToLower(owner), strings.ToLower(repo), shortCommit(fullSHA)),
		Kind:  "commit",
		Title: fmt.Sprintf("%s/%s@%s: %s", owner, repo, shortCommit(fullSHA), subject),
		URL:   cURL,
		Body:  strings.TrimRight(sb.String(), "\n"),
	}, nil
}

func (r GitHubRefResolver) fetchGitHubBlob(ctx context.Context, owner, repo, sha, filePath string, startLine, endLine int, rawURL string) (GitHubRefItem, bool, error) {
	var rawBytes []byte
	if r.LocalBlob != nil {
		if local, ok := r.LocalBlob(ctx, owner, repo, sha, filePath); ok {
			rawBytes = local
		}
	}
	if rawBytes == nil {
		api, err := r.apiFor(ctx, owner, repo)
		if err != nil {
			return GitHubRefItem{}, false, err
		}
		if api == nil {
			if r.APIFor != nil {
				return GitHubRefItem{}, false, nil
			}
			return GitHubRefItem{}, false, errors.New("no GitHub API client available")
		}
		var content struct {
			Type     string `json:"type"`
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
			Size     int    `json:"size"`
		}
		segs := strings.Split(filePath, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		apiPath := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", owner, repo, strings.Join(segs, "/"), url.QueryEscape(sha))
		if err := api.Do(ctx, http.MethodGet, apiPath, nil, &content); err != nil {
			return GitHubRefItem{}, true, err
		}
		if content.Type != "file" || !strings.EqualFold(content.Encoding, "base64") {
			return GitHubRefItem{}, true, fmt.Errorf("unsupported blob type %q (%s)", content.Type, content.Encoding)
		}
		if content.Size > maxGitHubRawBlob {
			return GitHubRefItem{}, true, fmt.Errorf("blob exceeds %d-byte limit", maxGitHubRawBlob)
		}
		cleaned := strings.ReplaceAll(content.Content, "\n", "")
		decoded, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return GitHubRefItem{}, true, err
		}
		rawBytes = decoded
	}
	if len(rawBytes) > maxGitHubRawBlob {
		rawBytes = rawBytes[:maxGitHubRawBlob]
	}
	snippet := formatBlobWindow(string(rawBytes), startLine, endLine)
	title := fmt.Sprintf("%s/%s %s@%s", owner, repo, filePath, shortCommit(sha))
	if startLine > 0 {
		if endLine > startLine {
			title = fmt.Sprintf("%s#L%d-L%d", title, startLine, endLine)
		} else {
			title = fmt.Sprintf("%s#L%d", title, startLine)
		}
	}
	idBase := fmt.Sprintf("gh-blob-%s-%s-%s-%s", strings.ToLower(owner), strings.ToLower(repo), shortCommit(sha), strings.ReplaceAll(filePath, "/", "-"))
	if startLine > 0 {
		idBase = fmt.Sprintf("%s-l%d", idBase, startLine)
	}
	return GitHubRefItem{
		ID:    idBase,
		Kind:  "permalink",
		Title: title,
		URL:   rawURL,
		Body:  snippet,
	}, true, nil
}

func formatBlobWindow(text string, startLine, endLine int) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	from := 1
	to := len(lines)
	if startLine > 0 {
		from = max(1, startLine-blobAnchorContext)
		if endLine < startLine {
			endLine = startLine
		}
		to = min(len(lines), endLine+blobAnchorContext)
	}
	if to-from+1 > maxGitHubBlobLines {
		to = from + maxGitHubBlobLines - 1
	}
	var sb strings.Builder
	for ln := from; ln <= to && ln <= len(lines); ln++ {
		entry := fmt.Sprintf("%d: %s\n", ln, lines[ln-1])
		if sb.Len()+len(entry) > maxGitHubBlobBytes {
			sb.WriteString("... [blob truncated at size cap]\n")
			break
		}
		sb.WriteString(entry)
	}
	return strings.TrimRight(sb.String(), "\n")
}
