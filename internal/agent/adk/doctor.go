package adk

import (
	"fmt"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

// DoctorChecks validates the runtime.adk provider configuration, private secret
// file permissions (0400/0600), Vertex AI project/location settings, and
// credential or Application Default Credentials availability without leaking
// secret contents.
func DoctorChecks(cfg models.Config, orchPath string) []agentrt.CheckResult {
	const (
		nameCfg  = "adk runtime"
		nameAuth = "adk auth"
	)
	fixCfg := "fix runtime.adk in " + orchPath
	if err := cfg.Validate(); err != nil {
		return []agentrt.CheckResult{{
			Name:   nameCfg,
			Status: agentrt.CheckFail,
			Detail: err.Error(),
			Fix:    fixCfg,
		}}
	}
	detail := cfg.Provider
	if cfg.Provider == models.ProviderVertex {
		detail = fmt.Sprintf("%s (%s/%s)", cfg.Provider, strings.TrimSpace(cfg.Project), strings.TrimSpace(cfg.Location))
	}
	results := []agentrt.CheckResult{{
		Name:   nameCfg,
		Status: agentrt.CheckOK,
		Detail: detail,
	}}

	source, err := cfg.CheckAuth()
	if err != nil {
		fix := "set runtime.adk.api_key_file (mode 0400 or 0600) or export GEMINI_API_KEY"
		if cfg.Provider == models.ProviderVertex {
			fix = "run gcloud auth application-default login, configure Workload Identity / ADC, or set runtime.adk.credentials_file (mode 0400 or 0600)"
		}
		return append(results, agentrt.CheckResult{
			Name:   nameAuth,
			Status: agentrt.CheckFail,
			Detail: err.Error(),
			Fix:    fix,
		})
	}
	return append(results, agentrt.CheckResult{
		Name:   nameAuth,
		Status: agentrt.CheckOK,
		Detail: fmt.Sprintf("%s via %s", cfg.Provider, source),
	})
}
