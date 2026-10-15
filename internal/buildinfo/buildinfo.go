// Package buildinfo says which build of a binary is running: the version a
// release stamps into it, and the commit the build recorded, so an install
// can be told apart from another.
package buildinfo

import (
	"runtime/debug"
	"strings"
)

// Describe is name's version line: the version the build set, dev when it
// set none, then the commit and its time and the Go version, where the
// build recorded them. A commit built with changes it doesn't hold is
// marked modified.
func Describe(name, version string) string {
	info, _ := debug.ReadBuildInfo()
	return describe(name, version, info)
}

func describe(name, version string, info *debug.BuildInfo) string {
	if version == "" {
		version = "dev"
	}
	line := name + " " + version
	if info == nil {
		return line
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	var parts []string
	if rev := settings["vcs.revision"]; rev != "" {
		if len(rev) > 12 {
			rev = rev[:12]
		}
		part := "commit " + rev
		if settings["vcs.modified"] == "true" {
			part += ", modified"
		}
		parts = append(parts, part)
	}
	if at := settings["vcs.time"]; at != "" {
		parts = append(parts, "committed "+at)
	}
	if info.GoVersion != "" {
		parts = append(parts, info.GoVersion)
	}
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	return line
}
