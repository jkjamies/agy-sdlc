package page

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	maxVerifyJSONBytes  = 1 << 20
	maxVerifyYAMLBytes  = 1 << 20
	maxVerifyPWFlowByte = uiverify.MaxPlaywrightFlowBytes
	maxVerifyDiagBytes  = 256 << 10
	maxVerifyTextRunes  = 2000
)

// VerifierProviderState holds one UI verification provider's MCP server and
// allowlist settings shown on the Setup page.
type VerifierProviderState struct {
	Name              string
	Label             string
	MCPServer         string
	DefaultMCPServer  string
	AllowedTools      string
	DefaultTools      []string
	UsingDefaultTools bool
}

// VerifierProviderForm is what the owner submits to update one provider's MCP
// server and tool allowlist on the Setup page.
type VerifierProviderForm struct {
	MCPServer    string
	AllowedTools string
	DefaultTools bool
}

// VerifierState holds the global UI verifier and multi-provider MCP driver
// settings shown on the Setup page.
type VerifierState struct {
	MCPServer           string
	DefaultMCPServer    string
	AllowedTools        string
	DefaultTools        []string
	UsingDefaultTools   bool
	Providers           map[string]VerifierProviderState
	RecordVideo         bool
	DefaultMode         string
	MaxVideoMB          string
	MaxScreenshotMB     string
	MaxScreenshots      string
	DefaultTimeout      string
	DefaultMaxVideoMB   int64
	DefaultMaxShotMB    int64
	DefaultMaxShots     int
	DefaultTimeoutLabel string
}

// VerifierForm is what the owner submits to update top-level verifier settings.
type VerifierForm struct {
	MCPServer       string
	AllowedTools    string
	DefaultTools    bool
	Providers       map[string]VerifierProviderForm
	RecordVideo     bool
	DefaultMode     string
	MaxVideoMB      string
	MaxScreenshotMB string
	MaxScreenshots  string
	DefaultTimeout  string
}

// RepoUIVerifyState holds per-repository ui_verify settings shown in the Setup
// repository Settings drawer.
type RepoUIVerifyState struct {
	Enabled          bool
	Provider         string
	Platform         string
	Mode             string
	AppID            string
	URL              string
	AllowedOrigins   string
	Viewport         string
	Device           string
	MCPServer        string
	Build            string
	Install          string
	Start            string
	ReadyCheck       string
	Teardown         string
	RecordVideo      string // "inherit", "true", or "false"
	StrictDeviations bool
	ReproduceBugs    bool
	MaxVerifyFixes   string
	Timeout          string
	Model            string
}

// RepoUIVerifyForm is what the owner submits to configure or disable a
// repository's ui_verify settings.
type RepoUIVerifyForm struct {
	Repo             string
	Off              bool
	Provider         string
	Platform         string
	Mode             string
	AppID            string
	URL              string
	AllowedOrigins   string
	Viewport         string
	Device           string
	MCPServer        string
	Build            string
	Install          string
	Start            string
	ReadyCheck       string
	Teardown         string
	RecordVideo      string // "inherit", "true", or "false"
	StrictDeviations bool
	ReproduceBugs    bool
	MaxVerifyFixes   string
	Timeout          string
	Model            string
}

type apiVerifierProviderState struct {
	Name              string   `json:"name"`
	Label             string   `json:"label"`
	MCPServer         string   `json:"mcpServer"`
	DefaultMCPServer  string   `json:"defaultMcpServer"`
	AllowedTools      string   `json:"allowedTools"`
	DefaultTools      []string `json:"defaultTools"`
	UsingDefaultTools bool     `json:"usingDefaultTools"`
}

type apiVerifierState struct {
	MCPServer           string                              `json:"mcpServer"`
	DefaultMCPServer    string                              `json:"defaultMcpServer"`
	AllowedTools        string                              `json:"allowedTools"`
	DefaultTools        []string                            `json:"defaultTools"`
	UsingDefaultTools   bool                                `json:"usingDefaultTools"`
	Providers           map[string]apiVerifierProviderState `json:"providers,omitempty"`
	RecordVideo         bool                                `json:"recordVideo"`
	DefaultMode         string                              `json:"defaultMode"`
	MaxVideoMB          string                              `json:"maxVideoMb"`
	MaxScreenshotMB     string                              `json:"maxScreenshotMb"`
	MaxScreenshots      string                              `json:"maxScreenshots"`
	DefaultTimeout      string                              `json:"defaultTimeout"`
	DefaultMaxVideoMB   int64                               `json:"defaultMaxVideoMb"`
	DefaultMaxShotMB    int64                               `json:"defaultMaxShotMb"`
	DefaultMaxShots     int                                 `json:"defaultMaxShots"`
	DefaultTimeoutLabel string                              `json:"defaultTimeoutLabel"`
}

type apiRepoUIVerify struct {
	Enabled          bool   `json:"enabled"`
	Provider         string `json:"provider"`
	Platform         string `json:"platform"`
	Mode             string `json:"mode"`
	AppID            string `json:"appId"`
	URL              string `json:"url"`
	AllowedOrigins   string `json:"allowedOrigins"`
	Viewport         string `json:"viewport"`
	Device           string `json:"device"`
	MCPServer        string `json:"mcpServer"`
	Build            string `json:"build"`
	Install          string `json:"install"`
	Start            string `json:"start"`
	ReadyCheck       string `json:"readyCheck"`
	Teardown         string `json:"teardown"`
	RecordVideo      string `json:"recordVideo"`
	StrictDeviations bool   `json:"strictDeviations"`
	ReproduceBugs    bool   `json:"reproduceBugs"`
	MaxVerifyFixes   string `json:"maxVerifyFixes"`
	Timeout          string `json:"timeout"`
	Model            string `json:"model"`
}

type apiVerificationScenario struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Kind          string   `json:"kind"`
	Preconditions []string `json:"preconditions"`
	Steps         []string `json:"steps"`
	Expected      []string `json:"expected"`
}

type apiVerificationPlan struct {
	Summary   string                    `json:"summary"`
	Scenarios []apiVerificationScenario `json:"scenarios"`
	Notes     []string                  `json:"notes"`
}

type apiVerificationCriterion struct {
	ID            string   `json:"id"`
	Status        string   `json:"status"`
	Observed      string   `json:"observed"`
	Deviation     string   `json:"deviation"`
	EvidenceFiles []string `json:"evidenceFiles"`
	ExecutedFlow  string   `json:"executedFlow"`
}

type apiVerificationScreenshot struct {
	Path       string `json:"path"`
	URL        string `json:"url"`
	Label      string `json:"label"`
	CapturedBy string `json:"capturedBy"`
	Bytes      int64  `json:"bytes"`
}

type apiVerificationFlow struct {
	Path string `json:"path"`
	URL  string `json:"url"`
}

type apiVerificationResult struct {
	Provider           string                      `json:"provider"`
	Platform           string                      `json:"platform"`
	Phase              string                      `json:"phase"`
	Status             string                      `json:"status"`
	Summary            string                      `json:"summary"`
	ModelID            string                      `json:"modelId"`
	ElapsedSeconds     float64                     `json:"elapsedSeconds"`
	ReproReplayStatus  string                      `json:"reproReplayStatus,omitempty"`
	ReproReplaySummary string                      `json:"reproReplaySummary,omitempty"`
	Warnings           []string                    `json:"warnings"`
	Criteria           []apiVerificationCriterion  `json:"criteria"`
	VideoURL           string                      `json:"videoUrl"`
	VideoBytes         int64                       `json:"videoBytes"`
	Screenshots        []apiVerificationScreenshot `json:"screenshots"`
	Flows              []apiVerificationFlow       `json:"flows"`
}

type apiVerificationView struct {
	Plan   *apiVerificationPlan   `json:"plan,omitempty"`
	Result *apiVerificationResult `json:"result,omitempty"`
}

func toAPIVerifierState(v VerifierState) apiVerifierState {
	defs := make([]string, len(v.DefaultTools))
	for i, t := range v.DefaultTools {
		defs[i] = plain(t)
	}
	var providers map[string]apiVerifierProviderState
	if len(v.Providers) > 0 {
		providers = make(map[string]apiVerifierProviderState, len(v.Providers))
		for k, p := range v.Providers {
			pDefs := make([]string, len(p.DefaultTools))
			for i, t := range p.DefaultTools {
				pDefs[i] = plain(t)
			}
			providers[plain(k)] = apiVerifierProviderState{
				Name:              plain(p.Name),
				Label:             plain(p.Label),
				MCPServer:         plain(p.MCPServer),
				DefaultMCPServer:  plain(p.DefaultMCPServer),
				AllowedTools:      plain(p.AllowedTools),
				DefaultTools:      pDefs,
				UsingDefaultTools: p.UsingDefaultTools,
			}
		}
	}
	return apiVerifierState{
		MCPServer:           plain(v.MCPServer),
		DefaultMCPServer:    plain(v.DefaultMCPServer),
		AllowedTools:        plain(v.AllowedTools),
		DefaultTools:        defs,
		UsingDefaultTools:   v.UsingDefaultTools,
		Providers:           providers,
		RecordVideo:         v.RecordVideo,
		DefaultMode:         plain(v.DefaultMode),
		MaxVideoMB:          plain(v.MaxVideoMB),
		MaxScreenshotMB:     plain(v.MaxScreenshotMB),
		MaxScreenshots:      plain(v.MaxScreenshots),
		DefaultTimeout:      plain(v.DefaultTimeout),
		DefaultMaxVideoMB:   v.DefaultMaxVideoMB,
		DefaultMaxShotMB:    v.DefaultMaxShotMB,
		DefaultMaxShots:     v.DefaultMaxShots,
		DefaultTimeoutLabel: plain(v.DefaultTimeoutLabel),
	}
}

func toAPIRepoUIVerify(v RepoUIVerifyState) apiRepoUIVerify {
	return apiRepoUIVerify{
		Enabled:          v.Enabled,
		Provider:         plain(v.Provider),
		Platform:         plain(v.Platform),
		Mode:             plain(v.Mode),
		AppID:            plain(v.AppID),
		URL:              plain(v.URL),
		AllowedOrigins:   plain(v.AllowedOrigins),
		Viewport:         plain(v.Viewport),
		Device:           plain(v.Device),
		MCPServer:        plain(v.MCPServer),
		Build:            plain(v.Build),
		Install:          plain(v.Install),
		Start:            plain(v.Start),
		ReadyCheck:       plain(v.ReadyCheck),
		Teardown:         plain(v.Teardown),
		RecordVideo:      plain(v.RecordVideo),
		StrictDeviations: v.StrictDeviations,
		ReproduceBugs:    v.ReproduceBugs,
		MaxVerifyFixes:   plain(v.MaxVerifyFixes),
		Timeout:          plain(v.Timeout),
		Model:            plain(v.Model),
	}
}

func (p *Page) buildAPIVerification(row Row, left *RunLeft) *apiVerificationView {
	var uiRes *uiverify.Result
	if left != nil && left.UIVerification != nil {
		uiRes = left.UIVerification
	} else if !row.Pruned && p.VerifyDir != nil {
		uiRes = readVerifyResultJSON(p.verifyDirForRecord(row))
	}
	if row.VerificationPlan == nil && uiRes == nil {
		return nil
	}
	view := &apiVerificationView{}
	if row.VerificationPlan != nil {
		view.Plan = toAPIVerificationPlan(row.VerificationPlan)
	}
	if uiRes != nil {
		view.Result = p.toAPIVerificationResult(row.ID, uiRes)
	}
	return view
}

func (p *Page) verifyDirForRecord(row Row) string {
	if p.VerifyDir == nil {
		return ""
	}
	if tid := row.Task.ID; tid != "" {
		if dir := p.VerifyDir(tid); dir != "" {
			return dir
		}
	}
	return p.VerifyDir(row.ID)
}

func openConfinedRegularFile(dir, relPath string, maxBytes int64) (f *os.File, info os.FileInfo, cleanup func(), ok bool) {
	if dir == "" {
		return nil, nil, nil, false
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, nil, false
	}
	info, err = root.Lstat(relPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		_ = root.Close()
		return nil, nil, nil, false
	}
	f, err = root.Open(relPath)
	if err != nil {
		_ = root.Close()
		return nil, nil, nil, false
	}
	if got, err := f.Stat(); err != nil || !os.SameFile(info, got) {
		_ = f.Close()
		_ = root.Close()
		return nil, nil, nil, false
	}
	return f, info, func() {
		_ = f.Close()
		_ = root.Close()
	}, true
}

func readVerifyResultJSON(verifyDir string) *uiverify.Result {
	f, _, cleanup, ok := openConfinedRegularFile(verifyDir, "verification.json", maxVerifyJSONBytes)
	if !ok {
		return nil
	}
	defer cleanup()
	raw, err := io.ReadAll(io.LimitReader(f, maxVerifyJSONBytes+1))
	if err != nil || int64(len(raw)) > maxVerifyJSONBytes {
		return nil
	}
	var res uiverify.Result
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil
	}
	if res.Status == "" {
		return nil
	}
	return &res
}

func scrubVerifyText(s string) string {
	cleaned := plain(s)
	if len(secretscan.Found(s)) > 0 || len(secretscan.Found(cleaned)) > 0 {
		return "(withheld: it looked like it held a credential)"
	}
	if utf8.RuneCountInString(cleaned) > maxVerifyTextRunes {
		return string([]rune(cleaned)[:maxVerifyTextRunes])
	}
	return cleaned
}

func scrubVerifySlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, scrubVerifyText(s))
	}
	return out
}

func toAPIVerificationPlan(plan *uiverify.Plan) *apiVerificationPlan {
	scenarios := make([]apiVerificationScenario, 0, len(plan.Scenarios))
	for _, sc := range plan.Scenarios {
		scenarios = append(scenarios, apiVerificationScenario{
			ID:            scrubVerifyText(sc.ID),
			Title:         scrubVerifyText(sc.Title),
			Kind:          scrubVerifyText(sc.Kind),
			Preconditions: scrubVerifySlice(sc.Preconditions),
			Steps:         scrubVerifySlice(sc.Steps),
			Expected:      scrubVerifySlice(sc.Expected),
		})
	}
	return &apiVerificationPlan{
		Summary:   scrubVerifyText(plan.Summary),
		Scenarios: scenarios,
		Notes:     scrubVerifySlice(plan.Notes),
	}
}

func validSafeArtifactPath(rel string) bool {
	return uiverify.ValidArtifactRelPath(rel) && len(secretscan.Found(rel)) == 0
}

func (p *Page) verifyMediaURL(recordID, relPath string) string {
	if !validSafeArtifactPath(relPath) {
		return ""
	}
	segs := strings.Split(relPath, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return "/" + p.Key + "/api/records/" + url.PathEscape(recordID) + "/verify-media/" + strings.Join(segs, "/")
}

func (p *Page) toAPIVerificationResult(recordID string, res *uiverify.Result) *apiVerificationResult {
	criteria := make([]apiVerificationCriterion, 0, len(res.Criteria))
	for _, c := range res.Criteria {
		ev := make([]string, 0, len(c.EvidenceFiles))
		for _, f := range c.EvidenceFiles {
			if validSafeArtifactPath(f) {
				ev = append(ev, plain(f))
			}
		}
		criteria = append(criteria, apiVerificationCriterion{
			ID:            scrubVerifyText(c.ID),
			Status:        scrubVerifyText(c.Status),
			Observed:      scrubVerifyText(c.Observed),
			Deviation:     scrubVerifyText(c.Deviation),
			EvidenceFiles: ev,
			ExecutedFlow:  scrubVerifyText(c.ExecutedFlow),
		})
	}
	shots := make([]apiVerificationScreenshot, 0, len(res.Artifacts.Screenshots))
	for _, s := range res.Artifacts.Screenshots {
		u := p.verifyMediaURL(recordID, s.Path)
		if u == "" {
			continue
		}
		shots = append(shots, apiVerificationScreenshot{
			Path:       plain(s.Path),
			URL:        u,
			Label:      scrubVerifyText(s.Label),
			CapturedBy: scrubVerifyText(s.CapturedBy),
			Bytes:      s.SizeBytes,
		})
	}
	flows := make([]apiVerificationFlow, 0, len(res.Artifacts.Flows))
	for _, f := range res.Artifacts.Flows {
		u := p.verifyMediaURL(recordID, f)
		if u == "" {
			continue
		}
		flows = append(flows, apiVerificationFlow{
			Path: plain(f),
			URL:  u,
		})
	}
	var videoURL string
	if res.Artifacts.Video != "" {
		videoURL = p.verifyMediaURL(recordID, res.Artifacts.Video)
	}
	return &apiVerificationResult{
		Provider:           scrubVerifyText(res.Provider),
		Platform:           scrubVerifyText(res.Platform),
		Phase:              scrubVerifyText(res.Phase),
		Status:             scrubVerifyText(res.Status),
		Summary:            scrubVerifyText(res.Summary),
		ModelID:            scrubVerifyText(res.ModelID),
		ElapsedSeconds:     res.ElapsedSeconds,
		ReproReplayStatus:  scrubVerifyText(res.ReproReplayStatus),
		ReproReplaySummary: scrubVerifyText(res.ReproReplaySummary),
		Warnings:           scrubVerifySlice(res.Warnings),
		Criteria:           criteria,
		VideoURL:           videoURL,
		VideoBytes:         res.Artifacts.VideoBytes,
		Screenshots:        shots,
		Flows:              flows,
	}
}

// apiVerifyMedia streams a single verified local UI verification artifact
// (.png, .jpg/.jpeg, .mp4, .webm, .yaml/.yml, .pw.json, or
// logs/browser-diagnostics.json) from the record's confined verify/ directory
// via os.OpenRoot, enforcing magic-byte validation, size limits, nosniff/CSP
// headers, and HTTP Range support via http.ServeContent.
func (p *Page) apiVerifyMedia(w http.ResponseWriter, r *http.Request, id, relPath string) {
	if p.VerifyDir == nil {
		writeAPIError(w, http.StatusNotFound, "verification media is not available")
		return
	}
	p.apiConfinedMedia(w, r, id, relPath, p.verifyDirForRecord, "verification")
}

func (p *Page) apiConfinedMedia(w http.ResponseWriter, r *http.Request, id, relPath string, dirFor func(Row) string, label string) {
	if !validSafeArtifactPath(relPath) {
		writeAPIError(w, http.StatusBadRequest, "invalid artifact path")
		return
	}
	contentType, maxBytes, ok := verifyMediaSpec(relPath)
	if !ok {
		writeAPIError(w, http.StatusNotFound, "unsupported artifact type")
		return
	}
	row, code, msg := p.lookupRow(id)
	if code != http.StatusOK {
		writeAPIError(w, code, msg)
		return
	}
	if row.Pruned {
		writeAPIError(w, http.StatusNotFound, label+" artifacts were pruned")
		return
	}
	mediaDir := dirFor(row)
	f, info, cleanup, ok := openConfinedRegularFile(mediaDir, relPath, maxBytes)
	if !ok {
		writeAPIError(w, http.StatusNotFound, label+" media not found")
		return
	}
	defer cleanup()
	if isVerifyTextArtifact(relPath) {
		raw, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
		if rerr != nil || len(raw) == 0 || int64(len(raw)) > maxBytes || !matchesVerifyMediaMagic(relPath, raw) {
			writeAPIError(w, http.StatusForbidden, "verification media failed content check")
			return
		}
		isJSONArtifact := isVerifyBrowserDiagnostics(relPath) || isVerifyPlaywrightFlow(relPath)
		if len(secretscan.Found(string(raw))) > 0 || (isJSONArtifact && jsonHasSecret(raw)) {
			writeAPIError(w, http.StatusForbidden, "verification artifact withheld: it looked like it held a credential")
			return
		}
		setVerifyMediaHeaders(w, contentType)
		http.ServeContent(w, r, path.Base(relPath), info.ModTime(), bytes.NewReader(raw))
		return
	}
	head := make([]byte, 512)
	n, rerr := f.ReadAt(head, 0)
	if (rerr != nil && rerr != io.EOF) || !matchesVerifyMediaMagic(relPath, head[:n]) {
		writeAPIError(w, http.StatusForbidden, label+" media failed content check")
		return
	}
	setVerifyMediaHeaders(w, contentType)
	http.ServeContent(w, r, path.Base(relPath), info.ModTime(), f)
}

func isVerifyPlaywrightFlow(relPath string) bool {
	lower := strings.ToLower(relPath)
	base := path.Base(lower)
	return len(base) > len(".pw.json") && strings.HasSuffix(base, ".pw.json")
}

func isVerifyBrowserDiagnostics(relPath string) bool {
	return strings.EqualFold(relPath, "logs/browser-diagnostics.json")
}

// jsonHasSecret scans every decoded JSON string token (both object keys and
// string values, including duplicate keys) so JSON Unicode escapes and
// duplicate-key overrides cannot hide credentials from secretscan.
func jsonHasSecret(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true
		}
		if s, ok := tok.(string); ok && len(secretscan.Found(s)) > 0 {
			return true
		}
	}
}

func isVerifyTextArtifact(relPath string) bool {
	ext := strings.ToLower(path.Ext(relPath))
	return ext == ".yaml" || ext == ".yml" || isVerifyPlaywrightFlow(relPath) || isVerifyBrowserDiagnostics(relPath)
}

func setVerifyMediaHeaders(w http.ResponseWriter, contentType string) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Type", contentType)
}

func verifyMediaSpec(relPath string) (contentType string, maxBytes int64, ok bool) {
	switch {
	case isVerifyPlaywrightFlow(relPath):
		return "application/json; charset=utf-8", maxVerifyPWFlowByte, true
	case isVerifyBrowserDiagnostics(relPath):
		return "application/json; charset=utf-8", maxVerifyDiagBytes, true
	}
	switch strings.ToLower(path.Ext(relPath)) {
	case ".png":
		return "image/png", 32 << 20, true
	case ".jpg", ".jpeg":
		return "image/jpeg", 32 << 20, true
	case ".mp4":
		return "video/mp4", 256 << 20, true
	case ".webm":
		return "video/webm", 256 << 20, true
	case ".yaml", ".yml":
		return "text/plain; charset=utf-8", maxVerifyYAMLBytes, true
	default:
		return "", 0, false
	}
}

func matchesVerifyMediaMagic(relPath string, head []byte) bool {
	switch {
	case isVerifyPlaywrightFlow(relPath):
		return len(head) > 0 && utf8.Valid(head) && bytes.IndexByte(head, 0) < 0 && uiverify.ValidatePlaywrightFlow(string(head)) == nil
	case isVerifyBrowserDiagnostics(relPath):
		return len(head) > 0 && utf8.Valid(head) && bytes.IndexByte(head, 0) < 0 && json.Valid(head)
	}
	switch strings.ToLower(path.Ext(relPath)) {
	case ".png":
		return len(head) >= 8 && bytes.Equal(head[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case ".jpg", ".jpeg":
		return len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff
	case ".mp4":
		return len(head) >= 8 && string(head[4:8]) == "ftyp"
	case ".webm":
		return len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
	case ".yaml", ".yml":
		return len(head) > 0 && utf8.Valid(head) && bytes.IndexByte(head, 0) < 0
	default:
		return false
	}
}

func (p *Page) apiSetupVerifierAction(w http.ResponseWriter, r *http.Request) {
	if p.Setup.Verifier == nil {
		writeAPIError(w, http.StatusNotFound, "verifier setup is not available")
		return
	}
	var req struct {
		MCPServer    string `json:"mcpServer"`
		AllowedTools string `json:"allowedTools"`
		DefaultTools bool   `json:"defaultTools"`
		Providers    map[string]struct {
			MCPServer    string `json:"mcpServer"`
			AllowedTools string `json:"allowedTools"`
			DefaultTools bool   `json:"defaultTools"`
		} `json:"providers"`
		RecordVideo     bool   `json:"recordVideo"`
		DefaultMode     string `json:"defaultMode"`
		MaxVideoMB      string `json:"maxVideoMb"`
		MaxScreenshotMB string `json:"maxScreenshotMb"`
		MaxScreenshots  string `json:"maxScreenshots"`
		DefaultTimeout  string `json:"defaultTimeout"`
	}
	if !p.decodeAPIJSON(w, r, maxEditForm, &req) {
		return
	}
	var providers map[string]VerifierProviderForm
	if len(req.Providers) > 0 {
		providers = make(map[string]VerifierProviderForm, len(req.Providers))
		for k, pf := range req.Providers {
			providers[k] = VerifierProviderForm{
				MCPServer:    pf.MCPServer,
				AllowedTools: pf.AllowedTools,
				DefaultTools: pf.DefaultTools,
			}
		}
	}
	msg, err := p.Setup.Verifier(VerifierForm{
		MCPServer:       req.MCPServer,
		AllowedTools:    req.AllowedTools,
		DefaultTools:    req.DefaultTools,
		Providers:       providers,
		RecordVideo:     req.RecordVideo,
		DefaultMode:     req.DefaultMode,
		MaxVideoMB:      req.MaxVideoMB,
		MaxScreenshotMB: req.MaxScreenshotMB,
		MaxScreenshots:  req.MaxScreenshots,
		DefaultTimeout:  req.DefaultTimeout,
	})
	p.finishAPISetup(w, msg, err)
}

func (p *Page) apiSetupRepoVerifyAction(w http.ResponseWriter, r *http.Request) {
	if p.Setup.RepoVerify == nil {
		writeAPIError(w, http.StatusNotFound, "repo verifier setup is not available")
		return
	}
	var req struct {
		Repo             string `json:"repo"`
		Off              bool   `json:"off"`
		Provider         string `json:"provider"`
		Platform         string `json:"platform"`
		Mode             string `json:"mode"`
		AppID            string `json:"appId"`
		URL              string `json:"url"`
		AllowedOrigins   string `json:"allowedOrigins"`
		Viewport         string `json:"viewport"`
		Device           string `json:"device"`
		MCPServer        string `json:"mcpServer"`
		Build            string `json:"build"`
		Install          string `json:"install"`
		Start            string `json:"start"`
		ReadyCheck       string `json:"readyCheck"`
		Teardown         string `json:"teardown"`
		RecordVideo      string `json:"recordVideo"`
		StrictDeviations bool   `json:"strictDeviations"`
		ReproduceBugs    bool   `json:"reproduceBugs"`
		MaxVerifyFixes   string `json:"maxVerifyFixes"`
		Timeout          string `json:"timeout"`
		Model            string `json:"model"`
	}
	if !p.decodeAPIJSON(w, r, maxEditForm, &req) {
		return
	}
	msg, err := p.Setup.RepoVerify(RepoUIVerifyForm{
		Repo:             req.Repo,
		Off:              req.Off,
		Provider:         req.Provider,
		Platform:         req.Platform,
		Mode:             req.Mode,
		AppID:            req.AppID,
		URL:              req.URL,
		AllowedOrigins:   req.AllowedOrigins,
		Viewport:         req.Viewport,
		Device:           req.Device,
		MCPServer:        req.MCPServer,
		Build:            req.Build,
		Install:          req.Install,
		Start:            req.Start,
		ReadyCheck:       req.ReadyCheck,
		Teardown:         req.Teardown,
		RecordVideo:      req.RecordVideo,
		StrictDeviations: req.StrictDeviations,
		ReproduceBugs:    req.ReproduceBugs,
		MaxVerifyFixes:   req.MaxVerifyFixes,
		Timeout:          req.Timeout,
		Model:            req.Model,
	})
	p.finishAPISetup(w, msg, err)
}
