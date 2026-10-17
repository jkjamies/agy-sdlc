package queue

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/run"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// shortDir is a temporary directory with a short path: a Unix socket's path
// can't be longer than about 100 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "agyq-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// aGroup is a group the current user is in that the socket may use: not
// its primary group, and not one every user is in.
func aGroup(t *testing.T) (string, int) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ids, err := me.GroupIds()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		g, err := user.LookupGroupId(id)
		if err != nil || id == me.Gid || slices.Contains(broadGroups, strings.ToLower(g.Name)) {
			continue
		}
		gid, _ := strconv.Atoi(id)
		return g.Name, gid
	}
	t.Skip("this user is in no group a socket could be shared through")
	return "", 0
}

func owner(t *testing.T, path string) (fs.FileMode, int) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode(), int(info.Sys().(*syscall.Stat_t).Gid)
}

// serve starts a queue server on a socket, and returns the queue, the
// outputs directory and the socket.
func serve(t *testing.T) (Dir, string, string) {
	t.Helper()
	group, _ := aGroup(t)
	q := Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	sock := filepath.Join(shortDir(t), "sock", "worker.sock")
	ln, err := ListenUnix(sock, group)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&Server{Queue: q, Outputs: outputs}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return q, outputs, sock
}

// workerOutputs writes what run leaves in a task's output directory.
func workerOutputs(t *testing.T, id string) string {
	t.Helper()
	out := t.TempDir()
	res := task.Result{TaskID: id, Outcome: task.ReadyForPR, Patch: "change.patch",
		Rounds: []task.Round{{N: 1, Review: &task.Review{Log: "review-1.ndjson"}}}}
	b, _ := json.Marshal(res)
	for name, body := range map[string][]byte{
		"result.json": b, "change.patch": []byte("diff --git a/x b/x\n"), "logs/review-1.ndjson": []byte(`{"type":"complete"}` + "\n"),
		"logs/prompt-1.txt": []byte("the brief, which the orchestrator doesn't need"),
	} {
		path := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestTheWorkerReachesTheQueueOnlyThroughTheSocket(t *testing.T) {
	q, outputs, sock := serve(t)
	group, gid := aGroup(t)
	// Only the group may connect, and nobody else may replace the socket.
	if mode, g := owner(t, sock); mode&fs.ModeSocket == 0 || mode.Perm() != 0o660 || g != gid {
		t.Fatalf("socket: mode %v, gid %d; want a 660 socket in group %s", mode, g, group)
	}
	if mode, g := owner(t, filepath.Dir(sock)); mode.Perm() != 0o750 || g != gid {
		t.Fatalf("socket directory: mode %v, gid %d; want 750", mode, g)
	}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	remote := Remote{Socket: sock}
	it, claim, ok, err := remote.Claim()
	if err != nil || !ok || it.Task.ID != "KW-1" || it.Claims != 1 {
		t.Fatalf("Claim() = %+v, %q, %v, %v", it, claim, ok, err)
	}
	if _, _, ok, err := remote.Claim(); err != nil || ok {
		t.Fatalf("a second Claim() = %v, %v; the queue is empty", ok, err)
	}
	if err := remote.Finish(claim, Done{TaskID: "KW-1", Outcome: task.ReadyForPR, Reason: "clean"}, workerOutputs(t, "KW-1")); err != nil {
		t.Fatal(err)
	}
	// The files publishing reads are kept in the orchestrator's own outputs,
	// private to it, where publishing looks for them, and nothing else came.
	out := filepath.Join(outputs, "kw-1", "out")
	if want := (run.Layout{State: outputs}).For("KW-1").Out; out != want {
		t.Fatalf("outputs kept at %s; publishing reads %s", out, want)
	}
	for _, name := range []string{"result.json", "change.patch", "logs/review-1.ndjson"} {
		if mode, _ := owner(t, filepath.Join(out, filepath.FromSlash(name))); mode.Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 600", name, mode)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "logs", "prompt-1.txt")); err == nil {
		t.Error("a log publishing doesn't read was sent")
	}
	// The answer lost and the report sent again: it was taken already.
	if err := remote.Finish(claim, Done{TaskID: "KW-1", Outcome: task.ReadyForPR, Reason: "clean"}, workerOutputs(t, "KW-1")); err != nil {
		t.Fatalf("a repeated report: %v; it must be taken as already done", err)
	}
	results, _, err := q.Results()
	if err != nil || len(results) != 1 || results[0].TaskID != "KW-1" || results[0].Reason != "clean" {
		t.Fatalf("Results() = %+v, %v", results, err)
	}
	// A crash's claims go back, through the socket too.
	if err := q.Push(task.Task{ID: "KW-2"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := remote.Claim(); err != nil {
		t.Fatal(err)
	}
	if n, err := remote.Requeue(); err != nil || n != 1 {
		t.Fatalf("Requeue() = %d, %v", n, err)
	}
}

// countingBody counts what is read from a request body.
type countingBody struct {
	r    io.Reader
	read int
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}
func (c *countingBody) Close() error { return nil }

func TestTheWorkerHearsOfACancelThroughTheSocket(t *testing.T) {
	q, _, sock := serve(t)
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	remote := Remote{Socket: sock}
	_, claim, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim() = %v, %v", ok, err)
	}
	if cancelled, err := remote.Cancelled(claim); err != nil || cancelled {
		t.Fatalf("Cancelled() before the cancel = %v, %v", cancelled, err)
	}
	if _, err := q.Cancel("KW-1"); err != nil {
		t.Fatal(err)
	}
	if cancelled, err := remote.Cancelled(claim); err != nil || !cancelled {
		t.Fatalf("Cancelled() = %v, %v", cancelled, err)
	}
	// A name no claim has is refused on both ends.
	if _, err := remote.Cancelled("../x"); err == nil {
		t.Fatal("Cancelled() of a name no claim has = nil")
	}
	h := &Server{Queue: q}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/cancelled/..%2fx", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the server answered a bad claim with %d", rec.Code)
	}
}

func TestTheServerTakesOnlyWellFormedReports(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	outputs := t.TempDir()
	h := &Server{Queue: q, Outputs: outputs}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, err := q.Claim()
	if err != nil {
		t.Fatal(err)
	}
	post := func(claim string, body any) int {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/finish/"+claim, bytes.NewReader(b)))
		return rec.Code
	}
	ok := Done{TaskID: "KW-1", Outcome: task.ReadyForPR}
	result := File{Name: "result.json", Data: []byte(`{}`)}
	for name, c := range map[string]struct {
		claim string
		req   finishRequest
	}{
		"another task":       {claim, finishRequest{Done: Done{TaskID: "KW-2", Outcome: task.ReadyForPR}}},
		"an unknown outcome": {claim, finishRequest{Done: Done{TaskID: "KW-1", Outcome: "merged"}}},
		"a path out":         {claim, finishRequest{Done: ok, Files: []File{{Name: "../escape", Data: []byte("x")}}}},
		"a path out of logs": {claim, finishRequest{Done: ok, Files: []File{{Name: "logs/../../escape", Data: []byte("x")}}}},
		"an absolute path":   {claim, finishRequest{Done: ok, Files: []File{{Name: "/etc/x", Data: []byte("x")}}}},
		"a hidden name":      {claim, finishRequest{Done: ok, Files: []File{{Name: ".git", Data: []byte("x")}}}},
		"a name in capitals": {claim, finishRequest{Done: ok, Files: []File{{Name: "RESULT.JSON", Data: make([]byte, maxResultFile+1)}}}},
		"a big result":       {claim, finishRequest{Done: ok, Files: []File{{Name: "result.json", Data: make([]byte, maxResultFile+1)}}}},
		"too many files":     {claim, finishRequest{Done: ok, Files: slices.Repeat([]File{result}, maxFiles+1)}},
		"a big check's log":  {claim, finishRequest{Done: ok, Files: []File{result, {Name: "logs/round-1-test.log", Data: make([]byte, maxTailFile+1)}}}},
	} {
		if code := post(c.claim, c.req); code == http.StatusOK {
			t.Errorf("%s: accepted", name)
		}
	}
	if code := post(claim, map[string]any{"done": ok, "extra": true}); code != http.StatusBadRequest {
		t.Errorf("an unknown field: status %d", code)
	}
	if results, _, _ := q.Results(); len(results) != 0 {
		t.Fatalf("%d reports taken from refused requests", len(results))
	}
	if entries, _ := os.ReadDir(outputs); len(entries) != 0 {
		t.Fatalf("outputs kept for refused requests: %v", entries)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/claim", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d", rec.Code)
	}
}

func TestAReportIsCheckedBeforeItCostsAnything(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	h := &Server{Queue: q, Outputs: t.TempDir()}
	for name, claim := range map[string]string{
		"not a claim":   "../../x.json",
		"never claimed": "00000000000000000001-kw-1.json",
	} {
		body := &countingBody{r: strings.NewReader(strings.Repeat("x", 1<<20))}
		req := httptest.NewRequest(http.MethodPost, "/v1/finish/"+claim, nil)
		req.Body = body
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK || body.read != 0 {
			t.Errorf("%s: status %d after reading %d bytes; want a refusal, unread", name, rec.Code, body.read)
		}
	}
	// One report at a time.
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, _ := q.Claim()
	h.finishing.Lock()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/finish/"+claim, strings.NewReader(`{}`)))
	h.finishing.Unlock()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("a second report at once: status %d, want 503", rec.Code)
	}
}

func TestTheWorkerSendsNoLinks(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("SENTINEL-the-worker-user-can-read"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A patch that is a link to a file outside isn't sent.
	out := workerOutputs(t, "KW-1")
	if err := os.Remove(filepath.Join(out, "change.patch")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out, "change.patch")); err != nil {
		t.Fatal(err)
	}
	files, err := reportFiles(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name == "change.patch" || strings.Contains(string(f.Data), "SENTINEL") {
			t.Fatalf("sent %s through a link", f.Name)
		}
	}
	// A result that is a link fails the files.
	if err := os.Remove(filepath.Join(out, "result.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(out, "result.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := reportFiles(out); err == nil {
		t.Fatal("a result that is a link was sent")
	}
	// A logs directory that leads out sends nothing from there.
	out = workerOutputs(t, "KW-1")
	os.RemoveAll(filepath.Join(out, "logs"))
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(out, "logs")); err != nil {
		t.Fatal(err)
	}
	files, err = reportFiles(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "logs/") {
			t.Fatalf("sent %s from a linked directory", f.Name)
		}
	}
}

func TestTheWorkerHandsOverTheEndOfTheCheckThatFailed(t *testing.T) {
	// failing writes outputs whose last round's check named check failed,
	// after one that passed, with log as its log, and with a patch and a
	// review.
	failing := func(check string, log []byte) string {
		t.Helper()
		out := workerOutputs(t, "KW-1")
		res := task.Result{TaskID: "KW-1", Outcome: task.NeedsHuman, Patch: "change.patch", Rounds: []task.Round{
			{N: 1, Checks: []task.CheckResult{{Name: "build", OK: false, Log: "logs/round-1-build.log"}}},
			{N: 2, Checks: []task.CheckResult{{Name: "build", OK: true, Log: "logs/round-2-build.log"}, {Name: check, Log: "logs/round-2-" + check + ".log"}},
				Review: &task.Review{Log: "review-1.ndjson"}},
		}}
		b, _ := json.Marshal(res)
		for name, body := range map[string][]byte{"result.json": b, "logs/round-1-build.log": []byte("an earlier round"),
			"logs/round-2-build.log": []byte("built"), "logs/round-2-" + check + ".log": log} {
			if err := os.WriteFile(filepath.Join(out, filepath.FromSlash(name)), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	sent := func(out string) map[string][]byte {
		t.Helper()
		files, err := reportFiles(out)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string][]byte{}
		for _, f := range files {
			m[f.Name] = f.Data
		}
		return m
	}
	// Its end, at most maxTailFile, and no other check's log.
	log := append(bytes.Repeat([]byte("x"), maxTailFile), "\nFAIL: the end"...)
	got := sent(failing("test", log))
	if tail := got["logs/round-2-test.log"]; len(tail) != maxTailFile || !bytes.HasSuffix(tail, []byte("FAIL: the end")) {
		t.Fatalf("sent %d bytes of the failing check's log, ending %q", len(tail), tail[max(0, len(tail)-20):])
	}
	for _, name := range []string{"logs/round-1-build.log", "logs/round-2-build.log"} {
		if _, ok := got[name]; ok {
			t.Errorf("sent %s, which isn't the last round's failing check's", name)
		}
	}
	if len(got) != maxFiles {
		t.Errorf("sent %v; want the result, the patch, the review's log and the check's", slices.Collect(maps.Keys(got)))
	}
	// A check whose name a report can't carry sends no log, and the rest
	// still goes.
	if got := sent(failing("Unit_Tests", []byte("FAIL"))); len(got) != 3 {
		t.Errorf("sent %v", slices.Collect(maps.Keys(got)))
	}
	// Nor a log that is a link.
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("SENTINEL"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := failing("test", nil)
	link := filepath.Join(out, "logs", "round-2-test.log")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent(out)["logs/round-2-test.log"]; ok {
		t.Error("sent a check's log through a link")
	}
}

func TestAReportWhoseFilesCantBeSentStillClosesTheClaim(t *testing.T) {
	q, _, sock := serve(t)
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	remote := Remote{Socket: sock}
	_, claim, _, err := remote.Claim()
	if err != nil {
		t.Fatal(err)
	}
	out := workerOutputs(t, "KW-1")
	if err := os.WriteFile(filepath.Join(out, "result.json"), make([]byte, maxResultFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := remote.Finish(claim, Done{TaskID: "KW-1", Outcome: task.ReadyForPR}, out); err != nil {
		t.Fatal(err)
	}
	results, _, _ := q.Results()
	if len(results) != 1 || results[0].Outcome != task.Failed || !strings.Contains(results[0].Reason, "couldn't hand over") {
		t.Fatalf("Results() = %+v; the claim must close, as a failure", results)
	}
}

func TestAnUnusableSocketPlaceIsRefused(t *testing.T) {
	group, _ := aGroup(t)
	dir := shortDir(t)
	me, _ := user.Current()
	primary, _ := user.LookupGroupId(me.Gid)
	for name, g := range map[string]string{"no group": "", "an unknown group": "no-such-group-agy", "staff": "staff", "the user's own primary group": primary.Name} {
		if _, err := ListenUnix(filepath.Join(dir, "s", "a.sock"), g); err == nil {
			t.Errorf("%s: a socket was made", name)
		}
	}
	// The socket's directory must go in one that exists.
	if _, err := ListenUnix(filepath.Join(dir, "missing", "s", "a.sock"), group); err == nil {
		t.Error("a socket was made in a directory that doesn't exist")
	}
	// An existing directory isn't made into a socket directory: it is left as it was.
	existing := filepath.Join(dir, "existing")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(existing, 0o755)
	if _, err := ListenUnix(filepath.Join(existing, "a.sock"), group); err == nil {
		t.Error("a socket was made in a directory this didn't make")
	}
	if mode, _ := owner(t, existing); mode.Perm() != 0o755 {
		t.Errorf("the existing directory became %v", mode)
	}
	// Nor under one another user could change.
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	if _, err := ListenUnix(filepath.Join(open, "s", "a.sock"), group); err == nil {
		t.Error("a socket was made under a directory anyone may write")
	}
	// A file in the socket's place is never removed; a socket this user left is replaced.
	sock := filepath.Join(dir, "s", "b.sock")
	ln, err := ListenUnix(sock, group)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*limited).Listener.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if ln, err = ListenUnix(sock, group); err != nil {
		t.Fatalf("a stale socket wasn't replaced: %v", err)
	}
	ln.Close()
	file := filepath.Join(dir, "s", "c.sock")
	if err := os.WriteFile(file, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(file, group); err == nil {
		t.Error("a regular file was taken for an old socket")
	}
}

func TestOnlySoManyConnectionsAtOnce(t *testing.T) {
	_, _, sock := serve(t)
	var conns []net.Conn
	for i := 0; i < maxConns; i++ {
		c, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	// Every slot is held: the next request waits.
	done := make(chan error, 1)
	go func() {
		_, err := Remote{Socket: sock}.Requeue()
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("a request was served past the cap")
	case <-time.After(300 * time.Millisecond):
	}
	conns[0].Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a freed slot wasn't used")
	}
	for _, c := range conns[1:] {
		c.Close()
	}
}
