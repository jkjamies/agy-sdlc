package launchd

import (
	"bytes"
	"encoding/xml"
	"io"
	"slices"
	"strings"
	"testing"
)

// parse reads a property list back as launchd would: each key with its
// value, the array's strings and the environment's pairs.
func parse(t *testing.T, b []byte) (map[string]string, []string, map[string]string) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = true
	values := map[string]string{}
	env := map[string]string{}
	var args []string
	var path []string
	var key, envKey, lastKey, text string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("the property list isn't well formed: %v\n%s", err, b)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			path = append(path, tok.Name.Local)
			text = ""
			if tok.Name.Local == "true" || tok.Name.Local == "false" {
				values[lastKey] = tok.Name.Local
			}
		case xml.CharData:
			text += string(tok)
		case xml.EndElement:
			depth := len(path)
			switch tok.Name.Local {
			case "key":
				lastKey = text
				if depth == 3 {
					key = text
				} else if key == "EnvironmentVariables" {
					envKey = text
				}
			case "string", "integer":
				switch {
				case key == "ProgramArguments":
					args = append(args, text)
				case key == "EnvironmentVariables":
					env[envKey] = text
				case depth == 3:
					values[key] = text
				}
			}
			path = path[:depth-1]
		}
	}
	return values, args, env
}

func TestAJobIsWrittenAsLaunchdReadsIt(t *testing.T) {
	j := Job{
		Label:   "agy-sdlc.orchestrator",
		Program: []string{"/Users/me/bin/agy-orchestrator", "serve", "--config", "/Users/me/R&D <repos>/config"},
		Env:     map[string]string{"PATH": "/opt/homebrew/bin:/usr/bin", "GOOGLE_CLOUD_PROJECT": "p"},
		Dir:     "/Users/me/.agy-sdlc",
		Log:     "/Users/me/.agy-sdlc/logs/orchestrator.log",
	}
	b, err := j.Plist()
	if err != nil {
		t.Fatal(err)
	}
	values, args, env := parse(t, b)
	if !slices.Equal(args, j.Program) {
		t.Errorf("ProgramArguments = %q, want %q", args, j.Program)
	}
	if env["PATH"] != j.Env["PATH"] || env["GOOGLE_CLOUD_PROJECT"] != "p" || len(env) != 2 {
		t.Errorf("EnvironmentVariables = %q", env)
	}
	for k, want := range map[string]string{
		"Label": j.Label, "WorkingDirectory": j.Dir, "StandardOutPath": j.Log, "StandardErrorPath": j.Log,
		"RunAtLoad": "true", "SuccessfulExit": "false", "ThrottleInterval": "60",
	} {
		if values[k] != want {
			t.Errorf("%s = %q, want %q", k, values[k], want)
		}
	}
	if strings.Contains(string(b), "Umask") {
		t.Error("the job sets a umask of its own, which the repos' checks would run under")
	}
	if !strings.Contains(string(b), "R&amp;D &lt;repos&gt;") {
		t.Errorf("an argument's & and < weren't escaped:\n%s", b)
	}
}

func TestAJobLaunchdWouldReadOtherwiseIsRefused(t *testing.T) {
	good := Job{Label: "agy-sdlc.orchestrator", Program: []string{"/bin/x"}, Dir: "/d", Log: "/d/log"}
	if _, err := good.Plist(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Job){
		"no label":              func(j *Job) { j.Label = "" },
		"a label with a slash":  func(j *Job) { j.Label = "a/b" },
		"no program":            func(j *Job) { j.Program = nil },
		"a relative program":    func(j *Job) { j.Program = []string{"bin/x"} },
		"a relative directory":  func(j *Job) { j.Dir = "d" },
		"a relative log":        func(j *Job) { j.Log = "log" },
		"a line break":          func(j *Job) { j.Program = []string{"/bin/x", "a\nb"} },
		"a control character":   func(j *Job) { j.Env = map[string]string{"X": "\x1b[31m"} },
		"text that isn't UTF-8": func(j *Job) { j.Program = []string{"/bin/x", "\xff"} },
	} {
		j := good
		change(&j)
		if _, err := j.Plist(); err == nil {
			t.Errorf("a job with %s was written", name)
		}
	}
}

func TestTheCommandsNameTheUsersSession(t *testing.T) {
	if got := Bootstrap(501, "/Users/me/Library/LaunchAgents/a.plist"); !slices.Equal(got, []string{"launchctl", "bootstrap", "gui/501", "/Users/me/Library/LaunchAgents/a.plist"}) {
		t.Errorf("Bootstrap() = %q", got)
	}
	if got := Bootout(501, "a"); !slices.Equal(got, []string{"launchctl", "bootout", "gui/501/a"}) {
		t.Errorf("Bootout() = %q", got)
	}
	if got := Path("/Users/me", "a"); got != "/Users/me/Library/LaunchAgents/a.plist" {
		t.Errorf("Path() = %q", got)
	}
}

func TestProgramReadsBackTheJobsProgram(t *testing.T) {
	job := Job{Label: "agy-sdlc.orchestrator", Program: []string{"/Users/me/GitHub/AGY-SDLC/bin/agy-orchestrator", "serve", "--page", "127.0.0.1:8249"},
		Env: map[string]string{"PATH": "/usr/bin"}, Dir: "/Users/me/.agy-sdlc", Log: "/Users/me/.agy-sdlc/logs/orchestrator.log"}
	plist, err := job.Plist()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Program(plist); err != nil || got != job.Program[0] {
		t.Fatalf("Program() = %q, %v, want %q", got, err, job.Program[0])
	}
	// A list with no program to run says so.
	none := []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>Label</key><string>x</string></dict></plist>`)
	if got, err := Program(none); err == nil || !strings.Contains(err.Error(), "names no program") {
		t.Fatalf("Program(no ProgramArguments) = %q, %v", got, err)
	}
	// An empty one too, rather than take a string after it for the program.
	empty := []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>ProgramArguments</key><array></array><string>/tmp/x</string></dict></plist>`)
	if got, err := Program(empty); err == nil || !strings.Contains(err.Error(), "names no program") {
		t.Fatalf("Program(an empty ProgramArguments) = %q, %v", got, err)
	}
	// A list that stops mid-tag says it couldn't be read, not that it names
	// no program.
	broken := []byte(`<?xml version="1.0"?><plist version="1.0"><dict><`)
	if got, err := Program(broken); err == nil || strings.Contains(err.Error(), "names no program") {
		t.Fatalf("Program(a broken list) = %q, %v", got, err)
	}
}
