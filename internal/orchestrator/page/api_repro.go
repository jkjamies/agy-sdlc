package page

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

type apiReproView struct {
	Needed       bool                        `json:"needed"`
	Status       string                      `json:"status"`
	BaseSHA      string                      `json:"baseSha"`
	Summary      string                      `json:"summary"`
	Observed     string                      `json:"observed"`
	StepsTried   []string                    `json:"stepsTried"`
	VideoURL     string                      `json:"videoUrl"`
	VideoBytes   int64                       `json:"videoBytes"`
	Screenshots  []apiVerificationScreenshot `json:"screenshots"`
	FlowPath     string                      `json:"flowPath"`
	FlowURL      string                      `json:"flowUrl"`
	Attempts     int                         `json:"attempts"`
	Skipped      bool                        `json:"skipped"`
	ReproSeconds float64                     `json:"reproSeconds"`
}

type apiWorkflowVerifier struct {
	Label        string                 `json:"label"`
	Triggers     string                 `json:"triggers"`
	State        string                 `json:"state"`
	DockModuleID string                 `json:"dockModuleId"`
	Repro        apiWorkflowStage       `json:"repro"`
	Verify       apiWorkflowStage       `json:"verify"`
	Connectors   []apiWorkflowConnector `json:"connectors"`
	AriaLabel    string                 `json:"ariaLabel"`
}

func toAPIWorkflowVerifier(v *WorkflowVerifier) *apiWorkflowVerifier {
	if v == nil {
		return nil
	}
	conns := make([]apiWorkflowConnector, len(v.Connectors))
	for i, c := range v.Connectors {
		conns[i] = apiWorkflowConnector{ID: plain(c.ID), Label: plain(c.Label), State: plain(c.State)}
	}
	return &apiWorkflowVerifier{
		Label:        plain(v.Label),
		Triggers:     plain(v.Triggers),
		State:        plain(v.State),
		DockModuleID: "validator",
		Repro:        toAPIWorkflowStage(v.Repro, "verifier"),
		Verify:       toAPIWorkflowStage(v.Verify, "verifier"),
		Connectors:   conns,
		AriaLabel:    plain(v.AriaLabel),
	}
}

func (p *Page) reproDirForRecord(row Row) string {
	if p.ReproDir == nil || row.ID == "" {
		return ""
	}
	return p.ReproDir(row.ID + "-repro")
}

func (p *Page) reproMediaURL(recordID, relPath string) string {
	if !validSafeArtifactPath(relPath) {
		return ""
	}
	segs := strings.Split(relPath, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	return "/" + p.Key + "/api/records/" + url.PathEscape(recordID) + "/repro-media/" + strings.Join(segs, "/")
}

func readReproResultJSON(reproDir string) *uiverify.ReproResult {
	f, _, cleanup, ok := openConfinedRegularFile(reproDir, "repro.json", maxVerifyJSONBytes)
	if !ok {
		return nil
	}
	defer cleanup()
	raw, err := io.ReadAll(io.LimitReader(f, maxVerifyJSONBytes+1))
	if err != nil || int64(len(raw)) > maxVerifyJSONBytes {
		return nil
	}
	var res uiverify.ReproResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil
	}
	if res.Status == "" {
		return nil
	}
	return &res
}

func (p *Page) buildAPIRepro(row Row, left *RunLeft) *apiReproView {
	var diskRes *uiverify.ReproResult
	if left != nil && left.Repro != nil {
		diskRes = left.Repro
	} else if !row.Pruned && p.ReproDir != nil {
		diskRes = readReproResultJSON(p.reproDirForRecord(row))
	}
	if row.Repro == nil && diskRes == nil {
		return nil
	}
	view := &apiReproView{
		StepsTried:  []string{},
		Screenshots: []apiVerificationScreenshot{},
	}
	if row.Repro != nil {
		view.Needed = row.Repro.Needed
		view.Status = plain(row.Repro.Status)
		view.BaseSHA = plain(row.Repro.BaseSHA)
		view.Summary = scrubVerifyText(row.Repro.Summary)
		view.Observed = scrubVerifyText(row.Repro.Observed)
		view.StepsTried = scrubVerifySlice(row.Repro.StepsTried)
		view.Attempts = row.Repro.Attempts
		view.Skipped = row.Repro.Skipped
		if !row.Pruned {
			if row.Repro.Video != "" {
				view.VideoURL = p.reproMediaURL(row.ID, row.Repro.Video)
			}
			if row.Repro.FlowPath != "" {
				if u := p.reproMediaURL(row.ID, row.Repro.FlowPath); u != "" {
					view.FlowPath = plain(row.Repro.FlowPath)
					view.FlowURL = u
				}
			}
			for _, sp := range row.Repro.Screenshots {
				if u := p.reproMediaURL(row.ID, sp); u != "" {
					view.Screenshots = append(view.Screenshots, apiVerificationScreenshot{
						Path: plain(sp),
						URL:  u,
					})
				}
			}
		}
	}
	if diskRes != nil {
		view.Status = cmp.Or(view.Status, plain(diskRes.Status))
		view.BaseSHA = cmp.Or(view.BaseSHA, plain(diskRes.BaseSHA))
		view.Summary = cmp.Or(view.Summary, scrubVerifyText(diskRes.Summary))
		view.Observed = cmp.Or(view.Observed, scrubVerifyText(diskRes.Observed))
		if len(view.StepsTried) == 0 && len(diskRes.StepsTried) > 0 {
			view.StepsTried = scrubVerifySlice(diskRes.StepsTried)
		}
		view.ReproSeconds = diskRes.ElapsedSeconds
		if !row.Pruned {
			if diskRes.Artifacts.Video != "" {
				view.VideoURL = p.reproMediaURL(row.ID, diskRes.Artifacts.Video)
				view.VideoBytes = diskRes.Artifacts.VideoBytes
			}
			if diskRes.FlowPath != "" {
				if u := p.reproMediaURL(row.ID, diskRes.FlowPath); u != "" {
					view.FlowPath = plain(diskRes.FlowPath)
					view.FlowURL = u
				}
			}
			if len(diskRes.Artifacts.Screenshots) > 0 {
				shots := make([]apiVerificationScreenshot, 0, len(diskRes.Artifacts.Screenshots))
				for _, s := range diskRes.Artifacts.Screenshots {
					u := p.reproMediaURL(row.ID, s.Path)
					if u == "" {
						continue
					}
					shots = append(shots, apiVerificationScreenshot{
						Path:       plain(s.Path),
						URL:        u,
						Label:      scrubVerifyText(s.Label),
						CapturedBy: plain(s.CapturedBy),
						Bytes:      s.SizeBytes,
					})
				}
				view.Screenshots = shots
			}
		}
	}
	if view.ReproSeconds == 0 {
		if left != nil && left.ReproSeconds > 0 {
			view.ReproSeconds = left.ReproSeconds
		} else if row.Total.ReproSeconds > 0 {
			view.ReproSeconds = row.Total.ReproSeconds
		}
	}
	return view
}

// apiReproMedia streams a single verified local bug reproduction artifact
// (.png, .jpg/.jpeg, .mp4, .webm, .yaml/.yml, .pw.json, or
// logs/browser-diagnostics.json) from the record's confined repro/ directory
// via os.OpenRoot, reusing the same magic-byte, size-cap, CSP, nosniff, and
// HTTP Range protections as apiVerifyMedia.
func (p *Page) apiReproMedia(w http.ResponseWriter, r *http.Request, id, relPath string) {
	if p.ReproDir == nil {
		writeAPIError(w, http.StatusNotFound, "reproduction media is not available")
		return
	}
	p.apiConfinedMedia(w, r, id, relPath, p.reproDirForRecord, "reproduction")
}
