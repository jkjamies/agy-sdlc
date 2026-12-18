package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	androidBootPollInterval = 2 * time.Second
	androidBootMaxWait      = 2 * time.Minute
)

type simctlList struct {
	Devices map[string][]simctlDevice `json:"devices"`
}

type simctlDevice struct {
	UDID        string `json:"udid"`
	Name        string `json:"name"`
	State       string `json:"state"`
	IsAvailable bool   `json:"isAvailable"`
}

func resolveAndBootDevice(ctx context.Context, cfg SessionConfig) (DeviceInfo, RunningProc, error) {
	if cfg.Platform == uiverify.PlatformIOS {
		dev, err := resolveAndBootIOS(ctx, cfg)
		return dev, nil, err
	}
	return resolveAndBootAndroid(ctx, cfg)
}

func resolveAndBootIOS(ctx context.Context, cfg SessionConfig) (DeviceInfo, error) {
	out, stderr, err := cfg.Exec(ctx, "", nil, []string{"xcrun", "simctl", "list", "devices", "-j"})
	if err != nil {
		return DeviceInfo{}, fmt.Errorf("list iOS simulators (%s): %w", strings.TrimSpace(string(stderr)), err)
	}
	var list simctlList
	if err := json.Unmarshal(out, &list); err != nil {
		return DeviceInfo{}, fmt.Errorf("parse simctl device list: %w", err)
	}
	dev, err := pickIOSSimulator(list, cfg.Device)
	if err != nil {
		return DeviceInfo{}, err
	}
	info := DeviceInfo{
		Platform: uiverify.PlatformIOS,
		ID:       dev.UDID,
		Name:     dev.Name,
	}
	if strings.EqualFold(dev.State, "Booted") {
		return info, nil
	}
	if _, bootErr, err := cfg.Exec(ctx, "", nil, []string{"xcrun", "simctl", "boot", dev.UDID}); err != nil {
		return DeviceInfo{}, fmt.Errorf("boot iOS simulator %s (%s): %w", dev.Name, strings.TrimSpace(string(bootErr)), err)
	}
	if _, statusErr, err := cfg.Exec(ctx, "", nil, []string{"xcrun", "simctl", "bootstatus", dev.UDID, "-b"}); err != nil {
		_, _, _ = cfg.Exec(context.Background(), "", nil, []string{"xcrun", "simctl", "shutdown", dev.UDID})
		return DeviceInfo{}, fmt.Errorf("wait for iOS simulator %s boot (%s): %w", dev.Name, strings.TrimSpace(string(statusErr)), err)
	}
	info.BootedByHarness = true
	return info, nil
}

func pickIOSSimulator(list simctlList, want string) (simctlDevice, error) {
	want = strings.TrimSpace(want)
	runtimes := make([]string, 0, len(list.Devices))
	for rt := range list.Devices {
		if strings.Contains(strings.ToLower(rt), "ios") {
			runtimes = append(runtimes, rt)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(runtimes)))

	var available []simctlDevice
	for _, rt := range runtimes {
		for _, d := range list.Devices[rt] {
			if !d.IsAvailable || strings.TrimSpace(d.UDID) == "" {
				continue
			}
			available = append(available, d)
		}
	}
	if len(available) == 0 {
		return simctlDevice{}, errors.New("no available iOS simulators found")
	}

	if want != "" {
		// Exact UDID match first.
		for _, d := range available {
			if strings.EqualFold(d.UDID, want) {
				return d, nil
			}
		}
		// Prefer already booted exact name match, then any available name match.
		for _, d := range available {
			if strings.EqualFold(d.Name, want) && strings.EqualFold(d.State, "Booted") {
				return d, nil
			}
		}
		for _, d := range available {
			if strings.EqualFold(d.Name, want) {
				return d, nil
			}
		}
		return simctlDevice{}, fmt.Errorf("iOS simulator %q not found", want)
	}

	for _, d := range available {
		if strings.EqualFold(d.State, "Booted") {
			return d, nil
		}
	}
	return available[0], nil
}

func resolveAndBootAndroid(ctx context.Context, cfg SessionConfig) (DeviceInfo, RunningProc, error) {
	online, err := listOnlineADBDevices(ctx, cfg)
	if err != nil {
		return DeviceInfo{}, nil, err
	}
	want := strings.TrimSpace(cfg.Device)
	if want == "" {
		if len(online) == 0 {
			return DeviceInfo{}, nil, errors.New("no booted Android device found and no AVD device configured")
		}
		return DeviceInfo{Platform: uiverify.PlatformAndroid, ID: online[0], Name: online[0]}, nil, nil
	}
	for _, serial := range online {
		if serial == want {
			return DeviceInfo{Platform: uiverify.PlatformAndroid, ID: serial, Name: serial}, nil, nil
		}
	}

	existing := make(map[string]bool, len(online))
	for _, s := range online {
		existing[s] = true
	}
	proc, err := cfg.Start(ctx, "", nil, []string{"emulator", "-avd", want, "-no-window", "-no-audio", "-no-boot-anim"})
	if err != nil {
		return DeviceInfo{}, nil, fmt.Errorf("start Android emulator %q: %w", want, err)
	}

	deadline := cfg.Now().Add(androidBootMaxWait)
	for {
		cur, listErr := listOnlineADBDevices(ctx, cfg)
		if listErr == nil {
			for _, s := range cur {
				if !existing[s] {
					dev := DeviceInfo{
						Platform:        uiverify.PlatformAndroid,
						ID:              s,
						Name:            want,
						BootedByHarness: true,
					}
					return dev, proc, nil
				}
			}
		}
		if cfg.Now().After(deadline) {
			_ = proc.Kill()
			return DeviceInfo{}, nil, fmt.Errorf("timed out waiting for Android emulator %q to come online", want)
		}
		if err := sleepWith(ctx, cfg.Sleep, androidBootPollInterval); err != nil {
			_ = proc.Kill()
			return DeviceInfo{}, nil, fmt.Errorf("wait for Android emulator %q: %w", want, err)
		}
	}
}

func listOnlineADBDevices(ctx context.Context, cfg SessionConfig) ([]string, error) {
	out, stderr, err := cfg.Exec(ctx, "", nil, []string{"adb", "devices"})
	if err != nil {
		return nil, fmt.Errorf("list Android devices (%s): %w", strings.TrimSpace(string(stderr)), err)
	}
	var online []string
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[1] == "device" {
			online = append(online, fields[0])
		}
	}
	return online, nil
}

func shutdownDevice(ctx context.Context, cfg SessionConfig, dev DeviceInfo, emuProc RunningProc) error {
	if dev.Platform == uiverify.PlatformIOS {
		_, stderr, err := cfg.Exec(ctx, "", nil, []string{"xcrun", "simctl", "shutdown", dev.ID})
		if err != nil {
			return fmt.Errorf("shutdown iOS simulator %s (%s): %w", dev.ID, strings.TrimSpace(string(stderr)), err)
		}
		return nil
	}
	_, stderr, err := cfg.Exec(ctx, "", nil, []string{"adb", "-s", dev.ID, "emu", "kill"})
	if emuProc != nil {
		_ = emuProc.Kill()
	}
	if err != nil {
		return fmt.Errorf("shutdown Android emulator %s (%s): %w", dev.ID, strings.TrimSpace(string(stderr)), err)
	}
	return nil
}

func sleepWith(ctx context.Context, fn func(context.Context, time.Duration) error, d time.Duration) error {
	if fn != nil {
		return fn(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
