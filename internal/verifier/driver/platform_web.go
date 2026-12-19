package driver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

var (
	reservedWebPortsMu sync.Mutex
	reservedWebPorts   = map[int]bool{}
)

type webPlatform struct{}

var (
	_ Platform                = webPlatform{}
	_ BackgroundStartPlatform = webPlatform{}
)

func (webPlatform) Name() string {
	return uiverify.PlatformWeb
}

func (webPlatform) NeedsDeviceLock() bool {
	return false
}

func (webPlatform) StartsInBackground() bool {
	return true
}

func (webPlatform) Acquire(_ context.Context, cfg SessionConfig) (DeviceInfo, RunningProc, error) {
	resolved, allocatedPort, err := resolveWebTargetURL(cfg.URL)
	if err != nil {
		return DeviceInfo{}, nil, err
	}
	releaseOnErr := func() {
		if allocatedPort > 0 {
			releaseLoopbackPort(allocatedPort)
		}
	}
	if _, err := uiverify.EffectiveAllowedOrigins(resolved, cfg.AllowedOrigins); err != nil {
		releaseOnErr()
		return DeviceInfo{}, nil, fmt.Errorf("web allowed origins: %w", err)
	}
	if strings.TrimSpace(cfg.Viewport) != "" {
		if _, _, ok := uiverify.ValidViewport(cfg.Viewport); !ok {
			releaseOnErr()
			return DeviceInfo{}, nil, errors.New("invalid web viewport")
		}
	}
	u, err := url.Parse(resolved)
	if err != nil {
		releaseOnErr()
		return DeviceInfo{}, nil, fmt.Errorf("parse resolved web target url: %w", err)
	}
	return DeviceInfo{
		Platform:        uiverify.PlatformWeb,
		ID:              resolved,
		Name:            u.Host,
		BootedByHarness: allocatedPort > 0,
	}, nil, nil
}

func (webPlatform) Shutdown(_ context.Context, _ SessionConfig, dev DeviceInfo, _ RunningProc) error {
	if dev.Platform == uiverify.PlatformWeb && dev.ID != "" {
		if port, err := strconv.Atoi(extractURLPort(dev.ID)); err == nil && port > 0 {
			releaseLoopbackPort(port)
		}
	}
	return nil
}

func (webPlatform) CaptureScreenshot(_ context.Context, _ SessionConfig, _ DeviceInfo, _, _ string) error {
	return ErrUnsupported
}

func (webPlatform) StartRecording(_ context.Context, _ SessionConfig, _ DeviceInfo, _, _ string) (Recording, error) {
	return nil, ErrUnsupported
}

// resolveWebTargetURL validates cfgURL for a web verification session and
// allocates an ephemeral loopback TCP port when cfgURL uses $AGY_TARGET_PORT,
// ${AGY_TARGET_PORT}, or port 0 on a loopback host.
func resolveWebTargetURL(rawURL string) (string, int, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", 0, errors.New("web platform requires a target URL")
	}

	resolved := rawURL
	wantsEphemeral := false
	if hasPortPlaceholderToken(resolved) {
		var err error
		resolved, err = replaceWholePortPlaceholder(resolved, "0")
		if err != nil {
			return "", 0, err
		}
		wantsEphemeral = true
	}

	u, err := url.Parse(resolved)
	if err != nil {
		return "", 0, errors.New("invalid web target URL")
	}
	if port := u.Port(); port != "" {
		if p, perr := strconv.ParseUint(port, 10, 16); perr == nil && p == 0 {
			wantsEphemeral = true
		}
	}
	allocated := 0
	if wantsEphemeral {
		if !uiverify.IsLoopbackHost(u.Hostname()) {
			return "", 0, errors.New("ephemeral port is only allowed on loopback hosts")
		}
		port, err := allocateLoopbackPort()
		if err != nil {
			return "", 0, fmt.Errorf("allocate ephemeral web port: %w", err)
		}
		allocated = port
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(port))
		resolved = u.String()
	}

	if _, err := uiverify.OriginFromURL(resolved); err != nil {
		if allocated > 0 {
			releaseLoopbackPort(allocated)
		}
		return "", 0, fmt.Errorf("invalid web target URL: %w", err)
	}
	return resolved, allocated, nil
}

func hasPortPlaceholderToken(s string) bool {
	return strings.Contains(s, "$AGY_TARGET_PORT") || strings.Contains(s, "${AGY_TARGET_PORT}")
}

func replaceWholePortPlaceholder(raw, replacement string) (string, error) {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return "", errors.New("invalid web target URL")
	}
	authority := rest
	suffix := ""
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
		suffix = rest[idx:]
	}
	var host, port string
	if strings.HasPrefix(authority, "[") {
		end := strings.Index(authority, "]")
		if end < 0 || end+1 >= len(authority) || authority[end+1] != ':' {
			return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
		}
		host = authority[:end+1]
		port = authority[end+2:]
	} else {
		colon := strings.LastIndex(authority, ":")
		if colon <= 0 {
			return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
		}
		host = authority[:colon]
		port = authority[colon+1:]
	}
	if port != "$AGY_TARGET_PORT" && port != "${AGY_TARGET_PORT}" {
		return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
	}
	if hasPortPlaceholderToken(host) || hasPortPlaceholderToken(suffix) {
		return "", errors.New("AGY_TARGET_PORT placeholder must occupy the entire URL port")
	}
	return scheme + "://" + host + ":" + replacement + suffix, nil
}

func allocateLoopbackPort() (int, error) {
	for range 32 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return 0, err
		}
		addr, ok := ln.Addr().(*net.TCPAddr)
		_ = ln.Close()
		if !ok || addr.Port <= 0 {
			return 0, errors.New("failed to determine allocated loopback port")
		}
		reservedWebPortsMu.Lock()
		if !reservedWebPorts[addr.Port] {
			reservedWebPorts[addr.Port] = true
			reservedWebPortsMu.Unlock()
			return addr.Port, nil
		}
		reservedWebPortsMu.Unlock()
	}
	return 0, errors.New("failed to allocate an unreserved loopback port")
}

func releaseLoopbackPort(port int) {
	if port <= 0 {
		return
	}
	reservedWebPortsMu.Lock()
	delete(reservedWebPorts, port)
	reservedWebPortsMu.Unlock()
}

func resolvedTargetURL(dev DeviceInfo, targetURL string) string {
	targetURL = strings.TrimSpace(targetURL)
	if dev.Platform == uiverify.PlatformWeb && strings.TrimSpace(dev.ID) != "" {
		if targetURL == "" || hasEphemeralPortPlaceholder(targetURL) {
			return strings.TrimSpace(dev.ID)
		}
	}
	return targetURL
}

func hasEphemeralPortPlaceholder(rawURL string) bool {
	if hasPortPlaceholderToken(rawURL) {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Port() == "" {
		return false
	}
	p, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && p == 0
}

func extractURLPort(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	if port := u.Port(); port != "" {
		return port
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}
