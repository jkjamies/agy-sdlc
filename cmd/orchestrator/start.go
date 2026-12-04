package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/launchd"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
)

// jobLabel is the orchestrator's launchd job.
const jobLabel = "agy-sdlc.orchestrator"

// launchctlWait bounds one launchctl call, which answers at once when
// launchd does.
const launchctlWait = time.Minute

// launchctl runs launchctl. Tests replace it, and start's other effects.
var launchctl = func(argv []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), launchctlWait)
	defer cancel()
	return exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
}

// safeLink is what the page's link is made of: an address and a key of
// URL-safe base64, nothing that needs quoting.
var safeLink = regexp.MustCompile(`^http://[0-9A-Za-z.:\[\]]+/[0-9A-Za-z_-]+/$`)

// openPage opens the page in the owner's browser. Its link carries the key,
// so it reaches osascript on standard input: an argument would be in every
// user's ps.
var openPage = func(link string) error {
	if runtime.GOOS != "darwin" {
		return errors.ErrUnsupported
	}
	if !safeLink.MatchString(link) {
		return errors.New("the page's link isn't one the page writes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), launchctlWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-")
	cmd.Stdin = strings.NewReader(`open location "` + link + `"` + "\n")
	return cmd.Run()
}

// waits are how long start and stop wait: for the job to let go of the
// orchestrator's lock, and for the page to come up. Tests shorten them.
var (
	lockWait = 30 * time.Second
	pageWait = 30 * time.Second
)

// jobEnv is the job's environment beyond launchd's own: the terminal's
// PATH, which launchd's leaves out Homebrew and the like from, Gemini's
// project settings, CA certificate settings, and the proxy an enterprise
// network needs. No key or token: the job's file is not where secrets go,
// so a proxy whose address holds a user name or password, however it is
// written, is left out, and named in withheld.
func jobEnv() (env map[string]string, withheld []string) {
	env = map[string]string{}
	for _, k := range []string{"PATH", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_APPLICATION_CREDENTIALS",
		"NODE_USE_SYSTEM_CA", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE",
		"NO_PROXY", "no_proxy"} {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			env[k] = resolveJobCAPath(k, v)
		}
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		v, ok := os.LookupEnv(k)
		if !ok || v == "" {
			continue
		}
		// Only a user name or password puts an @ in an address. url.Parse
		// alone misses one with no scheme: it takes me:secret@proxy:3128's
		// user name for the scheme, where curl and Go read http://.
		if _, err := url.Parse(v); err != nil || strings.Contains(v, "@") {
			withheld = append(withheld, k)
			continue
		}
		env[k] = v
	}
	return env, withheld
}

func resolveJobCAPath(key, val string) string {
	switch key {
	case "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE":
		if !filepath.IsAbs(val) {
			if abs, err := filepath.Abs(val); err == nil {
				return abs
			}
		}
	case "SSL_CERT_DIR":
		sep := string(filepath.ListSeparator)
		parts := strings.Split(val, sep)
		for i, p := range parts {
			if p != "" && !filepath.IsAbs(p) {
				if abs, err := filepath.Abs(p); err == nil {
					parts[i] = abs
				}
			}
		}
		return strings.Join(parts, sep)
	}
	return val
}

// serveArgs are serve's arguments for the job: the page, every folder and
// config, given or not, by its absolute path, since the job starts
// elsewhere, then the other flags given here.
func serveArgs(flags *flag.FlagSet, page string) ([]string, error) {
	always := []string{"orchestrator", "app", "state", "outputs", "queue"}
	paths := map[string]bool{"github-login": true, "work": true, "worker-socket": true}
	args := []string{"serve", "--page", page}
	for _, name := range always {
		abs, err := filepath.Abs(flags.Lookup(name).Value.String())
		if err != nil {
			return nil, err
		}
		args = append(args, "--"+name, abs)
	}
	var err error
	flags.Visit(func(f *flag.Flag) {
		switch {
		case err != nil || f.Name == "page" || slices.Contains(always, f.Name):
		case paths[f.Name] && f.Value.String() == "":
			args = append(args, "--"+f.Name+"=") // empty, as given, not the working directory
		case paths[f.Name]:
			var abs string
			abs, err = filepath.Abs(f.Value.String())
			args = append(args, "--"+f.Name, abs)
		default:
			args = append(args, "--"+f.Name+"="+f.Value.String())
		}
	})
	return args, err
}

// startCmd runs serve under launchd, with the page, and opens it: at once,
// at each login, and again after a failure.
func startCmd(args []string) (int, error) {
	flags, e, so := serveFlags("start")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if runtime.GOOS != "darwin" {
		return 1, fmt.Errorf("start runs the orchestrator under launchd, which is macOS's; elsewhere, run orchestrator serve --page %s under your own service manager", defaultPage)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 1, err
	}
	return start(e, flags, so, home, os.Getuid())
}

func start(e *env, flags *flag.FlagSet, so *serveOptions, home string, uid int) (int, error) {
	if *so.page == "" {
		*so.page = defaultPage
	}
	if err := so.check(flags); err != nil {
		return 1, err
	}
	// A broken config would fail the job at once, and again each minute.
	c, err := loadConfig(e.orchPath)
	if err != nil {
		return 1, fmt.Errorf("a broken orchestrator config, of which orchestrator doctor says more: %w", err)
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return 1, err
	}
	argv, err := serveArgs(flags, *so.page)
	if err != nil {
		return 1, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	root := filepath.Join(home, layout.HomeDirName)
	logs := filepath.Join(root, layout.LogsDir)
	if err := os.MkdirAll(logs, layout.DirMode); err != nil {
		return 1, err
	}
	env, withheld := jobEnv()
	job := launchd.Job{Label: jobLabel, Program: append([]string{exe}, argv...), Env: env, Dir: root, Log: filepath.Join(logs, "orchestrator.log")}
	plist, err := job.Plist()
	if err != nil {
		return 1, err
	}
	// The job as it runs now, if it does, stops, and lets go of the lock.
	_, _ = launchctl(launchd.Bootout(uid, jobLabel))
	if err := waitFree(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator", lockWait); err != nil {
		return 1, fmt.Errorf("the orchestrator is running, though not under launchd; stop it, then start again: %w", err)
	}
	path := launchd.Path(home, jobLabel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 1, err
	}
	if err := writePrivate(path, string(plist)); err != nil {
		return 1, err
	}
	urlFile := filepath.Join(dirs.Own, pageURLFile)
	if err := os.Remove(urlFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 1, err
	}
	if out, err := launchctl(launchd.Bootstrap(uid, path)); err != nil {
		return 1, fmt.Errorf("launchctl bootstrap: %v: %s", err, printableLines(strings.TrimSpace(string(out))))
	}
	link, err := waitPage(urlFile, pageWait)
	if err != nil {
		return 1, fmt.Errorf("started under launchd, but the page didn't come up; %s says why: %w", job.Log, err)
	}
	if c.Runtime != nil && c.Runtime.ADK != nil && c.Runtime.ADK.Provider == models.ProviderGemini && strings.TrimSpace(c.Runtime.ADK.APIKeyFile) == "" {
		for _, k := range []string{"GOOGLE_API_KEY", "GEMINI_API_KEY"} {
			if os.Getenv(k) != "" {
				fmt.Printf("Note: %s isn't passed to the job, since a key doesn't belong in its file; set runtime.adk.api_key_file (mode 0400/0600) instead.\n", k)
			}
		}
	}
	for _, k := range withheld {
		fmt.Printf("Note: %s isn't passed to the job, since its address holds a user name or password, which doesn't belong in the job's file.\n", k)
	}
	if err := openPage(link); err != nil {
		fmt.Println("The page is up; orchestrator page opens it.")
	}
	fmt.Printf("Started under launchd, as %s: it starts again at login and after a failure. Its log is %s, and orchestrator stop stops it.\n", jobLabel, job.Log)
	if !*so.shared && *so.workerSocket == "" {
		fmt.Printf("Warning: %s.\n", noTasksHere("start"))
	}
	return 0, nil
}

// waitFree waits until the lock name in dir is free, for the old job to
// stop.
func waitFree(dir, name string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		release, err := lock.Acquire(dir, name)
		if err == nil {
			release()
			return nil
		}
		if !errors.Is(err, lock.ErrBusy) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// waitPage waits for the page's link to be written and the page to answer,
// and returns the link.
func waitPage(urlFile string, d time.Duration) (string, error) {
	deadline := time.Now().Add(d)
	for {
		link, err := readSecret(urlFile)
		if err == nil {
			if err = probe(link); err == nil {
				return link, nil
			}
		}
		if time.Now().After(deadline) {
			return "", err
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// probe asks the page for itself, to know it is up.
func probe(link string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, link, nil)
	if err != nil {
		return err
	}
	// Never through a proxy: the page is on this machine alone.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("the page doesn't answer")
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the page answers %s", resp.Status)
	}
	return nil
}

// stopCmd stops the job, and keeps it from starting at the next login.
func stopCmd(args []string) (int, error) {
	fs, e := newFlags("stop")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if runtime.GOOS != "darwin" {
		return 1, errors.New("stop stops what start ran under launchd, which is macOS's")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return 1, err
	}
	return stop(e, home, os.Getuid())
}

func stop(e *env, home string, uid int) (int, error) {
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	out, berr := launchctl(launchd.Bootout(uid, jobLabel))
	if err := os.Remove(launchd.Path(home, jobLabel)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 1, err
	}
	if err := waitFree(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator", lockWait); err != nil {
		return 1, fmt.Errorf("the orchestrator is still running, though not under launchd: %w", err)
	}
	// A link left by a run that stopped without removing it: never one to
	// follow.
	if err := os.Remove(filepath.Join(dirs.Own, pageURLFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return 1, err
	}
	if berr != nil {
		fmt.Printf("launchd had no job %s to stop (%s); it won't start at login.\n", jobLabel, printable(strings.TrimSpace(string(out))))
		return 0, nil
	}
	fmt.Println("Stopped. It won't start at login until orchestrator start.")
	return 0, nil
}

// pageCmd opens the page in the owner's browser.
func pageCmd(args []string) (int, error) {
	fs, e := newFlags("page")
	printLink := fs.Bool("print", false, "print the page's link rather than open it; the link opens the page, so keep it to yourself")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	dirs, err := e.dirs()
	if err != nil {
		return 1, err
	}
	urlFile := filepath.Join(dirs.Own, pageURLFile)
	// The page is up only while serve is. With the orchestrator's lock
	// free, a link left behind belongs to a run that is gone, and whatever
	// answers its port now, another user's program perhaps, isn't serve:
	// the link is never sent there.
	if release, err := lock.Acquire(filepath.Join(dirs.Own, layout.LocksDir), "orchestrator"); err == nil {
		release()
		if err := os.Remove(urlFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 1, err
		}
		return 1, errors.New("the orchestrator isn't running, so neither is its page: orchestrator start runs both")
	} else if !errors.Is(err, lock.ErrBusy) {
		return 1, err
	}
	link, err := readSecret(urlFile)
	if errors.Is(err, os.ErrNotExist) {
		return 1, errors.New("the orchestrator runs without its page: orchestrator start runs it with one, as does serve --page")
	}
	if err != nil {
		return 1, err
	}
	if err := probe(link); err != nil {
		return 1, fmt.Errorf("orchestrator start runs the page again: %w", err)
	}
	if *printLink {
		fmt.Println(link)
		return 0, nil
	}
	// The link opens the page, so it is printed only when asked for.
	if err := openPage(link); err != nil {
		return 1, fmt.Errorf("the page is up, but couldn't be opened here (%v); orchestrator page --print shows its link", err)
	}
	return 0, nil
}

// pauseCmd holds every pass and task when given no ID, or pauses one active
// record's model or worker work when given its ID.
func pauseCmd(args []string) (int, error) {
	pos, rest := leading(args)
	fs, e := newFlags("pause")
	if err := fs.Parse(rest); err != nil {
		return 1, err
	}
	pos = append(pos, fs.Args()...)
	if len(pos) > 1 {
		return 1, errors.New(pauseUsage)
	}
	if len(pos) == 1 {
		return pauseRecord(e, pos[0])
	}
	q := queue.Dir{Root: e.queueDir}
	if err := q.Pause(); err != nil {
		return 1, err
	}
	since, _, err := q.Paused()
	if err != nil {
		return 1, err
	}
	fmt.Printf("Paused since %s: no pass runs, and no task starts, until orchestrator resume. A pass or a task running now finishes.\n", since.Local().Format("2006-01-02 15:04"))
	return 0, nil
}

// resumeCmd lifts the pause.
func resumeCmd(args []string) (int, error) {
	fs, e := newFlags("resume")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	if err := (queue.Dir{Root: e.queueDir}).Resume(); err != nil {
		return 1, err
	}
	fmt.Println("Resumed: the next pass runs as usual, and the worker takes tasks again.")
	return 0, nil
}
