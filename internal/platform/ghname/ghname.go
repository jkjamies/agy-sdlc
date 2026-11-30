// Package ghname says what can be a name on GitHub, with nothing of
// GitHub's API: a repo config, the App config and the setup commands check
// their logins with it, and a run, which links the repo configs, links no
// GitHub client with them.
package ghname

import "regexp"

// login is a GitHub login: letters, digits and hyphens, then, for an
// enterprise's managed user, an underscore and the enterprise's short code,
// as in octocat_acme. It is looser than GitHub's rules for a new name, which
// allow no doubled hyphen, on purpose: refusing a real login would stop its
// owner, while a wrong one only fails to match the login GitHub reports.
var login = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(?:_[A-Za-z0-9]+)?$`)

// IsLogin reports whether s can be a user's or an organization's login on
// GitHub, which is at most 39 characters long.
func IsLogin(s string) bool { return len(s) <= 39 && login.MatchString(s) }
