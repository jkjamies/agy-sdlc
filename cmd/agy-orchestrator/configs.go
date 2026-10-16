package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/app"
	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
)

// configFile is one of the files setup writes, which the CLI and the page
// both change: the App config, the orchestrator config or a repo config.
// A change is checked as what reads the file loads it, and written whole in
// place of the old, so a file serve wouldn't take is never on disk.
type configFile struct {
	Kind string // app, orchestrator or repo
	Name string // the repo config's name, for a repo
	Path string
	e    *env
}

// configKinds are what edit takes.
const configKinds = "app, orchestrator, or repo and a repo config's name"

// file is the config file of kind, with name for a repo config.
func (e *env) file(kind, name string) (configFile, error) {
	switch kind {
	case "app":
		return configFile{Kind: kind, Path: e.appPath, e: e}, nil
	case "orchestrator":
		return configFile{Kind: kind, Path: e.orchPath, e: e}, nil
	case "repo":
		if !repoconfig.ValidName(name) {
			return configFile{}, fmt.Errorf("%q can't name a repo config", name)
		}
		return configFile{Kind: kind, Name: name, Path: filepath.Join(e.configDir, name+".json"), e: e}, nil
	}
	return configFile{}, fmt.Errorf("%q is none of %s", kind, configKinds)
}

// Title names the file for a person.
func (f configFile) Title() string {
	switch f.Kind {
	case "app":
		return "The App config"
	case "orchestrator":
		return "The orchestrator config"
	}
	return f.Name + "'s repo config"
}

// Read is the file as it is.
func (f configFile) Read() ([]byte, error) { return os.ReadFile(f.Path) }

// check refuses b unless what reads the file would take it. Jira's site,
// email, cloud ID and token file change only with Jira's own setup, which
// tests the token with them, so the token goes nowhere it wasn't tested.
func (f configFile) check(b []byte) error {
	switch f.Kind {
	case "app":
		_, err := app.Parse(b, f.Path)
		return err
	case "repo":
		_, err := repoconfig.Parse(b, f.Name)
		return err
	}
	c, err := parseConfig(b, f.Path)
	if err != nil {
		return err
	}
	var was *jiraConfig
	if old, err := loadConfig(f.Path); err == nil {
		was = old.Jira
	}
	switch now := c.Jira; {
	case now == nil:
	case was == nil:
		return errors.New("add Jira with agy-orchestrator jira set or the page's Jira form, which test its token first")
	case !strings.EqualFold(now.BaseURL, was.BaseURL) || !strings.EqualFold(now.Email, was.Email) ||
		!strings.EqualFold(now.CloudID, was.CloudID) || now.TokenFile != was.TokenFile:
		return errors.New("change Jira's site, email, cloud ID or token with agy-orchestrator jira set or the page's Jira form, which test the token with them")
	}
	return nil
}

// Replace writes b in place of the file, once what reads it would take it:
// one it wouldn't is refused, with the file left as it was. A link to the
// file stays a link, and the file is readable by its owner alone. Changes
// to the orchestrator config hold edits, as the page's own do.
func (f configFile) Replace(b []byte) error {
	edits.Lock()
	defer edits.Unlock()
	return f.replace(b)
}

// Update changes the file through change, on its JSON as it is, and saves
// it as Replace does, all under edits, so no other change lands between
// the read and the write. With no file yet, change gets an empty object
// and exists is false.
func (f configFile) Update(change func(o *object, exists bool) error) error {
	edits.Lock()
	defer edits.Unlock()
	b, err := f.Read()
	exists := err == nil
	if errors.Is(err, os.ErrNotExist) {
		b, err = []byte("{}"), nil
	}
	if err != nil {
		return err
	}
	o, err := parseObject(b)
	if err != nil {
		return fmt.Errorf("%s: %w", f.Path, err)
	}
	if err := change(o, exists); err != nil {
		return err
	}
	out, err := o.JSON()
	if err != nil {
		return err
	}
	return f.replace(out)
}

// replace is Replace, with edits held. A secret goes in a file of its own,
// which the config names: one in the config would be shown wherever the
// config is.
func (f configFile) replace(b []byte) error {
	if found := secretscan.Found(string(b)); len(found) > 0 {
		return fmt.Errorf("it holds what looks like a credential (%s): keep it in a file of its own, which the config names", strings.Join(found, ", "))
	}
	if err := f.check(b); err != nil {
		return err
	}
	path := f.Path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, '\n')
	}
	return writePrivate(path, string(b))
}

const editUsage = "usage: agy-orchestrator edit app | edit orchestrator | edit repo NAME"

// editCmd opens a config file in the owner's editor, and saves the edit
// once what reads the file would take it. One it wouldn't is said, and
// opened again to fix, or left unsaved.
func editCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("edit")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) == 0 || len(pos) > 2 || (pos[0] == "repo") != (len(pos) == 2) {
		return 1, errors.New(editUsage)
	}
	name := ""
	if len(pos) == 2 {
		name = pos[1]
	}
	f, err := e.file(pos[0], name)
	if err != nil {
		return 1, err
	}
	editor, err := editorCommand()
	if err != nil {
		return 1, err
	}
	said, err := f.edit(editor, os.Stdin, os.Stdout)
	if err != nil {
		return 1, err
	}
	fmt.Println(said)
	return 0, nil
}

// editorCommand is the owner's editor, from VISUAL or EDITOR, or vi, as an
// argv list: its words split at spaces, as in "code --wait", and never
// handed to a shell.
func editorCommand() ([]string, error) {
	for _, v := range []string{"VISUAL", "EDITOR"} {
		if words := strings.Fields(os.Getenv(v)); len(words) > 0 {
			return words, nil
		}
	}
	return []string{"vi"}, nil
}

// edit opens a private copy of the file in editor, and saves it once it
// would load. When it wouldn't, it says why on out and asks on in whether
// to edit it again; the file is left as it was unless an edit is saved.
func (f configFile) edit(editor []string, in io.Reader, out io.Writer) (string, error) {
	b, err := f.Read()
	if err != nil {
		return "", err
	}
	// The copy sits beside the file, in the folder only its owner reaches.
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), ".edit-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", werr
	}
	answers := bufio.NewReader(in)
	for {
		// No deadline: the owner edits for as long as they edit. An
		// interrupt reaches the editor from the terminal, as typed.
		cmd := exec.CommandContext(context.Background(), editor[0], append(editor[1:], tmp.Name())...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("the editor, %s: %w; nothing was saved", editor[0], err)
		}
		edited, err := os.ReadFile(tmp.Name())
		if err != nil {
			return "", err
		}
		if bytes.Equal(edited, b) {
			return "No change: " + f.Path + " is as it was.", nil
		}
		err = f.Replace(edited)
		if err == nil {
			return "Saved " + f.Path + ".", nil
		}
		fmt.Fprintf(out, "That edit wouldn't load, so it isn't saved: %v\nEdit it again? [Y/n] ", err)
		answer, rerr := answers.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); (rerr != nil && answer == "") || (a != "" && a != "y" && a != "yes") {
			return "", fmt.Errorf("nothing was saved: %w", err)
		}
	}
}

// object is a JSON object that keeps its keys in order, so a change to one
// setting leaves the rest of the file as its owner laid it out.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

// parseObject reads b, which must be a JSON object; null is an empty one.
func parseObject(b []byte) (*object, error) {
	o := &object{vals: map[string]json.RawMessage{}}
	if t := bytes.TrimSpace(b); bytes.Equal(t, []byte("null")) {
		return o, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("it isn't a JSON object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := o.vals[key]; !dup {
			o.keys = append(o.keys, key)
		}
		o.vals[key] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("there is more after the JSON object")
	}
	return o, nil
}

// Set puts v at key: in its place if the object has it, or at the end.
func (o *object) Set(key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = b
	return nil
}

// Delete takes key out.
func (o *object) Delete(key string) {
	delete(o.vals, key)
	o.keys = slices.DeleteFunc(o.keys, func(k string) bool { return k == key })
}

// JSON is the object, indented, with each list of plain values on a line.
func (o *object) JSON() ([]byte, error) {
	b, err := o.indented()
	if err != nil {
		return nil, err
	}
	return readable(b), nil
}

// indented is the object, indented and laid out as Indent lays it.
func (o *object) indented() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(k)
		b.Write(key)
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}
