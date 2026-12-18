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
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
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
	maxResultFile  = 1 << 20                           // result.json
	maxPatchFile   = 16 << 20                          // the patch
	maxLogFile     = 8 << 20                           // the latest review log
	maxTailFile    = 64 << 10                          // the end of the last round's failing check's or agent's step log
	maxVerifyFile  = uiverify.DefaultMaxScreenshotSize // 10 MiB; one UI verification or repro screenshot, flow, or JSON artifact
	maxFiles       = 4
	maxVerifyFiles = 10
	maxReportFiles = maxFiles + maxVerifyFiles
	// maxFinish bounds a finish request: the files, base64 in JSON, and room
	// for the rest.
	maxFinish = (maxResultFile+maxPatchFile+maxLogFile+maxTailFile+maxVerifyFiles*maxVerifyFile)/3*4 + MaxItem
	// maxConns bounds the connections open on the socket at once: two per
	// worker slot across up to eight concurrent slots.
	maxConns = 16
	// maxMirrorBundleBytes bounds one streamed git bundle over the worker socket.
	maxMirrorBundleBytes = 512 << 20
	// defaultMirrorPrepTimeout bounds copy-lock waiting and bundle creation on
	// POST /v1/mirror/<claim> separately from response transfer.
	defaultMirrorPrepTimeout = 3 * time.Minute
	// defaultMirrorWriteTimeout bounds streaming the prepared git bundle after
	// preparation completes so slow readers still hit a finite deadline.
	defaultMirrorWriteTimeout = 2 * time.Minute
)

// ShallowHeader carries comma-separated shallow boundary commit SHAs alongside
// a streamed git bundle from POST /v1/mirror/<claim>.
const ShallowHeader = "X-Agy-Shallow"

// fileName is what a file a report brings may be called: a plain lowercase
// name in the task's output directory, in its logs directory, or in its verify
// directory. Lowercase, because names that differ only in case are one file on macOS.
var fileName = regexp.MustCompile(`^(logs/|verify/|repro/)?[a-z0-9][a-z0-9._-]{0,127}$`)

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

// FetchMirror streams a claimed task's git bundle from POST /v1/mirror/<claim>
// to dstPath and returns any shallow boundary SHAs from ShallowHeader.
func (q Remote) FetchMirror(claim, dstPath string) ([]string, error) {
	if !namePattern.MatchString(claim) {
		return nil, fmt.Errorf("%q is not a claim", claim)
	}
	resp, err := q.client().Post("http://orchestrator/v1/mirror/"+claim, "application/octet-stream", http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("the orchestrator's socket: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		msg := strings.TrimSpace(string(b))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return nil, &StatusError{Code: resp.StatusCode, Msg: msg}
	}
	var shallow []string
	if raw := strings.TrimSpace(resp.Header.Get(ShallowHeader)); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(part); s != "" {
				shallow = append(shallow, s)
			}
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".mirror-*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	n, cerr := io.Copy(tmp, io.LimitReader(resp.Body, maxMirrorBundleBytes+1))
	closeErr := tmp.Close()
	if cerr != nil {
		_ = os.Remove(tmpName)
		return nil, cerr
	}
	if closeErr != nil {
		_ = os.Remove(tmpName)
		return nil, closeErr
	}
	if n > maxMirrorBundleBytes {
		_ = os.Remove(tmpName)
		return nil, fmt.Errorf("mirror bundle exceeds %d bytes", maxMirrorBundleBytes)
	}
	if err := os.Chmod(tmpName, layout.FileMode); err != nil {
		_ = os.Remove(tmpName)
		return nil, err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		_ = os.Remove(tmpName)
		return nil, err
	}
	return shallow, nil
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
	files = appendVerifyReportFiles(root, res, files)
	files = appendReproReportFiles(root, res, files)
	return files, nil
}

func appendVerifyReportFiles(root *os.Root, res task.Result, files []File) []File {
	if res.UIVerification == nil {
		return files
	}
	return appendArtifactReportFiles(root, "verify", "verification.json", res.UIVerification.Artifacts, "", files)
}

func appendReproReportFiles(root *os.Root, res task.Result, files []File) []File {
	if res.Repro == nil {
		return files
	}
	return appendArtifactReportFiles(root, "repro", "repro.json", res.Repro.Artifacts, res.Repro.FlowPath, files)
}

func appendArtifactReportFiles(root *os.Root, dir, jsonFile string, manifest uiverify.ArtifactManifest, extraFlow string, files []File) []File {
	added := 0
	seen := make(map[string]bool)
	add := func(rel string) {
		if added >= maxVerifyFiles || strings.TrimSpace(rel) == "" {
			return
		}
		base := filepath.Base(rel)
		name := dir + "/" + strings.ToLower(base)
		if seen[name] || !fileName.MatchString(name) {
			return
		}
		if b, err := readPlain(root, dir+"/"+base, maxVerifyFile); err == nil {
			seen[name] = true
			files = append(files, File{Name: name, Data: b})
			added++
		}
	}
	add(jsonFile)
	add(extraFlow)
	for _, s := range manifest.Screenshots {
		add(s.Path)
	}
	for _, f := range manifest.Flows {
		add(f)
	}
	return files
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
