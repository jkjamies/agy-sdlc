package queue

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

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

// myGroup is the current user's primary group.
func myGroup(t *testing.T) (string, int) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	g, err := user.LookupGroupId(me.Gid)
	if err != nil {
		t.Fatal(err)
	}
	gid := 0
	if err := json.Unmarshal([]byte(g.Gid), &gid); err != nil {
		t.Fatal(err)
	}
	return g.Name, gid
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
	group, _ := myGroup(t)
	q := Dir{Root: t.TempDir()}
	outputs := t.TempDir()
	sock := filepath.Join(shortDir(t), "sock", "worker.sock")
	ln, err := ListenUnix(sock, group)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: Server{Queue: q, Outputs: outputs}}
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
	group, gid := myGroup(t)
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
	if err != nil || !ok || it.Task.ID != "KW-1" {
		t.Fatalf("Claim() = %+v, %q, %v, %v", it, claim, ok, err)
	}
	if _, _, ok, err := remote.Claim(); err != nil || ok {
		t.Fatalf("a second Claim() = %v, %v; the queue is empty", ok, err)
	}
	if err := remote.Finish(claim, Done{TaskID: "KW-1", Outcome: task.ReadyForPR, Reason: "clean"}, workerOutputs(t, "KW-1")); err != nil {
		t.Fatal(err)
	}
	// The files publishing reads are kept in the orchestrator's own outputs,
	// private to it, and nothing else came.
	out := filepath.Join(outputs, "kw-1", "out")
	for _, name := range []string{"result.json", "change.patch", "logs/review-1.ndjson"} {
		if mode, _ := owner(t, filepath.Join(out, filepath.FromSlash(name))); mode.Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 600", name, mode)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "logs", "prompt-1.txt")); err == nil {
		t.Error("a log publishing doesn't read was sent")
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

func TestTheServerTakesOnlyWellFormedReports(t *testing.T) {
	q := Dir{Root: t.TempDir()}
	outputs := t.TempDir()
	h := Server{Queue: q, Outputs: outputs}
	if err := q.Push(task.Task{ID: "KW-1"}); err != nil {
		t.Fatal(err)
	}
	_, claim, _, err := q.Claim()
	if err != nil {
		t.Fatal(err)
	}
	post := func(body any) int {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/finish", bytes.NewReader(b)))
		return rec.Code
	}
	ok := Done{TaskID: "KW-1", Outcome: task.ReadyForPR}
	result := File{Name: "result.json", Data: []byte(`{}`)}
	for name, req := range map[string]finishRequest{
		"not a claim":        {Claim: "../../x.json", Done: ok},
		"never claimed":      {Claim: "00000000000000000001-kw-1.json", Done: ok},
		"another task":       {Claim: claim, Done: Done{TaskID: "KW-2", Outcome: task.ReadyForPR}},
		"a path out":         {Claim: claim, Done: ok, Files: []File{{Name: "../escape", Data: []byte("x")}}},
		"a path out of logs": {Claim: claim, Done: ok, Files: []File{{Name: "logs/../../escape", Data: []byte("x")}}},
		"an absolute path":   {Claim: claim, Done: ok, Files: []File{{Name: "/etc/x", Data: []byte("x")}}},
		"a hidden name":      {Claim: claim, Done: ok, Files: []File{{Name: ".git", Data: []byte("x")}}},
		"a big result":       {Claim: claim, Done: ok, Files: []File{{Name: "result.json", Data: make([]byte, maxResultFile+1)}}},
		"too many files":     {Claim: claim, Done: ok, Files: []File{result, result, result, result}},
	} {
		if code := post(req); code == http.StatusOK {
			t.Errorf("%s: accepted", name)
		}
	}
	if code := post(map[string]any{"claim": claim, "done": ok, "extra": true}); code != http.StatusBadRequest {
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
	// A result that is a link fails the report.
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

func TestTheSocketIsGuarded(t *testing.T) {
	group, _ := myGroup(t)
	dir := shortDir(t)
	if _, err := ListenUnix(filepath.Join(dir, "a.sock"), ""); err == nil {
		t.Fatal("a socket without a group was made")
	}
	if _, err := ListenUnix(filepath.Join(dir, "b.sock"), "no-such-group-agy"); err == nil {
		t.Fatal("a socket for an unknown group was made")
	}
	// A file in the socket's place is never removed.
	file := filepath.Join(dir, "c.sock")
	if err := os.WriteFile(file, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(file, group); err == nil {
		t.Fatal("a regular file was taken for an old socket")
	}
	// A socket this user left behind is replaced.
	sock := filepath.Join(dir, "d.sock")
	ln, err := ListenUnix(sock, group)
	if err != nil {
		t.Fatal(err)
	}
	ln.(interface{ SetUnlinkOnClose(bool) }).SetUnlinkOnClose(false)
	ln.Close()
	ln, err = ListenUnix(sock, group)
	if err != nil {
		t.Fatalf("a stale socket wasn't replaced: %v", err)
	}
	ln.Close()
	// A directory others could write is closed to them.
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	ln, err = ListenUnix(filepath.Join(open, "e.sock"), group)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if mode, _ := owner(t, open); mode.Perm() != 0o750 {
		t.Fatalf("socket directory: mode %v, want 750", mode)
	}
	// A link in the directory's place is refused.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(open, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(filepath.Join(link, "f.sock"), group); err == nil {
		t.Fatal("a socket was made through a link")
	}
}
