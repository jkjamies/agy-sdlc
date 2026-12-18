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
			return DeviceInfo{}, nil, fmt.Errorf("invalid web viewport %q", cfg.Viewport)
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
	if strings.Contains(resolved, "${AGY_TARGET_PORT}") || strings.Contains(resolved, "$AGY_TARGET_PORT") {
		port, err := allocateLoopbackPort()
		if err != nil {
			return "", fmt.Errorf("allocate ephemeral web port: %w", err)
		}
		portStr := strconv.Itoa(port)
		resolved = strings.NewReplacer(
			"${AGY_TARGET_PORT}", portStr,
			"$AGY_TARGET_PORT", portStr,
		).Replace(resolved)
	}

	u, err := url.Parse(resolved)
	if err != nil {
		return "", fmt.Errorf("invalid web target URL %q: %w", rawURL, err)
	}
	if u.Port() == "0" {
		if !uiverify.IsLoopbackHost(u.Hostname()) {
			return "", fmt.Errorf("ephemeral port :0 is only allowed on loopback hosts, got %q", u.Hostname())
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
	if strings.Contains(rawURL, "$AGY_TARGET_PORT") || strings.Contains(rawURL, "${AGY_TARGET_PORT}") {
		return true
	}
	u, err := url.Parse(rawURL)
	return err == nil && u.Port() == "0"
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
