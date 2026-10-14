package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/task"
)

// When the orchestrator and the worker run as two users, the worker, which
// runs code the agent wrote, touches no file of the orchestrator's. The
// queue stays the orchestrator's own, mode 700, and the worker reaches it
// through a Unix socket that only the two users' group may connect to.
// Over it the worker puts back what a crash left claimed, claims a task,
// and hands in its report with the files publishing reads, which the
// orchestrator keeps in a directory of its own. Everything the worker sends
// is a claim, checked like any report and never trusted.

// What a report may bring.
const (
	maxResultFile = 1 << 20  // result.json
	maxPatchFile  = 16 << 20 // the patch
	maxLogFile    = 8 << 20  // the last round's review log
	maxFiles      = 3
	// maxFinish bounds a finish request: the files, base64 in JSON, and room
	// for the rest.
	maxFinish = (maxResultFile+maxPatchFile+maxLogFile)/3*4 + maxItem
)

// fileName is what a file a report brings may be called: a plain name in
// the task's output directory, or in its logs directory.
var fileName = regexp.MustCompile(`^(logs/)?[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// File is one file a report brings.
type File struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type claimResponse struct {
	Claim string `json:"claim"`
	Item  Item   `json:"item"`
}

type finishRequest struct {
	Claim string `json:"claim"`
	Done  Done   `json:"done"`
	Files []File `json:"files"`
}

// Server serves a queue to a worker over a socket. Outputs is where it
// keeps the files reports bring, as Outputs/<task>/out/, which is what
// publishing reads as the worker's outputs.
type Server struct {
	Queue   Dir
	Outputs string
}

func (s Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/v1/requeue":
		n, err := s.Queue.Requeue()
		if err != nil {
			http.Error(w, "requeue failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]int{"requeued": n})
	case "/v1/claim":
		it, claim, ok, err := s.Queue.Claim()
		if err != nil {
			http.Error(w, "claim failed", http.StatusInternalServerError)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, claimResponse{Claim: claim, Item: it})
	case "/v1/finish":
		var req finishRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFinish))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "unreadable report", http.StatusBadRequest)
			return
		}
		if err := s.finish(req); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// finish keeps a report's files, then the report. The task is the one the
// claim's own name says, whatever the report says.
func (s Server) finish(req finishRequest) error {
	m := namePattern.FindStringSubmatch(req.Claim)
	if m == nil {
		return errors.New("not a claim")
	}
	id := m[1]
	if strings.ToLower(req.Done.TaskID) != id {
		return errors.New("the report is for another task")
	}
	if info, err := os.Lstat(filepath.Join(s.Queue.Root, "claimed", req.Claim)); err != nil || !info.Mode().IsRegular() {
		return errors.New("not claimed")
	}
	if len(req.Files) > maxFiles {
		return fmt.Errorf("a report brings at most %d files", maxFiles)
	}
	for _, f := range req.Files {
		if !fileName.MatchString(f.Name) {
			return fmt.Errorf("%.40q is not a name a report may use", f.Name)
		}
		if limit := fileLimit(f.Name); len(f.Data) > limit {
			return fmt.Errorf("%s is over %d bytes", f.Name, limit)
		}
	}
	task := filepath.Join(s.Outputs, id)
	if err := os.RemoveAll(task); err != nil {
		return errors.New("can't clear the task's outputs")
	}
	out := filepath.Join(task, "out")
	if err := os.MkdirAll(filepath.Join(out, "logs"), 0o700); err != nil {
		return errors.New("can't keep the task's outputs")
	}
	for _, f := range req.Files {
		if err := os.WriteFile(filepath.Join(out, filepath.FromSlash(f.Name)), f.Data, 0o600); err != nil {
			return errors.New("can't keep the task's outputs")
		}
	}
	if err := s.Queue.Finish(req.Claim, req.Done); err != nil {
		return errors.New("can't take the report")
	}
	return nil
}

func fileLimit(name string) int {
	switch {
	case name == "result.json":
		return maxResultFile
	case strings.HasPrefix(name, "logs/"):
		return maxLogFile
	default:
		return maxPatchFile
	}
}

// ListenUnix listens on a socket that only one group may connect to, made
// in a directory this user owns and nobody else may write, so that nobody
// else can put another socket in its place.
func ListenUnix(path, group string) (net.Listener, error) {
	gid, err := memberOf(group)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s must be a directory of this user's, not a link or another user's", dir)
	}
	if err := os.Lchown(dir, -1, gid); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		st, _ := info.Sys().(*syscall.Stat_t)
		if info.Mode()&fs.ModeSocket == 0 || st == nil || int(st.Uid) != os.Getuid() {
			return nil, fmt.Errorf("%s exists and isn't a socket this user made", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// The socket is made with this process's umask, which leaves the group
	// out; these only let the group in.
	if err := os.Lchown(path, -1, gid); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// memberOf finds a group the current user belongs to.
func memberOf(group string) (int, error) {
	if group == "" {
		return 0, errors.New("a worker socket needs the group its worker runs in")
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return 0, err
	}
	me, err := user.Current()
	if err != nil {
		return 0, err
	}
	ids, err := me.GroupIds()
	if err != nil {
		return 0, err
	}
	if !slices.Contains(ids, g.Gid) {
		return 0, fmt.Errorf("%s isn't in group %s", me.Username, group)
	}
	return strconv.Atoi(g.Gid)
}

// Remote is the queue at the other end of the orchestrator's socket.
type Remote struct {
	Socket string
	HTTP   *http.Client // nil builds one for the socket
}

func (q Remote) client() *http.Client {
	if q.HTTP != nil {
		return q.HTTP
	}
	return &http.Client{
		Timeout: 5 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", q.Socket)
		}},
	}
}

// call posts body to path and decodes the answer into out. ok is false
// when there was nothing to answer with.
func (q Remote) call(path string, body, out any) (ok bool, err error) {
	var r io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return false, err
		}
		r = bytes.NewReader(b)
	}
	resp, err := q.client().Post("http://orchestrator"+path, "application/json", r)
	if err != nil {
		return false, fmt.Errorf("the orchestrator's socket: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return false, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxItem+4096))
	if err != nil {
		return false, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return false, fmt.Errorf("the orchestrator: %d: %s", resp.StatusCode, msg)
	}
	return true, json.Unmarshal(b, out)
}

func (q Remote) Requeue() (int, error) {
	var resp struct {
		Requeued int `json:"requeued"`
	}
	_, err := q.call("/v1/requeue", nil, &resp)
	return resp.Requeued, err
}

func (q Remote) Claim() (Item, string, bool, error) {
	var resp claimResponse
	ok, err := q.call("/v1/claim", nil, &resp)
	if err != nil || !ok {
		return Item{}, "", false, err
	}
	if !namePattern.MatchString(resp.Claim) {
		return Item{}, "", false, fmt.Errorf("the orchestrator answered with a claim %.40q", resp.Claim)
	}
	return resp.Item, resp.Claim, true, nil
}

// Finish hands in a report with the files publishing reads from out: the
// result, the patch it names, and its last round's review log.
func (q Remote) Finish(claim string, done Done, out string) error {
	files, err := reportFiles(out)
	if err != nil {
		return err
	}
	_, err = q.call("/v1/finish", finishRequest{Claim: claim, Done: done, Files: files}, &struct {
		OK bool `json:"ok"`
	}{})
	return err
}

// reportFiles reads the files a report brings from a task's output
// directory. None may be a link, or lead out of the directory.
func reportFiles(out string) ([]File, error) {
	if out == "" {
		return nil, nil // a task too malformed to have outputs
	}
	root, err := os.OpenRoot(out)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // the task failed before it wrote anything
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	result, err := readPlain(root, "result.json", maxResultFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := []File{{Name: "result.json", Data: result}}
	var res task.Result
	if err := json.Unmarshal(result, &res); err != nil {
		return files, nil // the orchestrator decides what an unreadable result means
	}
	if res.Patch != "" {
		name := filepath.Base(res.Patch)
		if b, err := readPlain(root, name, maxPatchFile); err == nil {
			files = append(files, File{Name: name, Data: b})
		}
	}
	if n := len(res.Rounds); n > 0 && res.Rounds[n-1].Review != nil && res.Rounds[n-1].Review.Log != "" {
		name := "logs/" + filepath.Base(res.Rounds[n-1].Review.Log)
		if b, err := readPlain(root, name, maxLogFile); err == nil {
			files = append(files, File{Name: name, Data: b})
		}
	}
	return files, nil
}

// readPlain reads a regular file, not a link, of at most limit bytes, and
// checks that what it read is the file it looked at.
func readPlain(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s is not a regular file under %d bytes", name, limit)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil || !os.SameFile(info, got) {
		return nil, fmt.Errorf("%s changed while it was read", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s grew past %d bytes", name, limit)
	}
	return b, nil
}
