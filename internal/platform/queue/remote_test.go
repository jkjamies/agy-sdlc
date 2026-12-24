package queue

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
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
	if want := (layout.Layout{State: outputs}).For("KW-1").Out; out != want {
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
		"too many files":     {claim, finishRequest{Done: ok, Files: slices.Repeat([]File{result}, maxReportFiles+1)}},
		"a big check's log":  {claim, finishRequest{Done: ok, Files: []File{result, {Name: "logs/round-1-test.log", Data: make([]byte, maxTailFile+1)}}}},
		"a big step log":     {claim, finishRequest{Done: ok, Files: []File{result, {Name: "logs/agent-1.steps.log", Data: make([]byte, maxTailFile+1)}}}},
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

	// When no check failed on a non-publishable run, the agent's step log tail
	// goes in the fourth slot instead; on a publishable run it stays behind.
	stepOut := workerOutputs(t, "KW-1")
	stepLog := append(bytes.Repeat([]byte("s"), maxTailFile), "\n[+1200.0s] result stalled=20m0s\n"...)
	if err := os.WriteFile(filepath.Join(stepOut, "logs", "agent-1.steps.log"), stepLog, 0o600); err != nil {
		t.Fatal(err)
	}
	stalledRes, _ := json.Marshal(task.Result{
		TaskID: "KW-1", Outcome: task.Failed, Reason: "agy stalled",
		Rounds: []task.Round{{N: 1, AgentLog: "logs/agent-1.steps.log"}},
	})
	if err := os.WriteFile(filepath.Join(stepOut, "result.json"), stalledRes, 0o600); err != nil {
		t.Fatal(err)
	}
	gotSteps := sent(stepOut)["logs/agent-1.steps.log"]
	if len(gotSteps) != maxTailFile || !bytes.HasSuffix(gotSteps, []byte("stalled=20m0s\n")) {
		t.Fatalf("sent %d bytes of step log, ending %q", len(gotSteps), gotSteps[max(0, len(gotSteps)-30):])
	}
	readyRes, _ := json.Marshal(task.Result{
		TaskID: "KW-1", Outcome: task.ReadyForPR,
		Rounds: []task.Round{{N: 1, AgentLog: "logs/agent-1.steps.log"}},
	})
	if err := os.WriteFile(filepath.Join(stepOut, "result.json"), readyRes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent(stepOut)["logs/agent-1.steps.log"]; ok {
		t.Error("sent step log for a publishable run")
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
	badGroups := map[string]string{"no group": "", "an unknown group": "no-such-group-agy", "staff": "staff"}
	if primary, err := user.LookupGroupId(me.Gid); err == nil {
		badGroups["the user's own primary group"] = primary.Name
	}
	for name, g := range badGroups {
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
	if maxConns != 16 {
		t.Fatalf("maxConns = %d; want 16 for up to 8 concurrent worker slots", maxConns)
	}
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

func TestStatusErrorIDAndPause(t *testing.T) {
	se := &StatusError{Code: http.StatusBadRequest, Msg: "bad"}
	if !strings.Contains(se.Error(), "400") || !se.Refused() {
		t.Fatalf("StatusError = %q, refused=%v", se.Error(), se.Refused())
	}
	if got := idOf("bad"); got != "" {
		t.Fatalf("idOf(bad) = %q, want empty", got)
	}
	if err := (Dir{Root: t.TempDir()}).Pause(); err != nil {
		t.Fatal(err)
	}
}

func TestEightWorkerSlotsShareTheSocketWithoutContention(t *testing.T) {
	q, _, sock := serve(t)
	const slots = 8
	outs := make(map[string]string, slots)
	for i := 1; i <= slots; i++ {
		id := "KW-" + strconv.Itoa(i)
		outs[id] = workerOutputs(t, id)
		if err := q.Push(task.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	remote := Remote{Socket: sock}
	errs := make(chan error, slots)
	start := make(chan struct{})
	var ready, wg sync.WaitGroup
	ready.Add(slots)
	go func() {
		ready.Wait()
		close(start)
	}()
	for range slots {
		wg.Go(func() {
			it, claim, ok, err := remote.Claim()
			if err != nil || !ok {
				ready.Done()
				errs <- err
				return
			}
			if _, err := remote.Cancelled(claim); err != nil {
				ready.Done()
				errs <- err
				return
			}
			ready.Done()
			<-start
			errs <- remote.Finish(claim, Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "ok"}, outs[it.Task.ID])
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent socket worker failed: %v", err)
		}
	}
	results, _, err := q.Results()
	if err != nil || len(results) != slots {
		t.Fatalf("Results() = %d items, %v; want %d", len(results), err, slots)
	}
	if err := q.Push(task.Task{ID: "KW-9"}); err != nil {
		t.Fatal(err)
	}
	locked := Remote{Socket: sock, Lock: &sync.Mutex{}}
	it, claim, ok, err := locked.Claim()
	if err != nil || !ok {
		t.Fatalf("locked.Claim() = %v, %v", ok, err)
	}
	if err := locked.Finish(claim, Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "ok"}, workerOutputs(t, it.Task.ID)); err != nil {
		t.Fatalf("locked.Finish() = %v", err)
	}
}

func TestRemoteFinishPreservesSavedOutputsForResumedReportWithoutReplacement(t *testing.T) {
	q := Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	sock := filepath.Join(shortDir(t), "worker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&Server{Queue: q, Outputs: outputs}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	remote := Remote{Socket: sock}

	// Seed an initial checkpoint in the orchestrator's outputs via a normal run.
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim1, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(1) = %v, %v", ok, err)
	}
	seedDir := t.TempDir()
	seedRes, err := json.Marshal(task.Result{
		TaskID: "KW-1", Outcome: task.NeedsHuman, Reason: "stopped at round cap", Patch: "change.patch",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, "result.json"), seedRes, 0o600); err != nil {
		t.Fatal(err)
	}
	const savedPatch = "diff --git a/saved.txt b/saved.txt\nnew file mode 100644\n--- /dev/null\n+++ b/saved.txt\n@@ -0,0 +1 @@\n+saved\n"
	if err := os.WriteFile(filepath.Join(seedDir, "change.patch"), []byte(savedPatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := remote.Finish(claim1, Done{TaskID: "KW-1", Outcome: task.NeedsHuman, Reason: "stopped at round cap"}, seedDir); err != nil {
		t.Fatalf("Finish(seed) = %v", err)
	}
	_, names, err := q.Results()
	if err != nil || len(names) != 1 {
		t.Fatalf("Results(seed) = %v, %v", names, err)
	}
	if err := q.Ack(names[0]); err != nil {
		t.Fatal(err)
	}

	// Resumed attempt fails before writing a replacement checkpoint: KeepOutputs
	// preserves the orchestrator's saved result.json and change.patch.
	if err := q.Push(task.Task{ID: "KW-1", Resume: true}); err != nil {
		t.Fatal(err)
	}
	_, claim2, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(2) = %v, %v", ok, err)
	}
	// Refusal checks on KeepOutputs before accepting the valid report:
	// 1. Publishable outcome may not keep prior outputs.
	err = remote.Finish(claim2, Done{TaskID: "KW-1", Outcome: task.ReadyForPR, Reason: "forged", KeepOutputs: true}, "")
	if !Refused(err) || !strings.Contains(err.Error(), "publishable report must bring its outputs") {
		t.Fatalf("Finish(publishable KeepOutputs) = %v", err)
	}
	// 2. KeepOutputs report may not send files alongside it.
	_, err = remote.call("/v1/finish/"+claim2, finishRequest{
		Done:  Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "err", KeepOutputs: true},
		Files: []File{{Name: "result.json", Data: []byte(`{}`)}},
	}, &struct {
		OK bool `json:"ok"`
	}{})
	if !Refused(err) || !strings.Contains(err.Error(), "brings no files") {
		t.Fatalf("Finish(KeepOutputs with files) = %v", err)
	}
	// 3. Valid resumed failure with KeepOutputs and empty out preserves outputs.
	if err := remote.Finish(claim2, Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "all 8 agent slots are busy", KeepOutputs: true}, ""); err != nil {
		t.Fatalf("Finish(resumed KeepOutputs) = %v", err)
	}
	keptPatch, err := os.ReadFile(filepath.Join(outputs, "kw-1", "out", "change.patch"))
	if err != nil || string(keptPatch) != savedPatch {
		t.Fatalf("preserved patch = %q, %v; want %q", keptPatch, err, savedPatch)
	}
	keptRes, err := os.ReadFile(filepath.Join(outputs, "kw-1", "out", "result.json"))
	if err != nil || string(keptRes) != string(seedRes) {
		t.Fatalf("preserved result.json = %q, %v", keptRes, err)
	}
	results, names, err := q.Results()
	if err != nil || len(results) != 1 || !results[0].KeepOutputs || results[0].Outcome != task.Failed {
		t.Fatalf("Results(resumed) = %+v, %v", results, err)
	}
	if err := q.Ack(names[0]); err != nil {
		t.Fatal(err)
	}

	// 4. Non-resumed task (Retry) is refused if it asks to KeepOutputs, and a
	//    normal empty-output failure clears the stale outputs as before.
	if err := q.Push(task.Task{ID: "KW-1", Resume: false}); err != nil {
		t.Fatal(err)
	}
	_, claim3, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(3) = %v, %v", ok, err)
	}
	err = remote.Finish(claim3, Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "forged", KeepOutputs: true}, "")
	if !Refused(err) || !strings.Contains(err.Error(), "only a resumed task may keep prior outputs") {
		t.Fatalf("Finish(non-resumed KeepOutputs) = %v", err)
	}
	if err := remote.Finish(claim3, Done{TaskID: "KW-1", Outcome: task.Failed, Reason: "failed fresh"}, ""); err != nil {
		t.Fatalf("Finish(fresh empty) = %v", err)
	}
	if _, err := os.Stat(filepath.Join(outputs, "kw-1", "out", "change.patch")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("non-resumed empty failure kept stale change.patch: %v", err)
	}

	// 5. Unreadable claim file on KeepOutputs fails closed without touching outputs.
	if err := q.Push(task.Task{ID: "KW-2", Resume: true}); err != nil {
		t.Fatal(err)
	}
	_, claim4, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(4) = %v, %v", ok, err)
	}
	if err := os.WriteFile(filepath.Join(q.Root, "claimed", claim4), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = remote.Finish(claim4, Done{TaskID: "KW-2", Outcome: task.Failed, Reason: "err", KeepOutputs: true}, "")
	if err == nil || Refused(err) || !strings.Contains(err.Error(), "can't read the claim") {
		t.Fatalf("Finish(unreadable claim KeepOutputs) = %v", err)
	}
}

func TestRemoteFinishSendsNewestNonEmptyReviewLog(t *testing.T) {
	q := Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	sock := filepath.Join(shortDir(t), "worker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&Server{Queue: q, Outputs: outputs}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	remote := Remote{Socket: sock}

	writeWorkerRun := func(t *testing.T, id string, rounds []task.Round, logs map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
			t.Fatal(err)
		}
		rawRes, err := json.Marshal(task.Result{
			TaskID:  id,
			Outcome: task.ReadyForPR,
			Reason:  "ok",
			Patch:   "change.patch",
			Rounds:  rounds,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "result.json"), rawRes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "change.patch"), []byte("diff --git a/a b/a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, body := range logs {
			if err := os.WriteFile(filepath.Join(dir, "logs", name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	// 1. After an unchanged-tree settlement round (Review == nil) or empty Log,
	//    Finish sends the newest earlier round's non-empty review log.
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim1, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(1) = %v, %v", ok, err)
	}
	const r1Log = "{\"type\":\"finding\",\"severity\":\"minor\",\"fileName\":\"a.go\",\"title\":\"nit\"}\n"
	out1 := writeWorkerRun(t, "KW-1", []task.Round{
		{N: 1, Review: &task.Review{Log: "logs/review-1.ndjson"}},
		{N: 2, Review: &task.Review{}},
		{N: 3},
	}, map[string]string{"review-1.ndjson": r1Log})
	if err := remote.Finish(claim1, Done{TaskID: "KW-1", Outcome: task.ReadyForPR, Reason: "ok"}, out1); err != nil {
		t.Fatalf("Finish(settled) = %v", err)
	}
	gotR1, err := os.ReadFile(filepath.Join(outputs, "kw-1", "out", "logs", "review-1.ndjson"))
	if err != nil || string(gotR1) != r1Log {
		t.Fatalf("settled review log = %q, %v; want %q", gotR1, err, r1Log)
	}

	// 2. When multiple rounds ran reviews, only the newest non-empty review log is sent.
	if err := q.Push(task.Task{ID: "KW-2"}); err != nil {
		t.Fatal(err)
	}
	_, claim2, ok, err := remote.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(2) = %v, %v", ok, err)
	}
	const r2Log = "{\"type\":\"complete\",\"status\":\"review_completed\",\"findings\":0}\n"
	out2 := writeWorkerRun(t, "KW-2", []task.Round{
		{N: 1, Review: &task.Review{Log: "logs/review-1.ndjson"}},
		{N: 2, Review: &task.Review{Log: "logs/review-2.ndjson"}},
	}, map[string]string{
		"review-1.ndjson": r1Log,
		"review-2.ndjson": r2Log,
	})
	if err := remote.Finish(claim2, Done{TaskID: "KW-2", Outcome: task.ReadyForPR, Reason: "ok"}, out2); err != nil {
		t.Fatalf("Finish(multi-review) = %v", err)
	}
	gotR2, err := os.ReadFile(filepath.Join(outputs, "kw-2", "out", "logs", "review-2.ndjson"))
	if err != nil || string(gotR2) != r2Log {
		t.Fatalf("newest review log = %q, %v; want %q", gotR2, err, r2Log)
	}
	if _, err := os.Stat(filepath.Join(outputs, "kw-2", "out", "logs", "review-1.ndjson")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("older review-1.ndjson unexpectedly sent: %v", err)
	}
}

func TestServerKeepPreservesAndCapsArchivedPasses(t *testing.T) {
	q := Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	srv := &Server{Queue: q, Outputs: outputs}
	postFinish := func(claim string, req finishRequest) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/finish/"+claim, bytes.NewReader(raw))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Successful finish archives each completed pass once and caps at maxArchivedPasses.
	for i := 1; i <= maxArchivedPasses+2; i++ {
		if err := q.Push(task.Task{ID: "KW-9"}); err != nil {
			t.Fatal(err)
		}
		_, claim, ok, err := q.Claim()
		if err != nil || !ok {
			t.Fatalf("Claim(%d) = %v, %v", i, ok, err)
		}
		w := postFinish(claim, finishRequest{
			Done: Done{TaskID: "KW-9", Outcome: task.Failed, Reason: "failed"},
			Files: []File{
				{Name: "result.json", Data: []byte(`{"task_id":"kw-9","outcome":"failed"}` + "\n")},
				{Name: "logs/round-1-test.log", Data: []byte("pass " + strconv.Itoa(i) + "\n")},
			},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("finish(%d) = %d %s", i, w.Code, w.Body.String())
		}
		_, names, err := q.Results()
		if err != nil || len(names) != 1 {
			t.Fatalf("Results(%d) = %v, %v", i, names, err)
		}
		if err := q.Ack(names[0]); err != nil {
			t.Fatal(err)
		}
	}
	attemptsDir := filepath.Join(outputs, "kw-9", "attempts")
	entries, err := os.ReadDir(attemptsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxArchivedPasses {
		t.Fatalf("remote archived passes = %d, want %d", len(entries), maxArchivedPasses)
	}
	if _, err := os.Stat(filepath.Join(attemptsDir, "0001")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("oldest remote pass 0001 not pruned: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(attemptsDir, "0012", "logs", "round-1-test.log"))
	if err != nil || string(got) != "pass 12\n" {
		t.Fatalf("newest archived log = %q, %v", got, err)
	}

	// Failed Queue.Finish archives nothing even across resends; a subsequent success archives once.
	if err := q.Push(task.Task{ID: "KW-10"}); err != nil {
		t.Fatal(err)
	}
	_, claimFail, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(KW-10) = %v, %v", ok, err)
	}
	doneBlocker := filepath.Join(q.Root, "done", claimFail)
	if err := os.MkdirAll(doneBlocker, 0o700); err != nil {
		t.Fatal(err)
	}
	failReq := finishRequest{
		Done: Done{TaskID: "KW-10", Outcome: task.Failed, Reason: "failed"},
		Files: []File{
			{Name: "result.json", Data: []byte(`{"task_id":"kw-10","outcome":"failed"}` + "\n")},
		},
	}
	for range 2 {
		if w := postFinish(claimFail, failReq); w.Code != http.StatusConflict {
			t.Fatalf("finish with blocked done path = %d %s, want 409", w.Code, w.Body.String())
		}
	}
	if _, err := os.Stat(filepath.Join(outputs, "kw-10", "attempts")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed Queue.Finish created archive: %v", err)
	}
	if err := os.Remove(doneBlocker); err != nil {
		t.Fatal(err)
	}
	if w := postFinish(claimFail, failReq); w.Code != http.StatusOK {
		t.Fatalf("retry finish after unblocking done path = %d %s", w.Code, w.Body.String())
	}
	kw10Entries, err := os.ReadDir(filepath.Join(outputs, "kw-10", "attempts"))
	if err != nil || len(kw10Entries) != 1 || kw10Entries[0].Name() != "0001" {
		t.Fatalf("KW-10 attempts after single retired finish = %v, %v; want [0001]", kw10Entries, err)
	}

	// Duplicate result.json entries archive the last entry matching what keep retains in out/result.json.
	if err := q.Push(task.Task{ID: "KW-11"}); err != nil {
		t.Fatal(err)
	}
	_, claimDup, ok, err := q.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(KW-11) = %v, %v", ok, err)
	}
	firstRes := []byte(`{"task_id":"kw-11","outcome":"failed","reason":"first"}` + "\n")
	lastRes := []byte(`{"task_id":"kw-11","outcome":"needs_human","reason":"last"}` + "\n")
	wDup := postFinish(claimDup, finishRequest{
		Done: Done{TaskID: "KW-11", Outcome: task.NeedsHuman, Reason: "last"},
		Files: []File{
			{Name: "result.json", Data: firstRes},
			{Name: "result.json", Data: lastRes},
		},
	})
	if wDup.Code != http.StatusOK {
		t.Fatalf("finish(duplicate result.json) = %d %s", wDup.Code, wDup.Body.String())
	}
	keptRes, err := os.ReadFile(filepath.Join(outputs, "kw-11", "out", "result.json"))
	if err != nil || !bytes.Equal(keptRes, lastRes) {
		t.Fatalf("out/result.json = %q, %v; want %q", keptRes, err, lastRes)
	}
	archRes, err := os.ReadFile(filepath.Join(outputs, "kw-11", "attempts", "0001", "result.json"))
	if err != nil || !bytes.Equal(archRes, lastRes) {
		t.Fatalf("archived result.json = %q, %v; want %q", archRes, err, lastRes)
	}

	// Non-numeric and zero entries in attempts/ are ignored; keep preserves attempts without archiving, and archiveRemotePass without result.json is a no-op.
	for _, extra := range []string{"notes", "0"} {
		if err := os.MkdirAll(filepath.Join(attemptsDir, extra), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.keep("kw-9", []File{{Name: "change.patch", Data: []byte("diff\n")}}); err != nil {
		t.Fatalf("keep without result.json = %v", err)
	}
	archiveRemotePass(filepath.Join(outputs, "kw-9"), []File{{Name: "change.patch", Data: []byte("diff\n")}})
	if _, ok := parseAttemptNumber(""); ok {
		t.Fatal("parseAttemptNumber empty = true")
	}
	if _, ok := parseAttemptNumber("0"); ok {
		t.Fatal("parseAttemptNumber 0 = true")
	}
	if _, ok := parseAttemptNumber("abc"); ok {
		t.Fatal("parseAttemptNumber abc = true")
	}
	pruneRemoteAttempts(filepath.Join(outputs, "missing-attempts"), maxArchivedPasses)
	pruneRemoteAttempts(attemptsDir, maxArchivedPasses)
}

func TestRemoteAttachmentFetch(t *testing.T) {
	group, _ := aGroup(t)
	q := Dir{Root: t.TempDir(), Lock: &sync.Mutex{}}
	outputs := t.TempDir()
	ctxRoot := t.TempDir()
	sock := filepath.Join(shortDir(t), "sock", "worker.sock")
	ln, err := ListenUnix(sock, group)
	if err != nil {
		t.Fatal(err)
	}
	srv := (&Server{Queue: q, Outputs: outputs, ContextRoot: ctxRoot}).HTTPServer()
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	sha := strings.Repeat("c", 64)
	attName := "cccccccccccc-shot.png"
	attDir := filepath.Join(ctxRoot, "kw-1", "attachments")
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := []byte("PNGDATA-1234567890")
	if err := os.WriteFile(filepath.Join(attDir, attName), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, "unlisted.png"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkName := "dddddddddddd-link.png"
	_ = os.Symlink("/etc/passwd", filepath.Join(attDir, linkName))

	tk := task.Task{
		ID:      "r-pr1-r1",
		Kind:    task.KindResolve,
		Repo:    "r",
		BaseRef: "main",
		Ticket:  task.Ticket{Title: "x"},
		PR: &task.PullRequest{
			Number: 1, HeadRef: "agy/x", HeadSHA: strings.Repeat("a", 40), Round: 1,
			Threads: []task.Thread{{ID: "T1", CommentID: 1, Asks: []task.Ask{{Body: "fix"}}}},
		},
		Context: &ctxbundle.Bundle{
			Version:  1,
			RecordID: "KW-1",
			Attachments: []ctxbundle.Attachment{
				{Name: attName, Kind: "image", Size: int64(len(payload)), SHA256: sha},
				{Name: linkName, Kind: "image", Size: 10, SHA256: strings.Repeat("d", 64)},
			},
		},
	}
	if err := q.Push(tk); err != nil {
		t.Fatal(err)
	}
	rem := Remote{Socket: sock}
	_, claim, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim = %v, %v", ok, err)
	}
	dst := filepath.Join(t.TempDir(), attName)
	if err := rem.FetchAttachment(claim, attName, dst, 1024); err != nil {
		t.Fatalf("FetchAttachment = %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("fetched = %q, %v; want %q", got, err, payload)
	}
	if err := rem.FetchAttachment(claim, attName, filepath.Join(t.TempDir(), "small.png"), 4); err == nil {
		t.Fatal("FetchAttachment exceeded maxBytes without error")
	}
	if err := rem.FetchAttachment(claim, "unlisted.png", filepath.Join(t.TempDir(), "u.png"), 1024); !Refused(err) {
		t.Fatalf("FetchAttachment(unlisted) = %v, want Refused", err)
	}
	if err := rem.FetchAttachment(claim, linkName, filepath.Join(t.TempDir(), "l.png"), 1024); !Refused(err) {
		t.Fatalf("FetchAttachment(symlink) = %v, want Refused", err)
	}
	if err := rem.FetchAttachment("00000000000000000001-missing.json", attName, filepath.Join(t.TempDir(), "m.png"), 1024); !Refused(err) {
		t.Fatalf("FetchAttachment(unclaimed) = %v, want Refused", err)
	}
	if err := rem.FetchAttachment(claim, "INVALID", filepath.Join(t.TempDir(), "bad.png"), 1024); err == nil {
		t.Fatal("FetchAttachment accepted invalid attachment name")
	}
	if err := rem.FetchAttachment("bad/claim", attName, filepath.Join(t.TempDir(), "badc.png"), 1024); err == nil {
		t.Fatal("FetchAttachment accepted invalid claim name")
	}
	// GET on attachment route returns 405 Method Not Allowed via raw socket HTTP client.
	if err := rem.FetchAttachment(claim, "missing.png", filepath.Join(t.TempDir(), "neg.png"), 1024); !Refused(err) {
		t.Fatalf("FetchAttachment(missing manifest entry) = %v, want Refused", err)
	}
	if err := rem.FetchAttachment(claim, attName, filepath.Join(t.TempDir(), "defaultcap.png"), 0); err != nil {
		t.Fatalf("FetchAttachment(maxBytes=0 default): %v", err)
	}
	if err := rem.FetchAttachment(claim, attName, filepath.Join(t.TempDir(), "no-dir", "att.png"), 1024); err == nil {
		t.Fatal("FetchAttachment succeeded into missing directory")
	}
	if err := (Remote{Socket: filepath.Join(t.TempDir(), "missing.sock")}).FetchAttachment(claim, attName, filepath.Join(t.TempDir(), "x.png"), 1024); err == nil {
		t.Fatal("FetchAttachment succeeded against missing socket")
	}
	// Server.attachment guards directly via HTTP handler: invalid path, missing ContextRoot, missing file dir.
	recBad := httptest.NewRecorder()
	(&Server{Queue: q}).attachment(recBad, httptest.NewRequest(http.MethodPost, "/v1/attachment/bad", nil), "bad")
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("attachment(bad) = %d, want 400", recBad.Code)
	}
	recNoRoot := httptest.NewRecorder()
	(&Server{Queue: q}).attachment(recNoRoot, httptest.NewRequest(http.MethodPost, "/v1/attachment/"+claim+"/"+attName, nil), claim+"/"+attName)
	if recNoRoot.Code != http.StatusNotFound {
		t.Fatalf("attachment(no ContextRoot) = %d, want 404", recNoRoot.Code)
	}
	recNoDir := httptest.NewRecorder()
	(&Server{Queue: q, ContextRoot: t.TempDir()}).attachment(recNoDir, httptest.NewRequest(http.MethodPost, "/v1/attachment/"+claim+"/"+attName, nil), claim+"/"+attName)
	if recNoDir.Code != http.StatusNotFound {
		t.Fatalf("attachment(missing att dir) = %d, want 404", recNoDir.Code)
	}
	// Task without Context and server without ContextRoot both fail closed cleanly.
	noCtxTask := task.Task{ID: "KW-NOCTX", Kind: task.KindNew, Repo: "r", BaseRef: "main", Ticket: task.Ticket{Source: "jira", Key: "KW-NOCTX", Title: "no ctx"}}
	if err := q.Push(noCtxTask); err != nil {
		t.Fatal(err)
	}
	_, noCtxClaim, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(noctx): ok=%v err=%v", ok, err)
	}
	if err := rem.FetchAttachment(noCtxClaim, attName, filepath.Join(t.TempDir(), "nc.png"), 1024); !Refused(err) {
		t.Fatalf("FetchAttachment(no context) = %v, want Refused", err)
	}
}

func TestFinishShipsAndArchivesVerifyArtifacts(t *testing.T) {
	q, outs, sock := serve(t)
	if err := q.Push(task.Task{ID: "UI-SHIP", Kind: task.KindNew, Repo: "r", BaseRef: "main"}); err != nil {
		t.Fatal(err)
	}
	rem := Remote{Socket: sock}
	it, claim, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim: ok=%v err=%v", ok, err)
	}
	out := t.TempDir()
	verifyDir := filepath.Join(out, "verify")
	if err := os.MkdirAll(verifyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "verification.json"), []byte(`{"status":"passed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "after.png"), []byte("\x89PNG\r\n\x1a\npng"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verifyDir, "login.yaml"), []byte("appId: com.example\n---\n- launchApp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shots := []uiverify.ScreenshotMeta{{Path: "after.png"}, {Path: "../escape.png"}, {Path: "BAD!NAME.png"}}
	for i := range 12 {
		name := fmt.Sprintf("shot-%02d.png", i)
		if err := os.WriteFile(filepath.Join(verifyDir, name), []byte("\x89PNG\r\n\x1a\npng"), 0o600); err != nil {
			t.Fatal(err)
		}
		shots = append(shots, uiverify.ScreenshotMeta{Path: name})
	}
	res := task.Result{
		TaskID:  it.Task.ID,
		Outcome: task.ReadyForPR,
		UIVerification: &uiverify.Result{
			Status: uiverify.StatusPassed,
			Artifacts: uiverify.ArtifactManifest{
				Screenshots: shots,
				Flows:       []string{"login.yaml"},
			},
		},
	}
	raw, _ := json.Marshal(res)
	if err := os.WriteFile(filepath.Join(out, layout.ResultFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rem.Finish(claim, Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "ok"}, out); err != nil {
		t.Fatalf("Finish = %v", err)
	}
	for _, rel := range []string{"out/verify/verification.json", "out/verify/after.png", "attempts/0001/verify/after.png"} {
		if _, err := os.Stat(filepath.Join(outs, strings.ToLower(it.Task.ID), filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected shipped file %s: %v", rel, err)
		}
	}

	// Enforce core-file and verification-file caps separately even when total <= maxReportFiles.
	if err := q.Push(task.Task{ID: "UI-LIMITS", Kind: task.KindNew, Repo: "r", BaseRef: "main"}); err != nil {
		t.Fatal(err)
	}
	_, claim2, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(limits): ok=%v err=%v", ok, err)
	}
	tooManyVerify := []File{{Name: layout.ResultFile, Data: []byte(`{}`)}}
	for i := range maxVerifyFiles + 1 {
		tooManyVerify = append(tooManyVerify, File{Name: fmt.Sprintf("verify/shot-%02d.png", i), Data: []byte("png")})
	}
	_, err = rem.call("/v1/finish/"+claim2, finishRequest{
		Done:  Done{TaskID: "UI-LIMITS", Outcome: task.ReadyForPR, Reason: "ok"},
		Files: tooManyVerify,
	}, &struct {
		OK bool `json:"ok"`
	}{})
	if !Refused(err) || !strings.Contains(err.Error(), "verification files") {
		t.Fatalf("Finish(11 verify files) = %v, want Refused verification files limit", err)
	}

	tooManyCore := make([]File, 0, maxFiles+1)
	for i := range maxFiles + 1 {
		tooManyCore = append(tooManyCore, File{Name: fmt.Sprintf("logs/extra-%d.log", i), Data: []byte("log")})
	}
	_, err = rem.call("/v1/finish/"+claim2, finishRequest{
		Done:  Done{TaskID: "UI-LIMITS", Outcome: task.ReadyForPR, Reason: "ok"},
		Files: tooManyCore,
	}, &struct {
		OK bool `json:"ok"`
	}{})
	if !Refused(err) || !strings.Contains(err.Error(), "core files") {
		t.Fatalf("Finish(5 core files) = %v, want Refused core files limit", err)
	}
}

func TestFinishShipsAndArchivesReproArtifacts(t *testing.T) {
	q, outs, sock := serve(t)
	if err := q.Push(task.Task{ID: "UI-REPRO-1", Kind: task.KindRepro, Repo: "r", BaseRef: "main"}); err != nil {
		t.Fatal(err)
	}
	rem := Remote{Socket: sock}
	it, claim, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim: ok=%v err=%v", ok, err)
	}
	out := t.TempDir()
	reproDir := filepath.Join(out, "repro")
	if err := os.MkdirAll(reproDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproDir, "repro.json"), []byte(`{"status":"reproduced"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproDir, "repro.yaml"), []byte("appId: com.example\n---\n- launchApp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bigShot := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte("a"), 5<<20)...)
	if err := os.WriteFile(filepath.Join(reproDir, "after.png"), bigShot, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reproDir, "recording.mp4"), []byte("\x00\x00\x00\x18ftypisom"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := task.Result{
		TaskID:  it.Task.ID,
		Outcome: task.ReadyForPR,
		Repro: &uiverify.ReproResult{
			Status:   uiverify.ReproStatusReproduced,
			FlowPath: "repro.yaml",
			Artifacts: uiverify.ArtifactManifest{
				Screenshots: []uiverify.ScreenshotMeta{{Path: "after.png"}, {Path: "../escape.png"}},
				Flows:       []string{"repro.yaml"},
				Video:       "recording.mp4",
			},
		},
	}
	raw, _ := json.Marshal(res)
	if err := os.WriteFile(filepath.Join(out, layout.ResultFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rem.Finish(claim, Done{TaskID: it.Task.ID, Outcome: task.ReadyForPR, Reason: "reproduced"}, out); err != nil {
		t.Fatalf("Finish = %v", err)
	}
	for _, rel := range []string{
		"out/repro/repro.json",
		"out/repro/repro.yaml",
		"out/repro/after.png",
		"attempts/0001/repro/repro.json",
		"attempts/0001/repro/after.png",
	} {
		if _, err := os.Stat(filepath.Join(outs, strings.ToLower(it.Task.ID), filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected shipped repro file %s: %v", rel, err)
		}
	}

	// KindRepro report with result.json + 4 repro/* files (5 files total, exceeding maxFiles=4)
	// must be counted against maxVerifyFiles and accepted; > maxVerifyFiles repro/* files must be refused.
	if err := q.Push(task.Task{ID: "UI-REPRO-FIVE", Kind: task.KindRepro, Repo: "r", BaseRef: "main"}); err != nil {
		t.Fatal(err)
	}
	it2, claim2, ok, err := rem.Claim()
	if err != nil || !ok {
		t.Fatalf("Claim(UI-REPRO-FIVE): ok=%v err=%v", ok, err)
	}
	tooManyRepro := []File{{Name: layout.ResultFile, Data: []byte(`{}`)}}
	for i := range maxVerifyFiles + 1 {
		tooManyRepro = append(tooManyRepro, File{Name: fmt.Sprintf("repro/shot-%02d.png", i), Data: []byte("png")})
	}
	_, err = rem.call("/v1/finish/"+claim2, finishRequest{
		Done:  Done{TaskID: it2.Task.ID, Outcome: task.ReadyForPR, Reason: "reproduced"},
		Files: tooManyRepro,
	}, &struct {
		OK bool `json:"ok"`
	}{})
	if !Refused(err) || !strings.Contains(err.Error(), "verification files") {
		t.Fatalf("Finish(11 repro files) = %v, want Refused verification files limit", err)
	}

	out2 := t.TempDir()
	reproDir2 := filepath.Join(out2, "repro")
	if err := os.MkdirAll(reproDir2, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"repro.json": []byte(`{"status":"reproduced"}`),
		"repro.yaml": []byte("appId: com.example\n---\n- launchApp\n"),
		"step1.png":  []byte("\x89PNG\r\n\x1a\n1"),
		"step2.png":  []byte("\x89PNG\r\n\x1a\n2"),
	} {
		if err := os.WriteFile(filepath.Join(reproDir2, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res2 := task.Result{
		TaskID:  it2.Task.ID,
		Outcome: task.ReadyForPR,
		Repro: &uiverify.ReproResult{
			Status:   uiverify.ReproStatusReproduced,
			FlowPath: "repro.yaml",
			Artifacts: uiverify.ArtifactManifest{
				Screenshots: []uiverify.ScreenshotMeta{{Path: "step1.png"}, {Path: "step2.png"}},
				Flows:       []string{"repro.yaml"},
			},
		},
	}
	raw2, _ := json.Marshal(res2)
	if err := os.WriteFile(filepath.Join(out2, layout.ResultFile), raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rem.Finish(claim2, Done{TaskID: it2.Task.ID, Outcome: task.ReadyForPR, Reason: "reproduced"}, out2); err != nil {
		t.Fatalf("Finish(5-file repro report) = %v, want nil", err)
	}
	for _, rel := range []string{"out/repro/repro.json", "out/repro/repro.yaml", "out/repro/step1.png", "out/repro/step2.png"} {
		if _, err := os.Stat(filepath.Join(outs, strings.ToLower(it2.Task.ID), filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected shipped 5-file repro artifact %s: %v", rel, err)
		}
	}
}
