package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	verifierUsage   = "usage: agy-orchestrator verifier status [--provider maestro|playwright] | verifier set [--provider maestro|playwright] [--mcp-server NAME] [--tool TOOL]... [--default-tools] [--record-video=true|false] [--default-mode gate|advisory|off] [--max-video-mb N] [--max-screenshot-mb N] [--max-screenshots N] [--timeout DURATION]"
	repoVerifyUsage = "usage: agy-orchestrator repo verify NAME [--off] [--provider maestro|playwright|off] [--mode gate|advisory|off] [--platform ios|android|web] [--app-id ID] [--url URL] [--allowed-origin ORIGIN]... [--viewport WxH] [--device NAME] [--mcp-server NAME] [--build CMD]... [--install CMD]... [--start CMD]... [--ready-check CMD]... [--teardown CMD]... [--record-video=true|false] [--strict-deviations=true|false] [--reproduce-bugs=true|false] [--max-verify-fixes N] [--timeout DURATION] [--model MODEL]"
)

func verifierCmd(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New(verifierUsage)
	}
	switch args[0] {
	case "status":
		return verifierStatusCmd(args[1:])
	case "set":
		return verifierSetCmd(args[1:])
	}
	return 1, fmt.Errorf("%q isn't a verifier command; %s", args[0], verifierUsage)
}

func verifierStatusCmd(args []string) (int, error) {
	fs, e := newFlags("verifier status")
	provider := fs.String("provider", "", "show settings for a single provider (maestro|playwright)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(verifierUsage)
	}
	prov := strings.ToLower(strings.TrimSpace(*provider))
	if prov != "" {
		if _, ok := uiverify.LookupProviderSpec(prov); !ok {
			return 1, errors.New("unknown verifier provider (want maestro or playwright)")
		}
	}
	cfg, err := e.loadGlobalVerifier()
	if err != nil {
		return 1, err
	}
	maxVideo, maxShot, maxShots, timeout := cfg.Limits.EffectiveLimits()
	if prov != "" {
		fmt.Printf("Provider: %s\n", printable(prov))
		fmt.Printf("MCP server: %s\n", printable(cfg.EffectiveMCPServerFor(prov)))
		fmt.Printf("Allowed tools: %s\n", printable(strings.Join(cfg.EffectiveToolsFor(prov, ""), ", ")))
	} else {
		fmt.Printf("MCP server: %s\n", printable(cfg.EffectiveMCPServer()))
		fmt.Printf("Allowed tools: %s\n", printable(strings.Join(cfg.EffectiveTools(""), ", ")))
		fmt.Printf("Playwright MCP server: %s\n", printable(cfg.EffectiveMCPServerFor(uiverify.ProviderPlaywright)))
		fmt.Printf("Playwright allowed tools: %s\n", printable(strings.Join(cfg.EffectiveToolsFor(uiverify.ProviderPlaywright, ""), ", ")))
	}
	fmt.Printf("Default mode: %s\n", printable(cfg.EffectiveDefaultMode()))
	fmt.Printf("Record video: %t\n", cfg.EffectiveRecordVideo())
	fmt.Printf("Limits: max_video=%d MiB, max_screenshot=%d MiB, max_screenshots=%d, timeout=%s\n",
		maxVideo>>20, maxShot>>20, maxShots, timeout)
	return 0, nil
}

func verifierSetCmd(args []string) (int, error) {
	fs, e := newFlags("verifier set")
	provider := fs.String("provider", "", "target provider to configure (maestro|playwright; default maestro)")
	mcpServer := fs.String("mcp-server", "", "registered agy MCP server name for the selected provider")
	var tools wordList
	fs.Var(&tools, "tool", "allowlisted MCP tool name (bare tool or SERVER/TOOL); once per tool, replacing defaults")
	defaultTools := fs.Bool("default-tools", false, "reset allowed_tools back to the selected provider's built-in safe tools")
	recordVideo := fs.Bool("record-video", false, "record video on every attempt (when unset, records automatically on retries only)")
	defaultMode := fs.String("default-mode", "", "default verification mode when a repo enables ui_verify (gate|advisory|off)")
	maxVideoMB := fs.Int64("max-video-mb", 0, "maximum retained video size in MiB (1..256)")
	maxShotMB := fs.Int64("max-screenshot-mb", 0, "maximum retained screenshot size in MiB (1..32)")
	maxShots := fs.Int("max-screenshots", 0, "maximum retained screenshots per verification pass (1..100)")
	timeout := fs.Duration("timeout", 0, "default verification session timeout (1m..45m)")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if fs.NArg() > 0 {
		return 1, errors.New(verifierUsage)
	}
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if len(set) == 0 || (len(set) == 1 && set["provider"]) {
		return 1, errors.New("give a setting to change; " + verifierUsage)
	}
	if set["tool"] && *defaultTools {
		return 1, errors.New("--tool and --default-tools together say two things; give one")
	}
	targetProv := strings.ToLower(strings.TrimSpace(*provider))
	if targetProv != "" {
		if _, ok := uiverify.LookupProviderSpec(targetProv); !ok {
			return 1, errors.New("unknown verifier provider (want maestro or playwright)")
		}
	}
	var updated uiverify.GlobalConfig
	err := e.editConfig(func(m map[string]json.RawMessage) error {
		if raw, ok := m["verifier"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &updated); err != nil {
				return fmt.Errorf("verifier: %w", err)
			}
		}
		if targetProv != "" && targetProv != uiverify.ProviderMaestro {
			if updated.Providers == nil {
				updated.Providers = map[string]uiverify.ProviderConfig{}
			}
			pc := updated.Providers[targetProv]
			if set["mcp-server"] {
				pc.MCPServer = strings.TrimSpace(*mcpServer)
			}
			if set["tool"] {
				pc.AllowedTools = slices.Clone(tools)
			}
			if *defaultTools {
				pc.AllowedTools = nil
			}
			if pc.MCPServer == "" && len(pc.AllowedTools) == 0 {
				delete(updated.Providers, targetProv)
				if len(updated.Providers) == 0 {
					updated.Providers = nil
				}
			} else {
				updated.Providers[targetProv] = pc
			}
		} else {
			if set["mcp-server"] {
				updated.MCPServer = strings.TrimSpace(*mcpServer)
			}
			if set["tool"] {
				updated.AllowedTools = slices.Clone(tools)
			}
			if *defaultTools {
				updated.AllowedTools = nil
			}
			if updated.Providers != nil {
				if pc, exists := updated.Providers[uiverify.ProviderMaestro]; exists {
					if set["mcp-server"] {
						pc.MCPServer = strings.TrimSpace(*mcpServer)
					}
					if set["tool"] {
						pc.AllowedTools = slices.Clone(tools)
					}
					if *defaultTools {
						pc.AllowedTools = nil
					}
					updated.Providers[uiverify.ProviderMaestro] = pc
				}
			}
		}
		if set["record-video"] {
			v := *recordVideo
			updated.RecordVideo = &v
		}
		if set["default-mode"] {
			updated.DefaultMode = strings.TrimSpace(*defaultMode)
		}
		if set["max-video-mb"] {
			if *maxVideoMB < 1 || *maxVideoMB > 256 {
				return fmt.Errorf("max-video-mb %d must be between 1 and 256", *maxVideoMB)
			}
			updated.Limits.MaxVideoBytes = *maxVideoMB << 20
		}
		if set["max-screenshot-mb"] {
			if *maxShotMB < 1 || *maxShotMB > 32 {
				return fmt.Errorf("max-screenshot-mb %d must be between 1 and 32", *maxShotMB)
			}
			updated.Limits.MaxScreenshotBytes = *maxShotMB << 20
		}
		if set["max-screenshots"] {
			if *maxShots < 1 || *maxShots > 100 {
				return fmt.Errorf("max-screenshots %d must be between 1 and 100", *maxShots)
			}
			updated.Limits.MaxScreenshots = *maxShots
		}
		if set["timeout"] {
			updated.Limits.DefaultTimeout = timeout.String()
		}
		if err := updated.Validate(); err != nil {
			return err
		}
		b, err := json.Marshal(updated)
		m["verifier"] = b
		return err
	}, nil)
	if err != nil {
		return 1, err
	}
	effProv := targetProv
	if effProv == "" {
		effProv = uiverify.ProviderMaestro
	}
	fmt.Printf("Saved verifier settings (provider=%s, mcp_server=%s, default_mode=%s, record_video=%t).\n",
		printable(effProv), printable(updated.EffectiveMCPServerFor(effProv)), printable(updated.EffectiveDefaultMode()), updated.EffectiveRecordVideo())
	return 0, nil
}

func (e *env) loadGlobalVerifier() (uiverify.GlobalConfig, error) {
	c, err := loadConfig(e.orchPath)
	if errors.Is(err, os.ErrNotExist) {
		return uiverify.GlobalConfig{}, nil
	}
	if err != nil {
		return uiverify.GlobalConfig{}, err
	}
	return c.verifierConfig(), nil
}

func repoVerifyCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("repo verify")
	off := fs.Bool("off", false, "disable and clear ui_verify for this repository")
	provider := fs.String("provider", "", "UI verification provider (maestro|playwright|off)")
	mode := fs.String("mode", "", "verification mode (gate|advisory|off)")
	platform := fs.String("platform", "", "target platform (ios|android|web)")
	appID := fs.String("app-id", "", "iOS bundle identifier or Android package name")
	targetURL := fs.String("url", "", "target web URL (required for platform web; supports $AGY_TARGET_PORT or :0)")
	var allowedOrigins wordList
	fs.Var(&allowedOrigins, "allowed-origin", "extra allowed web origin (e.g. http://127.0.0.1:4000); once per origin, replacing previous")
	viewport := fs.String("viewport", "", "web browser viewport WxH (e.g. 1440x900)")
	device := fs.String("device", "", "optional simulator/emulator name or UDID")
	mcpServer := fs.String("mcp-server", "", "optional per-repo MCP server override")
	var buildCmds, installCmds, startCmds, readyCmds, teardownCmds commandList
	fs.Var(&buildCmds, "build", "target build command (argv split on spaces); once per command, replacing previous")
	fs.Var(&installCmds, "install", "target install command (argv split on spaces); once per command, replacing previous")
	fs.Var(&startCmds, "start", "target start command (argv split on spaces); once per command, replacing previous")
	fs.Var(&readyCmds, "ready-check", "target readiness command (argv split on spaces); once per command, replacing previous")
	fs.Var(&teardownCmds, "teardown", "target teardown command (argv split on spaces); once per command, replacing previous")
	recordVideo := fs.Bool("record-video", false, "override video recording for this repository")
	strictDev := fs.Bool("strict-deviations", false, "hold PR as draft whenever a verification criterion passes with deviation")
	reproBugs := fs.Bool("reproduce-bugs", false, "run pre-planning bug reproduction on clean base_branch for bugfix tickets (default false)")
	maxFixes := fs.Int("max-verify-fixes", repoconfig.DefaultVerifyFixes, fmt.Sprintf("fix rounds triggered by failed UI verification (%d..%d; default %d)", repoconfig.MinVerifyFixes, repoconfig.MaxVerifyFixes, repoconfig.DefaultVerifyFixes))
	timeout := fs.Duration("timeout", 0, "per-repo verification session timeout (1m..45m)")
	model := fs.String("model", "", "optional verifier model override for this repository")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	if pos = append(pos, fs.Args()...); len(pos) != 1 {
		return 1, errors.New(repoVerifyUsage)
	}
	repo := pos[0]
	if !repoconfig.ValidName(repo) {
		return 1, fmt.Errorf("%q can't name a repo", repo)
	}
	set := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	if len(set) == 0 {
		return e.printRepoVerify(repo)
	}
	if *off && len(set) > 1 {
		return 1, errors.New("--off cannot be combined with other ui_verify flags")
	}
	var saved *repoconfig.UIVerifyConfig
	err := e.editGitHubRepos(func(list []githubRepo) ([]githubRepo, bool, error) {
		i := slices.IndexFunc(list, func(g githubRepo) bool { return g.Repo == repo })
		if i < 0 {
			return nil, false, fmt.Errorf("no repo %s in %s; run agy-orchestrator repo sync or repo set first", repo, e.orchPath)
		}
		if *off {
			list[i].UIVerify = nil
			return list, true, nil
		}
		uv := list[i].UIVerify.Clone()
		if uv == nil {
			uv = &repoconfig.UIVerifyConfig{}
		}
		if set["provider"] {
			uv.Provider = strings.TrimSpace(*provider)
		}
		if set["mode"] {
			uv.Mode = strings.TrimSpace(*mode)
		}
		if set["platform"] {
			uv.Platform = strings.TrimSpace(*platform)
		}
		if set["app-id"] {
			uv.AppID = strings.TrimSpace(*appID)
		}
		if set["url"] {
			uv.URL = strings.TrimSpace(*targetURL)
		}
		if set["allowed-origin"] {
			uv.AllowedOrigins = slices.Clone(allowedOrigins)
		}
		if set["viewport"] {
			uv.Viewport = strings.TrimSpace(*viewport)
		}
		if set["device"] {
			uv.Device = strings.TrimSpace(*device)
		}
		if set["mcp-server"] {
			uv.MCPServer = strings.TrimSpace(*mcpServer)
		}
		if set["build"] {
			uv.Build = slices.Clone(buildCmds)
		}
		if set["install"] {
			uv.Install = slices.Clone(installCmds)
		}
		if set["start"] {
			uv.Start = slices.Clone(startCmds)
		}
		if set["ready-check"] {
			uv.ReadyCheck = slices.Clone(readyCmds)
		}
		if set["teardown"] {
			uv.Teardown = slices.Clone(teardownCmds)
		}
		if set["record-video"] {
			v := *recordVideo
			uv.RecordVideo = &v
		}
		if set["strict-deviations"] {
			uv.StrictDeviations = *strictDev
		}
		if set["reproduce-bugs"] {
			uv.ReproduceBugs = *reproBugs
		}
		if set["max-verify-fixes"] {
			v := *maxFixes
			uv.MaxVerifyFixes = &v
		}
		if set["timeout"] {
			if *timeout == 0 {
				uv.Timeout = 0
			} else {
				uv.Timeout = repoconfig.Duration(*timeout)
			}
		}
		if set["model"] {
			uv.Model = strings.TrimSpace(*model)
		}
		if err := uv.Validate(); err != nil {
			return nil, false, err
		}
		list[i].UIVerify = uv
		saved = uv.Clone()
		return list, true, nil
	})
	if err != nil {
		return 1, err
	}
	if saved == nil {
		fmt.Printf("Cleared UI verification for %s.\n", printable(repo))
		return 0, nil
	}
	fmt.Printf("Saved UI verification for %s (provider=%s, platform=%s, mode=%s, max_verify_fixes=%d).\n",
		printable(repo), printable(saved.Provider), printable(saved.Platform), printable(saved.EffectiveMode("")), saved.VerifyFixes())
	return 0, nil
}

func (e *env) printRepoVerify(repo string) (int, error) {
	ov, ok := e.findGitHubRepo(repo)
	if !ok {
		return 1, fmt.Errorf("no repo %s in %s", repo, e.orchPath)
	}
	if ov.UIVerify == nil {
		fmt.Printf("%s: UI verification is off.\n", printable(repo))
		return 0, nil
	}
	uv := ov.UIVerify
	fmt.Printf("%s: provider=%s platform=%s mode=%s max_verify_fixes=%d strict_deviations=%t reproduce_bugs=%t\n",
		printable(repo), printable(uv.Provider), printable(uv.Platform), printable(uv.EffectiveMode("")), uv.VerifyFixes(), uv.StrictDeviations, uv.ReproduceBugs)
	if uv.AppID != "" {
		fmt.Printf("  app_id: %s\n", printable(uv.AppID))
	}
	if uv.URL != "" {
		fmt.Printf("  url: %s\n", printable(uv.URL))
	}
	if len(uv.AllowedOrigins) > 0 {
		fmt.Printf("  allowed_origins: %s\n", printable(strings.Join(uv.AllowedOrigins, ", ")))
	}
	if uv.Viewport != "" {
		fmt.Printf("  viewport: %s\n", printable(uv.Viewport))
	}
	if uv.Device != "" {
		fmt.Printf("  device: %s\n", printable(uv.Device))
	}
	if uv.Model != "" {
		fmt.Printf("  model: %s\n", printable(uv.Model))
	}
	if uv.Timeout > 0 {
		fmt.Printf("  timeout: %s\n", time.Duration(uv.Timeout))
	}
	return 0, nil
}
