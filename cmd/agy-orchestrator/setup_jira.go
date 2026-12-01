package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// projectLines writes Jira's project keys as the page's Projects field reads
// them, one a line.
func projectLines(projects []string) string {
	return strings.Join(projects, "\n")
}

// parseProjects reads the page's Projects field: zero or more Jira project
// keys, separated by newlines or commas, such as PROJ or KW.
func parseProjects(text string) ([]string, error) {
	projects := []string{}
	seen := map[string]bool{}
	for _, rawLine := range strings.Split(text, "\n") {
		for _, part := range strings.Split(rawLine, ",") {
			key := strings.ToUpper(strings.TrimSpace(part))
			if key == "" {
				continue
			}
			if !projectKey.MatchString(key) {
				return nil, fmt.Errorf("%q must be a Jira project key, such as PROJ or KW", strings.TrimSpace(part))
			}
			if seen[key] {
				return nil, fmt.Errorf("project %s is listed twice", key)
			}
			seen[key] = true
			projects = append(projects, key)
		}
	}
	return projects, nil
}

const (
	jiraProjectsFile = "jira-projects.json"
	maxJiraPreviews  = 32
)

type cachedJiraProjects struct {
	ID       string                `json:"-"`
	Site     string                `json:"site"`
	Projects []tickets.JiraProject `json:"projects"`
	Manual   []tickets.JiraProject `json:"manual,omitempty"`
	Removed  []string              `json:"-"`
}

var (
	jiraProjectsMu      sync.Mutex
	jiraPreviewSeq      uint64
	jiraProjectsCache   = map[string]cachedJiraProjects{}
	jiraProjectsPreview = map[string]cachedJiraProjects{}
	jiraLastPreview     = map[string]cachedJiraProjects{}
	jiraPreviewsByID    = map[string]map[string]cachedJiraProjects{}
	jiraPreviewOrder    = map[string][]string{}
)

func normalizeJiraSite(site string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(site), "/"))
}

func cleanJiraProjects(list []tickets.JiraProject, exclude map[string]bool) []tickets.JiraProject {
	seen := map[string]int{}
	var out []tickets.JiraProject
	for _, p := range list {
		k := strings.ToUpper(strings.TrimSpace(p.Key))
		name := strings.TrimSpace(p.Name)
		if !projectKey.MatchString(k) || exclude[k] {
			continue
		}
		if idx, ok := seen[k]; ok {
			if out[idx].Name == "" && name != "" {
				out[idx].Name = name
			}
			continue
		}
		seen[k] = len(out)
		out = append(out, tickets.JiraProject{Key: k, Name: name})
	}
	slices.SortFunc(out, func(a, b tickets.JiraProject) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func (e *env) previewJiraProjects(id, site string, projects, manual []tickets.JiraProject, removed ...string) string {
	if e.orchPath == "" {
		return ""
	}
	disc := cleanJiraProjects(projects, nil)
	discSet := map[string]bool{}
	for _, p := range disc {
		discSet[p.Key] = true
	}
	saved := cachedJiraProjects{
		Site:     normalizeJiraSite(site),
		Projects: disc,
		Manual:   cleanJiraProjects(manual, discSet),
		Removed:  slices.Clone(removed),
	}
	clean := filepath.Clean(e.orchPath)
	rawID := strings.TrimSpace(id)
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	id = rawID
	if id == "" || id == "1" {
		jiraPreviewSeq++
		id = fmt.Sprintf("p%d", jiraPreviewSeq)
	}
	saved.ID = id
	if rawID == "" || rawID == "1" {
		jiraProjectsPreview[clean] = saved
		jiraLastPreview[clean] = saved
	}
	byID := jiraPreviewsByID[clean]
	if byID == nil {
		byID = map[string]cachedJiraProjects{}
		jiraPreviewsByID[clean] = byID
	}
	if _, exists := byID[id]; !exists {
		order := append(jiraPreviewOrder[clean], id)
		for len(order) > maxJiraPreviews {
			delete(byID, order[0])
			order = order[1:]
		}
		jiraPreviewOrder[clean] = order
	}
	byID[id] = saved
	return id
}

func (e *env) loadJiraPreview(id, site string) (discovered, manual []tickets.JiraProject, removed []string, ok bool) {
	norm := normalizeJiraSite(site)
	if norm == "" || e.orchPath == "" {
		return nil, nil, nil, false
	}
	clean := filepath.Clean(e.orchPath)
	id = strings.TrimSpace(id)
	jiraProjectsMu.Lock()
	var preview cachedJiraProjects
	var found bool
	if id != "" && id != "1" {
		preview, found = jiraPreviewsByID[clean][id]
	} else {
		preview, found = jiraLastPreview[clean]
	}
	jiraProjectsMu.Unlock()
	if !found || preview.Site != norm {
		return nil, nil, nil, false
	}
	return slices.Clone(preview.Projects), slices.Clone(preview.Manual), slices.Clone(preview.Removed), true
}

func (e *env) dropJiraPreview(id string) {
	id = strings.TrimSpace(id)
	if id == "" || id == "1" || e.orchPath == "" {
		return
	}
	clean := filepath.Clean(e.orchPath)
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	delete(jiraPreviewsByID[clean], id)
	jiraPreviewOrder[clean] = slices.DeleteFunc(jiraPreviewOrder[clean], func(k string) bool { return k == id })
}

func (e *env) takeJiraPreview() (cachedJiraProjects, bool) {
	if e.orchPath == "" {
		return cachedJiraProjects{}, false
	}
	clean := filepath.Clean(e.orchPath)
	jiraProjectsMu.Lock()
	preview, ok := jiraProjectsPreview[clean]
	if ok {
		delete(jiraProjectsPreview, clean)
	}
	jiraProjectsMu.Unlock()
	if !ok {
		return cachedJiraProjects{}, false
	}
	return cachedJiraProjects{
		ID:       preview.ID,
		Site:     preview.Site,
		Projects: slices.Clone(preview.Projects),
		Manual:   slices.Clone(preview.Manual),
	}, true
}

func (e *env) clearSavedJiraProjects() {
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	if e.orchPath != "" {
		delete(jiraProjectsCache, filepath.Clean(e.orchPath))
	}
	if e.stateRoot != "" {
		_ = os.Remove(filepath.Join(e.stateRoot, jiraProjectsFile))
	}
}

func (e *env) clearJiraProjects() {
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	if e.orchPath != "" {
		clean := filepath.Clean(e.orchPath)
		delete(jiraProjectsCache, clean)
		delete(jiraProjectsPreview, clean)
		delete(jiraLastPreview, clean)
		delete(jiraPreviewsByID, clean)
		delete(jiraPreviewOrder, clean)
	}
	if e.stateRoot != "" {
		_ = os.Remove(filepath.Join(e.stateRoot, jiraProjectsFile))
	}
}

func (e *env) snapshotJiraProjects() func() {
	jiraProjectsMu.Lock()
	var prevCache cachedJiraProjects
	var hadCache bool
	if e.orchPath != "" {
		prevCache, hadCache = jiraProjectsCache[filepath.Clean(e.orchPath)]
	}
	var prevFile []byte
	var hadFile bool
	var filePath string
	if e.stateRoot != "" {
		filePath = filepath.Join(e.stateRoot, jiraProjectsFile)
		if b, err := os.ReadFile(filePath); err == nil {
			prevFile, hadFile = b, true
		}
	}
	jiraProjectsMu.Unlock()
	return func() {
		jiraProjectsMu.Lock()
		defer jiraProjectsMu.Unlock()
		if e.orchPath != "" {
			clean := filepath.Clean(e.orchPath)
			if hadCache {
				jiraProjectsCache[clean] = prevCache
			} else {
				delete(jiraProjectsCache, clean)
			}
		}
		if filePath != "" {
			if hadFile {
				_ = writePrivate(filePath, string(prevFile))
			} else {
				_ = os.Remove(filePath)
			}
		}
	}
}

func (e *env) saveJiraProjects(site string, projects, manual []tickets.JiraProject) error {
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	return e.saveJiraProjectsLocked(site, projects, manual)
}

func (e *env) saveJiraProjectsLocked(site string, projects, manual []tickets.JiraProject) error {
	norm := normalizeJiraSite(site)
	disc := cleanJiraProjects(projects, nil)
	discSet := map[string]bool{}
	for _, p := range disc {
		discSet[p.Key] = true
	}
	man := cleanJiraProjects(manual, discSet)
	saved := cachedJiraProjects{Site: norm, Projects: disc, Manual: man}
	if e.stateRoot != "" {
		path := filepath.Join(e.stateRoot, jiraProjectsFile)
		if err := os.MkdirAll(filepath.Dir(path), layout.DirMode); err != nil {
			return err
		}
		b, err := json.MarshalIndent(saved, "", "  ")
		if err != nil {
			return err
		}
		if err := writePrivate(path, string(b)+"\n"); err != nil {
			return err
		}
	}
	if e.orchPath != "" {
		clean := filepath.Clean(e.orchPath)
		jiraProjectsCache[clean] = saved
		delete(jiraProjectsPreview, clean)
		delete(jiraLastPreview, clean)
	}
	return nil
}

func (e *env) loadJiraProjects(site string) (discovered, manual []tickets.JiraProject) {
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	return e.loadJiraProjectsLocked(site)
}

func (e *env) loadJiraProjectsLocked(site string) (discovered, manual []tickets.JiraProject) {
	norm := normalizeJiraSite(site)
	if norm == "" {
		return nil, nil
	}
	if e.orchPath != "" {
		cached, ok := jiraProjectsCache[filepath.Clean(e.orchPath)]
		if ok && cached.Site == norm {
			return slices.Clone(cached.Projects), slices.Clone(cached.Manual)
		}
	}
	if e.stateRoot == "" {
		return nil, nil
	}
	b, err := os.ReadFile(filepath.Join(e.stateRoot, jiraProjectsFile))
	if err != nil {
		return nil, nil
	}
	var saved cachedJiraProjects
	if json.Unmarshal(b, &saved) != nil {
		return nil, nil
	}
	if !strings.EqualFold(saved.Site, norm) {
		return nil, nil
	}
	disc := cleanJiraProjects(saved.Projects, nil)
	discSet := map[string]bool{}
	for _, p := range disc {
		discSet[p.Key] = true
	}
	return disc, cleanJiraProjects(saved.Manual, discSet)
}

// syncJiraProjects fetches the Jira projects accessible to the configured
// Jira credentials and caches them so the Setup page renders without
// network calls.
func (e *env) syncJiraProjects(ctx context.Context) error {
	edits.Lock()
	c, err := loadConfig(e.orchPath)
	var token string
	if err == nil && c.Jira != nil {
		token, err = readSecret(app.ExpandHome(c.Jira.TokenFile))
	}
	edits.Unlock()
	if err != nil || c.Jira == nil {
		return err
	}
	j := *c.Jira
	ask, cancel := context.WithTimeout(ctx, jiraWait)
	defer cancel()
	if _, err := jiraSite(ask, e.jiraHTTP, j); err != nil {
		return err
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(j.Email+":"+token))
	cli := &tickets.Jira{BaseURL: j.BaseURL, API: j.api(), Auth: auth, HTTP: e.jiraHTTP}
	projects, err := cli.ListProjects(ask)
	if err != nil {
		return err
	}
	edits.Lock()
	defer edits.Unlock()
	now, nerr := loadConfig(e.orchPath)
	var nowToken string
	if nerr == nil && now.Jira != nil {
		nowToken, nerr = readSecret(app.ExpandHome(now.Jira.TokenFile))
	}
	if nerr != nil || now.Jira == nil || normalizeJiraSite(now.Jira.BaseURL) != normalizeJiraSite(j.BaseURL) || !strings.EqualFold(now.Jira.Email, j.Email) || !strings.EqualFold(now.Jira.CloudID, j.CloudID) || nowToken != token {
		return nil
	}
	jiraProjectsMu.Lock()
	defer jiraProjectsMu.Unlock()
	_, prevManual := e.loadJiraProjectsLocked(j.BaseURL)
	return e.saveJiraProjectsLocked(j.BaseURL, projects, prevManual)
}

var (
	projectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)
	jiraWait   = 20 * time.Second
)

// defaultJiraToken is where the page keeps Jira's token, unless the config
// names another file.
const defaultJiraToken = "~/" + layout.HomeDirName + "/secrets/jira-token"

// Jira tests the details on Jira, as doctor does, and when save is set and
// Jira takes them, saves them, once the config is known good: the token to
// its file, readable by its owner alone, and the rest to the orchestrator
// config. A token left blank keeps the one saved, but only for the site,
// email and cloud ID it was saved for: it goes nowhere else.
func (s *setup) Jira(ctx context.Context, f page.JiraForm, save bool) (said string, err error) {
	if f.Preview || !save {
		if pDisc, pMan, pRem, ok := s.e.loadJiraPreview(f.PreviewID, f.Site); ok {
			defer func() {
				if err != nil {
					s.e.previewJiraProjects(f.PreviewID, f.Site, pDisc, pMan, pRem...)
				}
			}()
		}
	}
	if strings.TrimSpace(f.RemoveProject) != "" {
		return s.removeJiraProject(f, save)
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(f.Site), "/"))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the site must be https and a host alone, such as https://yourcompany.atlassian.net")
	}
	site := "https://" + strings.ToLower(u.Host)
	email := strings.TrimSpace(f.Email)
	if !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n:") {
		return "", errors.New("the email must be the one your Atlassian account signs in with")
	}
	projects, err := parseProjects(f.Projects)
	if err != nil {
		return "", err
	}
	added, err := parseProjects(f.AddProjects)
	if err != nil {
		return "", err
	}
	for _, k := range added {
		if !slices.Contains(projects, k) {
			projects = append(projects, k)
		}
	}
	// A token with scopes needs the site's cloud ID, and Jira's gateway.
	jc := jiraConfig{BaseURL: site, Email: email, Projects: projects, CloudID: strings.ToLower(strings.TrimSpace(f.CloudID))}
	if jc.CloudID != "" && !tickets.CloudID.MatchString(jc.CloudID) {
		return "", errors.New("the cloud ID must be one, such as 0123abcd-0123-4567-89ab-0123456789ab; the admin console's address has it after /s/")
	}
	tokenFile := defaultJiraToken
	token := strings.TrimSpace(f.Token)
	keep := token == ""
	// The saved config and its token are read together, under edits: a
	// save writes the token and then the config, and a read between the two
	// would pair the saved site with the token saved for the next one.
	edits.Lock()
	var saved *jiraConfig
	if c, err := loadConfig(s.e.orchPath); err == nil && c.Jira != nil {
		saved = c.Jira
		if saved.TokenFile != "" {
			tokenFile = saved.TokenFile
		}
	}
	// The saved token is for the saved site, email and cloud ID alone: the
	// page's link mustn't be a way to send it elsewhere.
	ours := saved != nil && normalizeJiraSite(saved.BaseURL) == normalizeJiraSite(site) && strings.EqualFold(saved.Email, email) && strings.EqualFold(saved.CloudID, jc.CloudID)
	var terr error
	if keep && ours {
		token, terr = readSecret(app.ExpandHome(tokenFile))
	}
	edits.Unlock()
	if keep && !ours {
		return "", errors.New("enter the API token: the one saved, if any, goes to the site, email and cloud ID it was saved for, and no other")
	}
	if terr != nil {
		return "", fmt.Errorf("enter the API token: there is none to keep (%v)", terr)
	}
	ask, cancel := context.WithTimeout(ctx, jiraWait)
	defer cancel()
	unsure, err := jiraSite(ask, s.e.jiraHTTP, jc)
	if err != nil {
		return "", err
	}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
	cli := &tickets.Jira{BaseURL: site, API: jc.api(), Auth: auth, HTTP: s.e.jiraHTTP}
	who, err := cli.Myself(ask)
	if err != nil {
		return "", fmt.Errorf("Jira didn't take them, so %s: %w", jc.hint(), err)
	}
	prevDisc, manual := s.e.loadJiraProjects(site)
	if saved != nil && normalizeJiraSite(saved.BaseURL) == normalizeJiraSite(site) {
		for _, k := range saved.Projects {
			manual = append(manual, tickets.JiraProject{Key: k})
		}
	}
	var removedInPreview []string
	if f.Preview {
		if pDisc, pMan, pRem, ok := s.e.loadJiraPreview(f.PreviewID, site); ok {
			if len(prevDisc) == 0 {
				prevDisc = pDisc
			}
			removedInPreview = pRem
			manual = slices.DeleteFunc(manual, func(p tickets.JiraProject) bool {
				return slices.ContainsFunc(pRem, func(r string) bool { return strings.EqualFold(p.Key, r) })
			})
			manual = append(manual, pMan...)
		}
	}
	discCtx, discCancel := context.WithTimeout(ctx, jiraWait)
	discovered, listErr := cli.ListProjects(discCtx)
	discCancel()
	if listErr != nil {
		discovered = prevDisc
	}
	if unsure != "" {
		who += ", though the site couldn't say the cloud ID is its own (" + unsure + ")"
	}
	if listErr != nil {
		who += fmt.Sprintf(", though project discovery failed (%v)", listErr)
	}
	discSet := map[string]bool{}
	for _, p := range discovered {
		discSet[strings.ToUpper(strings.TrimSpace(p.Key))] = true
	}
	projCtx, projCancel := context.WithTimeout(ctx, jiraWait)
	defer projCancel()
	for _, key := range added {
		removedInPreview = slices.DeleteFunc(removedInPreview, func(r string) bool { return strings.EqualFold(r, key) })
		if discSet[key] {
			continue
		}
		p, err := cli.Project(projCtx, key)
		if err != nil {
			return "", fmt.Errorf("Jira project %s wasn't found or accessible, so %s: %w", key, jc.hint(), err)
		}
		manual = append(manual, p)
	}
	manual = cleanJiraProjects(manual, discSet)
	if !save {
		s.e.previewJiraProjects(f.PreviewID, site, discovered, manual, removedInPreview...)
		return "Jira answers as " + who + ". Nothing is saved until you save.", nil
	}
	edits.Lock()
	nowCfg, nerr := loadConfig(s.e.orchPath)
	if keep {
		var nowToken string
		if nerr == nil && nowCfg.Jira != nil {
			nowToken, nerr = readSecret(app.ExpandHome(nowCfg.Jira.TokenFile))
		}
		same := nerr == nil && nowCfg.Jira != nil && nowCfg.Jira.TokenFile == tokenFile && normalizeJiraSite(nowCfg.Jira.BaseURL) == normalizeJiraSite(site) && strings.EqualFold(nowCfg.Jira.Email, email) && strings.EqualFold(nowCfg.Jira.CloudID, jc.CloudID) && nowToken == token
		if !same {
			edits.Unlock()
			return "", errors.New("Jira settings changed while testing; enter the API token and save again")
		}
	} else if nerr == nil && nowCfg.Jira != nil && nowCfg.Jira.TokenFile != "" {
		tokenFile = nowCfg.Jira.TokenFile
	}
	restoreProjects := s.e.snapshotJiraProjects()
	tokenPath := app.ExpandHome(tokenFile)
	prevToken, prevTokenErr := os.ReadFile(tokenPath)
	hadPrevToken := prevTokenErr == nil
	wroteToken := false
	writeBefore := func() error {
		_, curManual := s.e.loadJiraProjects(site)
		for _, p := range curManual {
			if !slices.ContainsFunc(removedInPreview, func(r string) bool { return strings.EqualFold(p.Key, r) }) {
				manual = append(manual, p)
			}
		}
		manual = cleanJiraProjects(manual, discSet)
		if err := s.e.saveJiraProjects(site, discovered, manual); err != nil {
			return err
		}
		if strings.TrimSpace(f.Token) != "" {
			if err := os.MkdirAll(filepath.Dir(tokenPath), layout.DirMode); err != nil {
				return err
			}
			if err := writePrivate(tokenPath, token+"\n"); err != nil {
				return err
			}
			wroteToken = true
		}
		return nil
	}
	jc.TokenFile = tokenFile
	err = s.e.editConfigLocked(func(m map[string]json.RawMessage) error {
		next := jc
		if prev, ok := m["jira"]; ok && string(prev) != "null" {
			var cur jiraConfig
			if json.Unmarshal(prev, &cur) == nil {
				next.Off = cur.Off
			}
		}
		b, err := json.Marshal(next)
		m["jira"] = b
		return err
	}, writeBefore)
	if err != nil {
		restoreProjects()
		if wroteToken {
			if hadPrevToken {
				_ = writePrivate(tokenPath, string(prevToken))
			} else {
				_ = os.Remove(tokenPath)
			}
		}
		edits.Unlock()
		return "", fmt.Errorf("Jira answers as %s, but nothing was saved: %w", who, err)
	}
	edits.Unlock()
	s.e.dropJiraPreview(f.PreviewID)
	return "Jira answers as " + who + ". Saved: the next pass uses it.", nil
}

// JiraPreview reads the unsaved Jira project preview bound to id and site.
func (s *setup) JiraPreview(id, site string) (discovered, manual []tickets.JiraProject, ok bool) {
	disc, man, _, ok := s.e.loadJiraPreview(id, site)
	return disc, man, ok
}

// JiraOn takes Jira's tickets, or stops, as jira on and off do.
func (s *setup) JiraOn(on bool) (string, error) { return s.e.jiraOn(on) }

// removeJiraProject removes a manually added Jira project from the cached
// manual project list and the orchestrator config (or from an unsaved Test
// preview when save is false). Auto-discovered projects can't be removed,
// only switched off.
func (s *setup) removeJiraProject(f page.JiraForm, save bool) (string, error) {
	key := strings.ToUpper(strings.TrimSpace(f.RemoveProject))
	if !projectKey.MatchString(key) {
		return "", fmt.Errorf("%q must be a Jira project key, such as PROJ or KW", strings.TrimSpace(f.RemoveProject))
	}
	if !save {
		discovered, manual, removed, ok := s.e.loadJiraPreview(f.PreviewID, f.Site)
		if !ok {
			discovered, manual = s.e.loadJiraProjects(f.Site)
		}
		edits.Lock()
		if c, cerr := loadConfig(s.e.orchPath); cerr == nil && c.Jira != nil && normalizeJiraSite(c.Jira.BaseURL) == normalizeJiraSite(f.Site) {
			for _, k := range c.Jira.Projects {
				if !slices.ContainsFunc(removed, func(r string) bool { return strings.EqualFold(r, k) }) {
					manual = append(manual, tickets.JiraProject{Key: k})
				}
			}
		}
		edits.Unlock()
		discSet := map[string]bool{}
		for _, p := range discovered {
			discSet[strings.ToUpper(strings.TrimSpace(p.Key))] = true
		}
		if discSet[key] {
			return "", fmt.Errorf("project %s was auto-discovered from your Jira activity and can't be removed; switch it off instead", key)
		}
		manual = cleanJiraProjects(manual, discSet)
		inManual := slices.ContainsFunc(manual, func(p tickets.JiraProject) bool { return strings.EqualFold(p.Key, key) })
		sel, _ := parseProjects(f.Projects)
		added, _ := parseProjects(f.AddProjects)
		inForm := slices.Contains(sel, key) || slices.Contains(added, key)
		if !inManual && !inForm {
			return "", fmt.Errorf("project %s isn't in your Jira projects", key)
		}
		keptManual := slices.DeleteFunc(slices.Clone(manual), func(p tickets.JiraProject) bool { return strings.EqualFold(p.Key, key) })
		if !slices.ContainsFunc(removed, func(r string) bool { return strings.EqualFold(r, key) }) {
			removed = append(removed, key)
		}
		s.e.previewJiraProjects(f.PreviewID, f.Site, discovered, keptManual, removed...)
		return "Removed Jira project " + key + " from the preview. Nothing is saved until you save.", nil
	}
	edits.Lock()
	defer edits.Unlock()
	c, err := loadConfig(s.e.orchPath)
	if err != nil {
		return "", err
	}
	if c.Jira == nil {
		return "", errors.New("Jira isn't set up: agy-orchestrator jira set, or the page's Jira form, sets it up")
	}
	j := *c.Jira
	if rawSite := strings.TrimSpace(f.Site); rawSite != "" && normalizeJiraSite(rawSite) != normalizeJiraSite(j.BaseURL) {
		return "", fmt.Errorf("Jira site %s isn't saved yet; save the Jira settings before removing a project", rawSite)
	}
	discovered, manual := s.e.loadJiraProjects(j.BaseURL)
	if slices.ContainsFunc(discovered, func(p tickets.JiraProject) bool { return strings.EqualFold(p.Key, key) }) {
		return "", fmt.Errorf("project %s was auto-discovered from your Jira activity and can't be removed; switch it off instead", key)
	}
	inManual := slices.ContainsFunc(manual, func(p tickets.JiraProject) bool { return strings.EqualFold(p.Key, key) })
	inSelected := slices.ContainsFunc(j.Projects, func(k string) bool { return strings.EqualFold(k, key) })
	if !inManual && !inSelected {
		return "", fmt.Errorf("project %s isn't in your Jira projects", key)
	}
	keptManual := slices.DeleteFunc(slices.Clone(manual), func(p tickets.JiraProject) bool { return strings.EqualFold(p.Key, key) })
	if !inSelected {
		if err := s.e.saveJiraProjects(j.BaseURL, discovered, keptManual); err != nil {
			return "", err
		}
		return "Removed Jira project " + key + ".", nil
	}
	restoreProjects := s.e.snapshotJiraProjects()
	err = s.e.editConfigLocked(func(m map[string]json.RawMessage) error {
		var cur jiraConfig
		if err := json.Unmarshal(m["jira"], &cur); err != nil {
			return fmt.Errorf("jira: %w", err)
		}
		cur.Projects = slices.DeleteFunc(cur.Projects, func(p string) bool { return strings.EqualFold(p, key) })
		b, err := json.Marshal(cur)
		m["jira"] = b
		return err
	}, func() error {
		return s.e.saveJiraProjects(j.BaseURL, discovered, keptManual)
	})
	if err != nil {
		restoreProjects()
		return "", err
	}
	return "Removed Jira project " + key + ".", nil
}
