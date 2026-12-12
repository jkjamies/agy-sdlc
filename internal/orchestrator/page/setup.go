package page

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

// maxSetupForm bounds a setup JSON payload, except an edited file, schedule,
// or MCP allowlist, which use maxEditForm.
const (
	maxSetupForm = 16 << 10
	maxEditForm  = 256 << 10
)

// longer gives an answer that asks the network, which can be slow just
// when setup is needed, the time Setup.Wait allows, past the server's own
// limit on writing.
func (p *Page) longer(w http.ResponseWriter) {
	if p.Setup.Wait > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(p.Setup.Wait))
	}
}

func newPreviewID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "p_" + hex.EncodeToString(b[:])
}

func projectJiraSetupState(jira *JiraState, preview func(id, site string) ([]tickets.JiraProject, []tickets.JiraProject, bool), form JiraForm, save bool, err error) {
	hasReqPreview := false
	if preview != nil && form.PreviewID != "" && form.PreviewID != "1" {
		if disc, man, ok := preview(form.PreviewID, form.Site); ok {
			jira.Discovered, jira.Manual = disc, man
			jira.PreviewID = form.PreviewID
			hasReqPreview = true
		}
	}
	if jira.PreviewID == "" && form.PreviewID != "" && (err == nil || form.Preview) {
		jira.PreviewID = form.PreviewID
	}
	if form.RemoveProject == "" {
		if err != nil && !hasReqPreview && !strings.EqualFold(strings.TrimRight(strings.TrimSpace(form.Site), "/"), strings.TrimRight(strings.TrimSpace(jira.Site), "/")) {
			jira.Discovered, jira.Manual = nil, nil
		}
		jira.Site, jira.Email, jira.Projects, jira.AddProjects, jira.CloudID = form.Site, form.Email, form.Projects, form.AddProjects, ""
		if err == nil || form.Preview {
			jira.Preview = true
		}
		if err == nil {
			jira.AddProjects = ""
			if strings.TrimSpace(form.AddProjects) != "" {
				jira.Projects = strings.TrimSpace(form.Projects + "\n" + form.AddProjects)
			}
		}
		if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
			jira.CloudID = form.CloudID
		}
		return
	}
	if !save {
		jira.Preview = true
		proj, addProj := form.Projects, form.AddProjects
		if err == nil {
			proj = removeProjectKey(proj, form.RemoveProject, "\n")
			addProj = removeProjectKey(addProj, form.RemoveProject, ", ")
		}
		jira.Site, jira.Email, jira.Projects, jira.AddProjects, jira.CloudID = form.Site, form.Email, proj, addProj, ""
		if tickets.CloudID.MatchString(strings.ToLower(strings.TrimSpace(form.CloudID))) {
			jira.CloudID = form.CloudID
		}
	}
}
