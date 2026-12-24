package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/page"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

func verifierProviderLabel(name string) string {
	switch name {
	case uiverify.ProviderMaestro:
		return "Maestro (iOS / Android)"
	case uiverify.ProviderPlaywright:
		return "Playwright (Web)"
	default:
		return name
	}
}

func verifierPageState(cfg uiverify.GlobalConfig) page.VerifierState {
	maestroCfg := cfg.ProviderConfigFor(uiverify.ProviderMaestro)
	providers := make(map[string]page.VerifierProviderState, len(uiverify.ConfigurableProviders))
	for _, name := range uiverify.ConfigurableProviders {
		spec, ok := uiverify.LookupProviderSpec(name)
		if !ok {
			continue
		}
		pc := cfg.ProviderConfigFor(name)
		ps := page.VerifierProviderState{
			Name:              spec.Name,
			Label:             verifierProviderLabel(spec.Name),
			MCPServer:         pc.MCPServer,
			DefaultMCPServer:  spec.DefaultMCPServer,
			DefaultTools:      slices.Clone(spec.DefaultTools),
			UsingDefaultTools: len(pc.AllowedTools) == 0,
		}
		if len(pc.AllowedTools) > 0 {
			ps.AllowedTools = strings.Join(pc.AllowedTools, "\n")
		}
		providers[name] = ps
	}
	st := page.VerifierState{
		MCPServer:           maestroCfg.MCPServer,
		DefaultMCPServer:    uiverify.DefaultMCPServer,
		DefaultTools:        slices.Clone(uiverify.DefaultMaestroTools),
		UsingDefaultTools:   len(maestroCfg.AllowedTools) == 0,
		Providers:           providers,
		RecordVideo:         cfg.EffectiveRecordVideo(),
		DefaultMode:         cfg.EffectiveDefaultMode(),
		DefaultMaxVideoMB:   uiverify.DefaultMaxVideoBytes >> 20,
		DefaultMaxShotMB:    uiverify.DefaultMaxScreenshotSize >> 20,
		DefaultMaxShots:     uiverify.DefaultMaxScreenshots,
		DefaultTimeoutLabel: uiverify.DefaultTimeout.String(),
	}
	if len(maestroCfg.AllowedTools) > 0 {
		st.AllowedTools = strings.Join(maestroCfg.AllowedTools, "\n")
	}
	if cfg.Limits.MaxVideoBytes > 0 {
		st.MaxVideoMB = strconv.FormatInt(cfg.Limits.MaxVideoBytes>>20, 10)
	}
	if cfg.Limits.MaxScreenshotBytes > 0 {
		st.MaxScreenshotMB = strconv.FormatInt(cfg.Limits.MaxScreenshotBytes>>20, 10)
	}
	if cfg.Limits.MaxScreenshots > 0 {
		st.MaxScreenshots = strconv.Itoa(cfg.Limits.MaxScreenshots)
	}
	if cfg.Limits.DefaultTimeout != "" {
		st.DefaultTimeout = cfg.Limits.DefaultTimeout
	}
	return st
}

func fillRepoUIVerifyState(r *page.RepoState, g githubRepo) {
	if g.UIVerify == nil {
		r.UIVerify = page.RepoUIVerifyState{RecordVideo: "inherit"}
		return
	}
	uv := g.UIVerify
	rec := "inherit"
	if uv.RecordVideo != nil {
		if *uv.RecordVideo {
			rec = "true"
		} else {
			rec = "false"
		}
	}
	var fixes string
	if uv.MaxVerifyFixes != nil {
		fixes = strconv.Itoa(*uv.MaxVerifyFixes)
	}
	var timeoutStr string
	if uv.Timeout > 0 {
		timeoutStr = time.Duration(uv.Timeout).String()
	}
	r.UIVerify = page.RepoUIVerifyState{
		Enabled:          uv.Enabled(),
		Provider:         uv.Provider,
		Platform:         uv.Platform,
		Mode:             uv.Mode,
		AppID:            uv.AppID,
		URL:              uv.URL,
		AllowedOrigins:   strings.Join(uv.AllowedOrigins, "\n"),
		Viewport:         uv.Viewport,
		Device:           uv.Device,
		MCPServer:        uv.MCPServer,
		Build:            formatCommandLines(uv.Build),
		Install:          formatCommandLines(uv.Install),
		Start:            formatCommandLines(uv.Start),
		ReadyCheck:       formatCommandLines(uv.ReadyCheck),
		Teardown:         formatCommandLines(uv.Teardown),
		RecordVideo:      rec,
		StrictDeviations: uv.StrictDeviations,
		ReproduceBugs:    uv.ReproduceBugs,
		MaxVerifyFixes:   fixes,
		Timeout:          timeoutStr,
		Model:            uv.Model,
	}
}

func needsCommandQuote(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || r == '"' || r == '\'' || r == '\\'
}

func formatCommandArg(arg string) string {
	if arg == "" || strings.ContainsFunc(arg, needsCommandQuote) {
		return strconv.Quote(arg)
	}
	return arg
}

func formatCommandLines(cmds []repoconfig.Command) string {
	lines := make([]string, 0, len(cmds))
	for _, c := range cmds {
		if len(c) == 0 {
			continue
		}
		parts := make([]string, len(c))
		for i, arg := range c {
			parts[i] = formatCommandArg(arg)
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return strings.Join(lines, "\n")
}

func parseCommandLine(line string) (repoconfig.Command, error) {
	var args repoconfig.Command
	for i := 0; i < len(line); {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= len(line) {
			break
		}
		var tok strings.Builder
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			switch line[i] {
			case '"':
				end := i + 1
				for end < len(line) {
					if line[end] == '\\' {
						end += 2
						continue
					}
					if line[end] == '"' {
						break
					}
					end++
				}
				if end >= len(line) || line[end] != '"' {
					return nil, fmt.Errorf("unterminated double quote in command %q", line)
				}
				unq, err := strconv.Unquote(line[i : end+1])
				if err != nil {
					return nil, fmt.Errorf("invalid quoted argument in command %q: %w", line, err)
				}
				tok.WriteString(unq)
				i = end + 1
			case '\'':
				end := i + 1
				for end < len(line) && line[end] != '\'' {
					end++
				}
				if end >= len(line) {
					return nil, fmt.Errorf("unterminated single quote in command %q", line)
				}
				tok.WriteString(line[i+1 : end])
				i = end + 1
			case '\\':
				if i+1 >= len(line) {
					return nil, fmt.Errorf("dangling backslash in command %q", line)
				}
				tok.WriteByte(line[i+1])
				i += 2
			default:
				tok.WriteByte(line[i])
				i++
			}
		}
		args = append(args, tok.String())
	}
	return args, nil
}

func parseCommandLines(field, raw string) ([]repoconfig.Command, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var out []repoconfig.Command
	for _, line := range strings.Split(raw, "\n") {
		fields, err := parseCommandLine(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", field, err)
		}
		if len(fields) > 0 {
			out = append(out, fields)
		}
	}
	return out, nil
}

func parseToolList(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' }) {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Verifier updates top-level UI verifier and multi-provider MCP driver settings
// in orchestrator.json, matching agy-orchestrator verifier set.
func (s *setup) Verifier(f page.VerifierForm) (string, error) {
	var updated uiverify.GlobalConfig
	err := s.e.editConfig(func(m map[string]json.RawMessage) error {
		// Preserve existing per-provider and Maestro settings not overwritten by
		// this submission (for example, submitting only Playwright or legacy
		// flat Maestro fields).
		if raw, ok := m["verifier"]; ok && string(raw) != "null" {
			var existing uiverify.GlobalConfig
			if err := json.Unmarshal(raw, &existing); err != nil {
				return fmt.Errorf("verifier: invalid existing verifier configuration")
			}
			cp := existing.Clone()
			updated.MCPServer = cp.MCPServer
			updated.AllowedTools = cp.AllowedTools
			updated.Providers = cp.Providers
		}
		if len(f.Providers) > 0 {
			if updated.Providers == nil {
				updated.Providers = make(map[string]uiverify.ProviderConfig, len(f.Providers))
			}
			for _, rawName := range slices.Sorted(maps.Keys(f.Providers)) {
				pf := f.Providers[rawName]
				name := strings.ToLower(strings.TrimSpace(rawName))
				if _, ok := uiverify.LookupProviderSpec(name); !ok {
					return fmt.Errorf("unknown verifier provider (want one of %v)", uiverify.ConfigurableProviders)
				}
				pc := uiverify.ProviderConfig{
					MCPServer: strings.TrimSpace(pf.MCPServer),
				}
				if !pf.DefaultTools {
					pc.AllowedTools = parseToolList(pf.AllowedTools)
				}
				if name == uiverify.ProviderMaestro {
					// Keep top-level legacy Maestro fields in sync for CLI parity.
					updated.MCPServer = pc.MCPServer
					updated.AllowedTools = slices.Clone(pc.AllowedTools)
					delete(updated.Providers, uiverify.ProviderMaestro)
				} else if pc.MCPServer == "" && len(pc.AllowedTools) == 0 {
					delete(updated.Providers, name)
				} else {
					updated.Providers[name] = pc
				}
			}
			if len(updated.Providers) == 0 {
				updated.Providers = nil
			}
		} else {
			updated.MCPServer = strings.TrimSpace(f.MCPServer)
			updated.AllowedTools = nil
			if !f.DefaultTools {
				updated.AllowedTools = parseToolList(f.AllowedTools)
			}
			if updated.Providers != nil {
				delete(updated.Providers, uiverify.ProviderMaestro)
				if len(updated.Providers) == 0 {
					updated.Providers = nil
				}
			}
		}
		rec := f.RecordVideo
		updated.RecordVideo = &rec
		updated.DefaultMode = strings.TrimSpace(f.DefaultMode)
		if v := strings.TrimSpace(f.MaxVideoMB); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 || n > 256 {
				return fmt.Errorf("max-video-mb must be an integer between 1 and 256")
			}
			updated.Limits.MaxVideoBytes = n << 20
		}
		if v := strings.TrimSpace(f.MaxScreenshotMB); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 || n > 32 {
				return fmt.Errorf("max-screenshot-mb must be an integer between 1 and 32")
			}
			updated.Limits.MaxScreenshotBytes = n << 20
		}
		if v := strings.TrimSpace(f.MaxScreenshots); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 100 {
				return fmt.Errorf("max-screenshots must be an integer between 1 and 100")
			}
			updated.Limits.MaxScreenshots = n
		}
		if v := strings.TrimSpace(f.DefaultTimeout); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("default timeout must be a valid Go duration")
			}
			updated.Limits.DefaultTimeout = d.String()
		}
		if err := updated.Validate(); err != nil {
			return err
		}
		b, err := json.Marshal(updated)
		m["verifier"] = b
		return err
	}, nil)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Saved verifier settings (mcp_server=%s, default_mode=%s, record_video=%t).",
		updated.EffectiveMCPServer(), updated.EffectiveDefaultMode(), updated.EffectiveRecordVideo()), nil
}

// RepoVerify updates or disables a repository's ui_verify settings in
// orchestrator.json, matching agy-orchestrator repo verify.
func (s *setup) RepoVerify(f page.RepoUIVerifyForm) (string, error) {
	repo := strings.TrimSpace(f.Repo)
	if repo == "" {
		return "", fmt.Errorf("repository name is required")
	}
	if !repoconfig.ValidName(repo) {
		return "", fmt.Errorf("%q can't name a repo", repo)
	}
	err := s.e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		var cur githubRepo
		if i >= 0 {
			cur = list[i]
		} else {
			cur = githubRepo{Repo: repo, Off: true}
		}
		if f.Off || strings.TrimSpace(f.Provider) == "" || strings.TrimSpace(f.Provider) == uiverify.ProviderOff {
			cur.UIVerify = nil
		} else {
			buildCmds, err := parseCommandLines("build", f.Build)
			if err != nil {
				return nil, false, err
			}
			installCmds, err := parseCommandLines("install", f.Install)
			if err != nil {
				return nil, false, err
			}
			startCmds, err := parseCommandLines("start", f.Start)
			if err != nil {
				return nil, false, err
			}
			readyCmds, err := parseCommandLines("ready_check", f.ReadyCheck)
			if err != nil {
				return nil, false, err
			}
			teardownCmds, err := parseCommandLines("teardown", f.Teardown)
			if err != nil {
				return nil, false, err
			}
			var prevAllowRunScript bool
			var prevUIPaths []string
			if cur.UIVerify != nil {
				prevAllowRunScript = cur.UIVerify.AllowRunScript
				prevUIPaths = slices.Clone(cur.UIVerify.UIPaths)
			}
			uv := &repoconfig.UIVerifyConfig{
				Provider:         strings.TrimSpace(f.Provider),
				Platform:         strings.TrimSpace(f.Platform),
				Mode:             strings.TrimSpace(f.Mode),
				AppID:            strings.TrimSpace(f.AppID),
				URL:              strings.TrimSpace(f.URL),
				AllowedOrigins:   parseToolList(f.AllowedOrigins),
				Viewport:         strings.TrimSpace(f.Viewport),
				Device:           strings.TrimSpace(f.Device),
				MCPServer:        strings.TrimSpace(f.MCPServer),
				Build:            buildCmds,
				Install:          installCmds,
				Start:            startCmds,
				ReadyCheck:       readyCmds,
				Teardown:         teardownCmds,
				UIPaths:          prevUIPaths,
				AllowRunScript:   prevAllowRunScript,
				StrictDeviations: f.StrictDeviations,
				ReproduceBugs:    f.ReproduceBugs,
				Model:            strings.TrimSpace(f.Model),
			}
			switch strings.TrimSpace(f.RecordVideo) {
			case "true":
				v := true
				uv.RecordVideo = &v
			case "false":
				v := false
				uv.RecordVideo = &v
			case "", "inherit":
			default:
				return nil, false, fmt.Errorf("invalid record_video setting (want inherit, true, or false)")
			}
			if raw := strings.TrimSpace(f.MaxVerifyFixes); raw != "" {
				n, err := strconv.Atoi(raw)
				if err != nil {
					return nil, false, fmt.Errorf("max verify fixes must be an integer")
				}
				uv.MaxVerifyFixes = &n
			}
			if raw := strings.TrimSpace(f.Timeout); raw != "" {
				d, err := time.ParseDuration(raw)
				if err != nil {
					return nil, false, fmt.Errorf("timeout must be a valid Go duration")
				}
				uv.Timeout = repoconfig.Duration(d)
			}
			if err := uv.Validate(); err != nil {
				return nil, false, err
			}
			cur.UIVerify = uv
		}
		if i >= 0 {
			list[i] = cur
		} else {
			list = append(list, cur)
		}
		return list, true, nil
	})
	if err != nil {
		return "", err
	}
	if f.Off || strings.TrimSpace(f.Provider) == "" || strings.TrimSpace(f.Provider) == uiverify.ProviderOff {
		return "Disabled UI verification for " + repo + ".", nil
	}
	return "Saved UI verification settings for " + repo + ".", nil
}
