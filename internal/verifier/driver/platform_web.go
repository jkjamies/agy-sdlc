package driver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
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
	resolved, err := resolveWebTargetURL(cfg.URL)
	if err != nil {
		return DeviceInfo{}, nil, err
	}
	if _, err := uiverify.EffectiveAllowedOrigins(resolved, cfg.AllowedOrigins); err != nil {
		return DeviceInfo{}, nil, fmt.Errorf("web allowed origins: %w", err)
	}
	if strings.TrimSpace(cfg.Viewport) != "" {
		if _, _, ok := uiverify.ValidViewport(cfg.Viewport); !ok {
			return DeviceInfo{}, nil, errors.New("invalid web viewport")
		}
	}
	u, err := url.Parse(resolved)
	if err != nil {
		return DeviceInfo{}, nil, fmt.Errorf("parse resolved web target url: %w", err)
	}
	return DeviceInfo{
		Platform: uiverify.PlatformWeb,
		ID:       resolved,
		Name:     u.Host,
	}, nil, nil
}

func (webPlatform) Shutdown(_ context.Context, _ SessionConfig, _ DeviceInfo, _ RunningProc) error {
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
func resolveWebTargetURL(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", errors.New("web platform requires a target URL")
	}

	resolved := rawURL
	wantsEphemeral := false
	if hasPortPlaceholderToken(resolved) {
		var err error
		resolved, err = replaceWholePortPlaceholder(resolved, "0")
		if err != nil {
			return "", err
		}
		wantsEphemeral = true
	}

	u, err := url.Parse(resolved)
	if err != nil {
		return "", errors.New("invalid web target URL")
	}
	if port := u.Port(); port != "" {
		if p, perr := strconv.ParseUint(port, 10, 16); perr == nil && p == 0 {
			wantsEphemeral = true
		}
	}
	if wantsEphemeral {
		if !uiverify.IsLoopbackHost(u.Hostname()) {
			return "", errors.New("ephemeral port is only allowed on loopback hosts")
		}
		port, err := allocateLoopbackPort()
		if err != nil {
			return "", fmt.Errorf("allocate ephemeral web port: %w", err)
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(port))
		resolved = u.String()
	}

	if _, err := uiverify.OriginFromURL(resolved); err != nil {
		return "", fmt.Errorf("invalid web target URL: %w", err)
	}
	return resolved, nil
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, errors.New("failed to determine allocated loopback port")
	}
	return addr.Port, nil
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
