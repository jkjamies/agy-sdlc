package tickets

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

// GitHubLinkedItem is a same-org issue or pull request referenced by a GitHub issue.
type GitHubLinkedItem struct {
	Repo   string
	Number int
	IsPR   bool
	Title  string
	State  string
	URL    string
	Body   string
}

// GitHubHydrateData holds pre-pickup comments, embedded image/file attachment URLs,
// same-org linked items, and resolved commit/blob permalink items.
type GitHubHydrateData struct {
	Comments        []Remark
	ImageURLs       []string
	KnownImageURLs  []string
	FileURLs        []string
	LinkedItems     []GitHubLinkedItem
	RefItems        []GitHubRefItem
	ResolvedRefURLs []string
	Warnings        []string
}

var (
	mdImagePattern   = regexp.MustCompile(`!\[[^\]]*\]\((https://[^\s)]+)\)`)
	htmlImagePattern = regexp.MustCompile(`(?i)<img\b[^>]*?\ssrc=["'](https://[^"'\s>]+)["']`)
	htmlHrefPattern  = regexp.MustCompile(`(?i)<a\b[^>]*?\shref=["'](https://[^"'\s>]+)["']`)
	ghFileAttachURL  = regexp.MustCompile(`https://github\.com/user-attachments/files/[A-Za-z0-9_./%+-]+`)
	githubAssetUUID  = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	ghSameIssueURL   = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:issues|pull)/([0-9]+)`)
	ghCrossRef       = regexp.MustCompile(`(?:^|[\s(])([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)#([0-9]+)\b`)
	ghLocalRef       = regexp.MustCompile(`(?:^|[\s(])#([0-9]+)\b`)
)

// StripURLQuery removes any query string and fragment from a URL so short-lived
// signed parameters such as ?jwt=... are never stored, cached, or logged.
func StripURLQuery(raw string) string {
	return ctxbundle.StripURLQuery(raw)
}

var defaultGitHubImageHosts = []string{
	"github.com",
	"raw.githubusercontent.com",
	"user-images.githubusercontent.com",
	"private-user-images.githubusercontent.com",
	"objects.githubusercontent.com",
}

const maxGitHubLinkedItems = 10

// HydrateData reads pre-pickup comments, embedded GitHub image URLs, and same-org
// linked issues or pull requests for one GitHub issue.
func (g GitHub) HydrateData(ctx context.Context, key string) (GitHubHydrateData, error) {
	n, err := g.number(key)
	if err != nil {
		return GitHubHydrateData{}, err
	}
	var is ghIssue
	if err := g.doAccept(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d", g.Owner, g.Repository, n), "application/vnd.github.full+json", nil, &is); err != nil {
		return GitHubHydrateData{}, fmt.Errorf("hydrate %s: %w", key, err)
	}
	var out GitHubHydrateData
	texts := []string{is.Body}
	var htmlTexts []string
	if is.BodyHTML != "" {
		htmlTexts = append(htmlTexts, is.BodyHTML)
	}
	comments, commentHTMLs, err := g.readComments(ctx, key, time.Time{}, "application/vnd.github.full+json")
	if err != nil {
		out.Warnings = append(out.Warnings, "github comments: "+err.Error())
	} else {
		out.Comments = comments
		for _, c := range comments {
			texts = append(texts, c.Body)
		}
		htmlTexts = append(htmlTexts, commentHTMLs...)
	}
	seenClean := map[string]bool{}
	resolvedUUIDs := map[string]bool{}
	for _, htxt := range htmlTexts {
		for _, raw := range extractGitHubHTMLImages(htxt) {
			if !g.allowedImageURL(raw) {
				continue
			}
			clean := StripURLQuery(raw)
			if !seenClean[clean] {
				seenClean[clean] = true
				out.ImageURLs = append(out.ImageURLs, raw)
				if uuid := githubAssetUUID.FindString(clean); uuid != "" {
					resolvedUUIDs[strings.ToLower(uuid)] = true
				}
			}
		}
	}
	seenKnown := map[string]bool{}
	for _, txt := range texts {
		for _, raw := range extractGitHubImages(txt) {
			if !g.allowedImageURL(raw) {
				continue
			}
			clean := StripURLQuery(raw)
			uuid := strings.ToLower(githubAssetUUID.FindString(clean))
			if seenClean[clean] || (uuid != "" && resolvedUUIDs[uuid]) {
				if !seenKnown[raw] {
					seenKnown[raw] = true
					out.KnownImageURLs = append(out.KnownImageURLs, raw)
				}
				continue
			}
			seenClean[clean] = true
			out.ImageURLs = append(out.ImageURLs, raw)
		}
	}
	seenFile := map[string]bool{}
	addFileURL := func(raw string) {
		raw = strings.TrimSpace(raw)
		if !g.allowedFileURL(raw) {
			return
		}
		clean := StripURLQuery(raw)
		if clean == "" || seenFile[clean] {
			return
		}
		seenFile[clean] = true
		out.FileURLs = append(out.FileURLs, raw)
	}
	for _, htxt := range htmlTexts {
		for _, href := range extractGitHubHTMLHrefs(htxt) {
			addFileURL(href)
		}
	}
	for _, txt := range texts {
		for _, raw := range extractGitHubFileURLs(txt) {
			addFileURL(raw)
		}
	}
	refs := g.extractSameOrgRefs(texts, n)
	prFilesFetched := 0
	for _, ref := range refs {
		if len(out.LinkedItems) >= maxGitHubLinkedItems {
			break
		}
		var linked ghIssue
		apiPath := fmt.Sprintf("/repos/%s/%s/issues/%d", ref.owner, ref.repo, ref.num)
		if err := g.API.Do(ctx, "GET", apiPath, nil, &linked); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("github linked %s/%s#%d: %v", ref.owner, ref.repo, ref.num, err))
			continue
		}
		body := linked.Body
		if linked.PullRequest != nil && prFilesFetched < maxGitHubLinkedPRs {
			prFilesFetched++
			if filesText, ferr := fetchPRFilesSummary(ctx, g.API, ref.owner, ref.repo, ref.num); ferr != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github PR files %s/%s#%d: %v", ref.owner, ref.repo, ref.num, ferr))
			} else if filesText != "" {
				body = joinSections(body, filesText)
			}
		}
		out.LinkedItems = append(out.LinkedItems, GitHubLinkedItem{
			Repo:   ref.owner + "/" + ref.repo,
			Number: linked.Number,
			IsPR:   linked.PullRequest != nil,
			Title:  linked.Title,
			State:  linked.State,
			URL:    linked.HTMLURL,
			Body:   body,
		})
	}
	if g.API != nil {
		var refURLs []string
		for _, txt := range texts {
			for _, u := range ctxbundle.ExtractURLs(txt) {
				if ghCommitURLPattern.MatchString(u) || ghBlobURLPattern.MatchString(u) {
					refURLs = append(refURLs, u)
				}
			}
		}
		if len(refURLs) > 0 {
			resolved, _ := (GitHubRefResolver{API: g.API, LocalBlob: g.LocalBlob}).ResolveURLs(ctx, refURLs)
			out.RefItems = resolved.Items
			out.ResolvedRefURLs = resolved.ResolvedURLs
			out.Warnings = append(out.Warnings, resolved.Warnings...)
		}
	}
	return out, nil
}

type ghRef struct {
	owner, repo string
	num         int
}

var ordinalRefNouns = map[string]bool{
	"verify":   true,
	"review":   true,
	"round":    true,
	"pass":     true,
	"step":     true,
	"phase":    true,
	"attempt":  true,
	"run":      true,
	"option":   true,
	"item":     true,
	"case":     true,
	"comment":  true,
	"check":    true,
	"turn":     true,
	"trial":    true,
	"stage":    true,
	"layer":    true,
	"part":     true,
	"version":  true,
	"example":  true,
	"test":     true,
	"scenario": true,
	"thread":   true,
	"batch":    true,
	"worker":   true,
	"slot":     true,
}

func (g GitHub) extractSameOrgRefs(texts []string, selfNum int) []ghRef {
	seen := map[string]bool{
		strings.ToLower(fmt.Sprintf("%s/%s#%d", g.Owner, g.Repository, selfNum)): true,
	}
	var refs []ghRef
	add := func(owner, repo string, num int) {
		if num <= 0 || !strings.EqualFold(owner, g.Owner) {
			return
		}
		k := strings.ToLower(fmt.Sprintf("%s/%s#%d", owner, repo, num))
		if seen[k] {
			return
		}
		seen[k] = true
		refs = append(refs, ghRef{owner: owner, repo: repo, num: num})
	}
	for _, txt := range texts {
		for _, u := range ctxbundle.ExtractURLs(txt) {
			if m := ghSameIssueURL.FindStringSubmatch(u); m != nil {
				if n, err := strconv.Atoi(m[3]); err == nil {
					add(m[1], m[2], n)
				}
			}
		}
		cleaned := ctxbundle.StripMarkdownCode(txt)
		for _, m := range ghCrossRef.FindAllStringSubmatch(cleaned, -1) {
			if n, err := strconv.Atoi(m[3]); err == nil {
				add(m[1], m[2], n)
			}
		}
		for _, m := range ghLocalRef.FindAllStringSubmatchIndex(cleaned, -1) {
			if isOrdinalLocalRef(cleaned, m[2]-1) {
				continue
			}
			if n, err := strconv.Atoi(cleaned[m[2]:m[3]]); err == nil {
				add(g.Owner, g.Repository, n)
			}
		}
	}
	return refs
}

func isOrdinalLocalRef(text string, hashIdx int) bool {
	if hashIdx <= 0 || text[hashIdx-1] == '(' || text[hashIdx-1] == '\n' || text[hashIdx-1] == '\r' {
		return false
	}
	i := hashIdx
	sawSpace := false
	for i > 0 && (text[i-1] == ' ' || text[i-1] == '\t') {
		sawSpace = true
		i--
	}
	if !sawSpace {
		return false
	}
	for i > 0 && (text[i-1] == '*' || text[i-1] == '_') {
		i--
	}
	end := i
	for i > 0 && isASCIIWordByte(text[i-1]) {
		i--
	}
	if i == end || (i > 0 && text[i-1] == '-') || (i >= 2 && text[i-1] == '_' && isASCIIWordByte(text[i-2])) {
		return false
	}
	return ordinalRefNouns[strings.ToLower(text[i:end])]
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func extractGitHubImages(text string) []string {
	var out []string
	for _, m := range mdImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return append(out, extractGitHubHTMLImages(text)...)
}

func extractGitHubHTMLImages(text string) []string {
	var out []string
	for _, m := range htmlImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func extractGitHubHTMLHrefs(text string) []string {
	var out []string
	for _, m := range htmlHrefPattern.FindAllStringSubmatch(text, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func extractGitHubFileURLs(text string) []string {
	var out []string
	for _, u := range ctxbundle.ExtractURLs(text) {
		if ghFileAttachURL.MatchString(u) {
			out = append(out, u)
		}
	}
	return out
}

func (g GitHub) allowedFileURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.HasPrefix(u.Path, "/user-attachments/files/") {
		return false
	}
	if len(g.ImageHosts) > 0 {
		for _, h := range g.ImageHosts {
			if strings.EqualFold(u.Host, h) {
				return true
			}
		}
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Host, "github.com")
}

func (g GitHub) allowedImageURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if len(g.ImageHosts) > 0 {
		for _, h := range g.ImageHosts {
			if strings.EqualFold(u.Host, h) {
				return true
			}
		}
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	for _, h := range defaultGitHubImageHosts {
		if strings.EqualFold(u.Host, h) {
			return true
		}
	}
	return false
}

// DownloadImage downloads an embedded GitHub image into dst up to maxBytes,
// stripping Authorization headers across host redirects and refusing non-HTTPS redirects.
func (g GitHub) DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	cleanURL := StripURLQuery(rawURL)
	if !g.allowedImageURL(rawURL) {
		return 0, fmt.Errorf("image URL %q is outside trusted GitHub hosts", cleanURL)
	}
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return 0, fmt.Errorf("download GitHub image %s: invalid URL", cleanURL)
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	client := *hc
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("GitHub image redirected %d times", len(via))
		}
		origin := via[0].URL
		if next.URL.Scheme != origin.Scheme || next.URL.Host != origin.Host {
			next.Header.Del("Authorization")
			if !strings.EqualFold(next.URL.Scheme, "https") && !slices.ContainsFunc(g.ImageHosts, func(h string) bool { return strings.EqualFold(h, next.URL.Host) }) {
				return fmt.Errorf("GitHub image redirected to non-https scheme %s", next.URL.Scheme)
			}
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return 0, fmt.Errorf("download GitHub image %s: %s failed", cleanURL, ue.Op)
		}
		return 0, fmt.Errorf("download GitHub image %s: request failed", cleanURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("download GitHub image: %s", resp.Status)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return n, err
	}
	if n > maxBytes {
		return n, fmt.Errorf("GitHub image exceeds %d bytes", maxBytes)
	}
	return n, nil
}

// DownloadFile downloads a non-image GitHub issue file attachment
// (github.com/user-attachments/files/...) into dst up to maxBytes, sending
// Authorization only to the initial host and stripping Authorization across
// cross-origin HTTPS redirects.
func (g GitHub) DownloadFile(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	cleanURL := StripURLQuery(rawURL)
	if !g.allowedFileURL(rawURL) {
		return 0, fmt.Errorf("file URL %q is outside trusted GitHub attachment paths", cleanURL)
	}
	if d, ok := g.API.(downloadAPI); ok {
		return d.Download(ctx, rawURL, dst, maxBytes)
	}
	return g.DownloadImage(ctx, rawURL, dst, maxBytes)
}
