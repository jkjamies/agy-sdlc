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
	"sync"
	"syscall"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// When the orchestrator and the worker run as two users, the worker, which
// runs code the agent wrote, touches no file of the orchestrator's. The
// queue stays the orchestrator's own, mode 700, and the worker reaches it
// through a Unix socket that only the two users' group may connect to.
// Over it the worker puts back what a crash left claimed, claims a task,
// and hands in its report with the files publishing reads, which the
// orchestrator keeps in a directory of its own. Everything the worker sends
// is a claim, checked like any report and never trusted, and checked
// before it costs the orchestrator anything.

// What a report may bring.
const (
	maxResultFile = 1 << 20  // result.json
	maxPatchFile  = 16 << 20 // the patch
	maxLogFile    = 8 << 20  // the latest review log
	maxTailFile   = 64 << 10 // the end of the last round's failing check's or agent's step log
	maxFiles      = 4
	// maxFinish bounds a finish request: the files, base64 in JSON, and room
	// for the rest.
	maxFinish = (maxResultFile+maxPatchFile+maxLogFile+maxTailFile)/3*4 + MaxItem
	// maxConns bounds the connections open on the socket at once: two per
	// worker slot across up to eight concurrent slots.
	maxConns = 16
)

// fileName is what a file a report brings may be called: a plain lowercase
// name in the task's output directory, or in its logs directory. Lowercase,
// because names that differ only in case are one file on macOS.
var fileName = regexp.MustCompile(`^(logs/)?[a-z0-9][a-z0-9._-]{0,127}$`)

// File is one file a report brings.
type File struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

type claimResponse struct {
	Claim string `json:"claim"`
	Item  Item   `json:"item"`
}

// finishRequest is a report and its files. The claim it is for is in the
// path, so it is checked before the body is read.
type finishRequest struct {
	Done  Done   `json:"done"`
	Files []File `json:"files"`
}

// Server serves a queue to a worker over a socket. Outputs is where it
// keeps the files reports bring, as Outputs/<task>/out/, which is what
// publishing reads as the worker's outputs.
type Server struct {
	Queue   Dir
	Outputs string
	// ContextRoot is the orchestrator's canonical context cache root
	// (<state>/context), used to stream staged attachments to claimed tasks.
	ContextRoot string
	// Logf records what the server refuses, as an audit trail. Nil logs
	// nothing.
	Logf func(format string, args ...any)

	finishing sync.Mutex // one finish at a time
}

func (s *Server) refuse(w http.ResponseWriter, r *http.Request, code int, why string) {
	if s.Logf != nil {
		s.Logf("worker socket: refused %s %.80q: %d %s", r.Method, r.URL.Path, code, why)
	}
	http.Error(w, why, code)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		s.refuse(w, r, http.StatusMethodNotAllowed, "POST only")
		return
	}
	switch {
	case r.URL.Path == "/v1/requeue":
		n, err := s.Queue.Requeue()
		if err != nil {
			s.refuse(w, r, http.StatusInternalServerError, "requeue failed")
			return
		}
		writeJSON(w, map[string]int{"requeued": n})
	case r.URL.Path == "/v1/claim":
		it, claim, ok, err := s.Queue.Claim()
		if err != nil {
			s.refuse(w, r, http.StatusInternalServerError, "claim failed")
			return
		}
		if !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, claimResponse{Claim: claim, Item: it})
	case strings.HasPrefix(r.URL.Path, "/v1/finish/"):
		s.finish(w, r, strings.TrimPrefix(r.URL.Path, "/v1/finish/"))
	case strings.HasPrefix(r.URL.Path, "/v1/attachment/"):
		s.attachment(w, r, strings.TrimPrefix(r.URL.Path, "/v1/attachment/"))
	case strings.HasPrefix(r.URL.Path, "/v1/cancelled/"):
		cancelled, err := s.Queue.Cancelled(strings.TrimPrefix(r.URL.Path, "/v1/cancelled/"))
		if err != nil {
			s.refuse(w, r, http.StatusBadRequest, "no such claim")
			return
		}
		writeJSON(w, map[string]bool{"cancelled": cancelled})
	default:
		s.refuse(w, r, http.StatusNotFound, "no such request")
	}
}

// HTTPServer is the server to run s with. Every connection closes after its
// answer, so an idle one holds none of the few connection slots, and the
// timeouts free the slots of a client that stalls.
func (s *Server) HTTPServer() *http.Server {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       10 * time.Second,
	}
	srv.SetKeepAlivesEnabled(false)
	return srv
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// finish takes a report: the claim first, then the body, then the files,
// then the report. The task is the one the claim's own name says, whatever
// the report says.
func (s *Server) finish(w http.ResponseWriter, r *http.Request, claim string) {
	m := namePattern.FindStringSubmatch(claim)
	if m == nil {
		s.refuse(w, r, http.StatusBadRequest, "not a claim")
		return
	}
	id := m[1]
	if !s.finishing.TryLock() {
		s.refuse(w, r, http.StatusServiceUnavailable, "another report is being taken")
		return
	}
	defer s.finishing.Unlock()
	if regular(filepath.Join(s.Queue.Root, "done", claim)) {
		// Taken already: a retry after the answer was lost.
		writeJSON(w, map[string]bool{"ok": true})
		return
	}
	if !regular(filepath.Join(s.Queue.Root, "claimed", claim)) {
		s.refuse(w, r, http.StatusConflict, "not claimed")
		return
	}
	var req finishRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFinish))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		s.refuse(w, r, http.StatusBadRequest, "unreadable report")
		return
	}
	if err := s.check(id, req); err != nil {
		s.refuse(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if req.Done.KeepOutputs {
		it, ok, err := s.Queue.claimedItem(claim)
		if err != nil {
			s.refuse(w, r, http.StatusInternalServerError, "can't read the claim")
			return
		}
		if !ok {
			s.refuse(w, r, http.StatusConflict, "not claimed")
			return
		}
		if !it.Task.Resume {
			s.refuse(w, r, http.StatusBadRequest, "only a resumed task may keep prior outputs")
			return
		}
	} else if err := s.keep(id, req.Files); err != nil {
		s.refuse(w, r, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.Queue.Finish(claim, req.Done); err != nil {
		s.refuse(w, r, http.StatusConflict, "can't take the report")
		return
	}
	if !req.Done.KeepOutputs {
		archiveRemotePass(filepath.Join(s.Outputs, id), req.Files)
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) attachment(w http.ResponseWriter, r *http.Request, rest string) {
	claim, name, ok := strings.Cut(rest, "/")
	if !ok || !namePattern.MatchString(claim) || !ctxbundle.ValidAttachmentName(name) {
		s.refuse(w, r, http.StatusBadRequest, "invalid attachment request")
		return
	}
	it, claimed, err := s.Queue.claimedItem(claim)
	if err != nil {
		s.refuse(w, r, http.StatusInternalServerError, "can't read the claim")
		return
	}
	if !claimed {
		s.refuse(w, r, http.StatusConflict, "not claimed")
		return
	}
	if it.Task.Context == nil || !ctxbundle.ValidRecordID(it.Task.Context.RecordID) {
		s.refuse(w, r, http.StatusNotFound, "task has no context")
		return
	}
	var att *ctxbundle.Attachment
	for i := range it.Task.Context.Attachments {
		if it.Task.Context.Attachments[i].Name == name {
			att = &it.Task.Context.Attachments[i]
			break
		}
	}
	if att == nil || att.Kind == "skipped" || att.SHA256 == "" || att.Size < 0 {
		s.refuse(w, r, http.StatusNotFound, "attachment not in task manifest")
		return
	}
	if s.ContextRoot == "" {
		s.refuse(w, r, http.StatusNotFound, "context store unavailable")
		return
	}
	attDir := filepath.Join(s.ContextRoot, strings.ToLower(it.Task.Context.RecordID), "attachments")
	root, err := os.OpenRoot(attDir)
	if err != nil {
		s.refuse(w, r, http.StatusNotFound, "attachment unavailable")
		return
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > ctxbundle.MaxAllowedFileBytes {
		s.refuse(w, r, http.StatusNotFound, "attachment unavailable")
		return
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		s.refuse(w, r, http.StatusNotFound, "attachment unavailable")
		return
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || !os.SameFile(info, got) {
		s.refuse(w, r, http.StatusNotFound, "attachment changed")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(got.Size(), 10))
	_, _ = io.CopyN(w, f, got.Size())
}

func regular(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// check refuses a report that isn't for the claimed task, has an outcome
// nobody knows, or brings files it may not.
func (s *Server) check(id string, req finishRequest) error {
	if strings.ToLower(req.Done.TaskID) != id {
		return errors.New("the report is for another task")
	}
	if !knownOutcome(req.Done.Outcome) {
		return errors.New("an unknown outcome")
	}
	if req.Done.KeepOutputs {
		if req.Done.Outcome.Publishable() {
			return errors.New("a publishable report must bring its outputs")
		}
		if len(req.Files) > 0 {
			return errors.New("a report that keeps prior outputs brings no files")
		}
	}
	if err := checkTelemetry(req.Done.Telemetry); err != nil {
		return err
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
	return nil
}

// maxArchivedPasses bounds how many completed remote passes are archived per task.
const maxArchivedPasses = 10

// keep replaces the task's latest outputs with the report's files while
// preserving archived passes under attempts/.
func (s *Server) keep(id string, files []File) error {
	dir := filepath.Join(s.Outputs, id)
	out := filepath.Join(dir, "out")
	if err := os.RemoveAll(out); err != nil {
		return errors.New("can't clear the task's outputs")
	}
	if err := os.MkdirAll(filepath.Join(out, layout.LogsDir), layout.DirMode); err != nil {
		return errors.New("can't keep the task's outputs")
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(out, filepath.FromSlash(f.Name)), f.Data, layout.FileMode); err != nil {
			return errors.New("can't keep the task's outputs")
		}
	}
	return nil
}

func archiveRemotePass(dir string, files []File) {
	var resultData []byte
	for _, f := range files {
		if f.Name == layout.ResultFile {
			resultData = f.Data
		}
	}
	if len(resultData) == 0 {
		return
	}
	attemptsRoot := filepath.Join(dir, "attempts")
	if err := os.MkdirAll(attemptsRoot, layout.DirMode); err != nil {
		return
	}
	entries, err := os.ReadDir(attemptsRoot)
	if err != nil {
		return
	}
	highest := 0
	for _, e := range entries {
		if seq, ok := parseAttemptNumber(e.Name()); ok && seq > highest {
			highest = seq
		}
	}
	stage, err := os.MkdirTemp(attemptsRoot, ".stage-*")
	if err != nil {
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := os.Chmod(stage, layout.DirMode); err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Join(stage, layout.LogsDir), layout.DirMode); err != nil {
		return
	}
	if err := os.WriteFile(filepath.Join(stage, layout.ResultFile), resultData, layout.FileMode); err != nil {
		return
	}
	for _, f := range files {
		if !strings.HasPrefix(f.Name, layout.LogsDir+"/") {
			continue
		}
		_ = os.WriteFile(filepath.Join(stage, filepath.FromSlash(f.Name)), f.Data, layout.FileMode)
	}
	dst := filepath.Join(attemptsRoot, fmt.Sprintf("%04d", highest+1))
	if err := os.Rename(stage, dst); err != nil {
		return
	}
	committed = true
	pruneRemoteAttempts(attemptsRoot, maxArchivedPasses)
}

func parseAttemptNumber(name string) (int, bool) {
	if name == "" || strings.Trim(name, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(name)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func pruneRemoteAttempts(attemptsRoot string, limit int) {
	entries, err := os.ReadDir(attemptsRoot)
	if err != nil {
		return
	}
	type numbered struct {
		seq  int
		name string
	}
	var dirs []numbered
	for _, e := range entries {
		if seq, ok := parseAttemptNumber(e.Name()); ok {
			dirs = append(dirs, numbered{seq: seq, name: e.Name()})
		}
	}
	if len(dirs) <= limit {
		return
	}
	slices.SortFunc(dirs, func(a, b numbered) int { return a.seq - b.seq })
	for _, old := range dirs[:len(dirs)-limit] {
		_ = os.RemoveAll(filepath.Join(attemptsRoot, old.name))
	}
}

func fileLimit(name string) int {
	switch {
	case name == layout.ResultFile:
		return maxResultFile
	case strings.HasPrefix(name, layout.LogsDir+"/round-"):
		return maxTailFile
	case strings.HasPrefix(name, layout.LogsDir+"/agent-") && strings.HasSuffix(name, ".steps.log"):
		return maxTailFile
	case strings.HasPrefix(name, layout.LogsDir+"/"):
		return maxLogFile
	default:
		return maxPatchFile
	}
}

// broadGroups are groups every account, or every person's account, is in.
// A socket open to one of them is open to every user on the machine.
var broadGroups = []string{"staff", "everyone", "admin", "wheel", "users", "localaccounts", "root"}

// ListenUnix listens on a socket that only one group may connect to: a
// group of the two users' own, not one every user is in. The socket's
// directory is made by this call, in an existing one that nobody else could
// use to put another in its place, and owned by this user with mode 750 in
// the group. An existing directory is used only if it is already exactly
// that, so pointing this at another directory changes nothing about it.
func ListenUnix(path, group string) (net.Listener, error) {
	gid, err := memberOf(group)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(filepath.Dir(path)))
	if err != nil {
		return nil, fmt.Errorf("the socket's directory goes in an existing one: %w", err)
	}
	if err := safeAncestors(parent); err != nil {
		return nil, err
	}
	dir := filepath.Join(parent, filepath.Base(filepath.Dir(path)))
	path = filepath.Join(dir, filepath.Base(path))
	switch err := os.Mkdir(dir, layout.DirMode); {
	case err == nil:
		if err := intoGroup(dir, gid); err != nil {
			return nil, err
		}
	case errors.Is(err, fs.ErrExist):
	default:
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Getuid() || int(st.Gid) != gid || info.Mode().Perm() != 0o750 {
		return nil, fmt.Errorf("%s isn't a socket directory this made: it must be this user's, in group %s, mode 750. Give the socket a directory of its own", dir, group)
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
	// out. Nobody else can write the directory, so the path is the socket.
	if err := os.Lchown(path, -1, gid); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, err
	}
	return &limited{Listener: ln, slots: make(chan struct{}, maxConns), done: make(chan struct{})}, nil
}

// intoGroup gives a directory this call made to the group, mode 750,
// through the directory itself rather than a path that could be swapped.
func intoGroup(dir string, gid int) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chown(-1, gid); err != nil {
		return err
	}
	return f.Chmod(0o750)
}

// safeAncestors refuses a directory that someone other than this user or
// root could change the meaning of: one they own, or one they may write
// that isn't sticky.
func safeAncestors(dir string) error {
	for p := dir; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("can't read who owns %s", p)
		}
		owner := int(st.Uid) == 0 || int(st.Uid) == os.Getuid()
		openToOthers := info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0
		if !owner || openToOthers {
			return fmt.Errorf("%s could be changed by another user, so a socket under it could be replaced", p)
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// memberOf finds a group the current user belongs to, refusing one every
// user is in.
func memberOf(group string) (int, error) {
	if group == "" {
		return 0, errors.New("a worker socket needs the group its worker runs in")
	}
	if slices.Contains(broadGroups, strings.ToLower(group)) {
		return 0, fmt.Errorf("group %s holds other users too; make a group just for the two", group)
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
	if g.Gid == me.Gid {
		return 0, fmt.Errorf("group %s is %s's own primary group; make a group just for the two", group, me.Username)
	}
	return strconv.Atoi(g.Gid)
}

// limited holds at most cap(slots) connections open at once; past that, a
// new one waits to be accepted.
type limited struct {
	net.Listener
	slots chan struct{}
	done  chan struct{}
	once  sync.Once
}

func (l *limited) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &slotConn{Conn: c, free: func() { <-l.slots }}, nil
}

func (l *limited) Close() error {
	l.once.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type slotConn struct {
	net.Conn
	once sync.Once
	free func()
}

func (c *slotConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.free)
	return err
}

// StatusError is the orchestrator's answer when it isn't OK. Asking again
// doesn't change a 4xx answer, unlike a lost connection.
type StatusError struct {
	Code int
	Msg  string
}

func (e *StatusError) Error() string { return fmt.Sprintf("the orchestrator: %d: %s", e.Code, e.Msg) }

// Refused reports whether the orchestrator turned the request down, rather
// than failing to answer it.
func (e *StatusError) Refused() bool { return e.Code >= 400 && e.Code < 500 }

// Refused reports whether err is the queue turning a request down: the
// orchestrator's answer over its socket, or a report on an item the
// directory no longer has claimed.
func Refused(err error) bool {
	var se *StatusError
	return errors.Is(err, ErrNotClaimed) || (errors.As(err, &se) && se.Refused())
}

// Remote is the queue at the other end of the orchestrator's socket.
type Remote struct {
	Socket string
	HTTP   *http.Client // nil builds one for the socket
	// Lock, when set, serializes Finish calls across goroutines sharing this
	// Remote so concurrent worker slots hand in reports one at a time.
	Lock *sync.Mutex
}

func (q Remote) client() *http.Client {
	if q.HTTP != nil {
		return q.HTTP
	}
	// One connection per request, closed after it: the socket serves only
	// a few at once, and an idle one would hold a slot.
	return &http.Client{
		Timeout: 5 * time.Minute,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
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
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxItem+4096))
	if err != nil {
		return false, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return false, &StatusError{Code: resp.StatusCode, Msg: msg}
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

// Cancelled reports whether the owner cancelled the task claim holds, for
// the worker to stop it.
func (q Remote) Cancelled(claim string) (bool, error) {
	if !namePattern.MatchString(claim) {
		return false, fmt.Errorf("%q is not a claim", claim)
	}
	var resp struct {
		Cancelled bool `json:"cancelled"`
	}
	_, err := q.call("/v1/cancelled/"+claim, nil, &resp)
	return resp.Cancelled, err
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

// FetchAttachment streams attachment name for a live claim from the
// orchestrator socket to dstPath without exceeding maxBytes.
func (q Remote) FetchAttachment(claim, name, dstPath string, maxBytes int64) error {
	if !namePattern.MatchString(claim) {
		return fmt.Errorf("%q is not a claim", claim)
	}
	if !ctxbundle.ValidAttachmentName(name) {
		return fmt.Errorf("%q is not a valid attachment name", name)
	}
	if maxBytes <= 0 {
		maxBytes = ctxbundle.DefaultMaxFileBytes
	}
	resp, err := q.client().Post("http://orchestrator/v1/attachment/"+claim+"/"+name, "application/octet-stream", http.NoBody)
	if err != nil {
		return fmt.Errorf("the orchestrator's socket: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return &StatusError{Code: resp.StatusCode, Msg: msg}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".att-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	n, cerr := io.Copy(tmp, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := tmp.Close()
	if cerr != nil {
		_ = os.Remove(tmpName)
		return cerr
	}
	if closeErr != nil {
		_ = os.Remove(tmpName)
		return closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmpName)
		return fmt.Errorf("attachment %s exceeds %d bytes", name, maxBytes)
	}
	if err := os.Chmod(tmpName, layout.FileMode); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// finishBusyWait bounds how long Finish waits when the orchestrator's socket
// answers 503 because another worker slot's report is being taken right now.
const finishBusyWait = 30 * time.Second

// Finish hands in a report with the files publishing and the page read from
// out: the result, the patch it names, the latest review log, and the
// end of the last round's failing check's log. If they can't be read, the
// report goes without them, as a failure, so the claim still closes and the
// orchestrator's limits apply.
func (q Remote) Finish(claim string, done Done, out string) error {
	if q.Lock != nil {
		q.Lock.Lock()
		defer q.Lock.Unlock()
	}
	files, err := reportFiles(out)
	if err != nil {
		done = Done{
			TaskID:      done.TaskID,
			Outcome:     task.Failed,
			Reason:      "the worker couldn't hand over its outputs: " + err.Error(),
			Finished:    done.Finished,
			KeepOutputs: done.KeepOutputs,
			Telemetry:   done.Telemetry,
		}
		files = nil
	}
	req := finishRequest{Done: done, Files: files}
	wait := 10 * time.Millisecond
	deadline := time.Now().Add(finishBusyWait)
	for {
		_, err = q.call("/v1/finish/"+claim, req, &struct {
			OK bool `json:"ok"`
		}{})
		var se *StatusError
		if !errors.As(err, &se) || se.Code != http.StatusServiceUnavailable || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(wait)
		if wait < 100*time.Millisecond {
			wait *= 2
		}
	}
}

// reportFiles reads the files a report brings from a task's output
// directory, as regular files and from within the directory. That is
// hygiene, not a boundary: the worker's user owns the directory and could
// write anything there, which is why the orchestrator trusts none of it.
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
	result, err := readPlain(root, layout.ResultFile, maxResultFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := []File{{Name: layout.ResultFile, Data: result}}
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
	for i := len(res.Rounds) - 1; i >= 0; i-- {
		if r := res.Rounds[i].Review; r != nil && r.Log != "" {
			name := layout.LogsDir + "/" + filepath.Base(r.Log)
			if b, err := readPlain(root, name, maxLogFile); err == nil {
				files = append(files, File{Name: name, Data: b})
			}
			break
		}
	}
	n := len(res.Rounds)
	if n > 0 {
		last := res.Rounds[n-1]
		checkFailed := false
		for _, c := range last.Checks {
			if c.OK {
				continue
			}
			checkFailed = true
			// Only a name a report may use: one the server refuses would
			// cost the whole report.
			if name := layout.LogsDir + "/" + filepath.Base(c.Log); fileName.MatchString(name) && strings.HasPrefix(name, layout.LogsDir+"/round-") {
				if b, err := readTail(root, name, maxTailFile); err == nil {
					files = append(files, File{Name: name, Data: b})
				}
			}
			break
		}
		if !res.Outcome.Publishable() && !checkFailed && last.AgentLog != "" {
			if name := layout.LogsDir + "/" + filepath.Base(last.AgentLog); fileName.MatchString(name) && strings.HasPrefix(name, layout.LogsDir+"/agent-") && strings.HasSuffix(name, ".steps.log") {
				if b, err := readTail(root, name, maxTailFile); err == nil {
					files = append(files, File{Name: name, Data: b})
				}
			}
		}
	}
	return files, nil
}

// readTail reads the end of a regular file, not a link, at most limit bytes
// of it.
func readTail(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if got, err := f.Stat(); err != nil || !os.SameFile(info, got) {
		return nil, fmt.Errorf("%s changed while it was read", name)
	}
	if info.Size() > limit {
		if _, err := f.Seek(info.Size()-limit, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, limit))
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
