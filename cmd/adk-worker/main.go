// Command adk-worker executes coding tasks using Google ADK v2 (Gemini
// Developer API or Vertex AI) without requiring an agy CLI installation.
//
//	adk-worker run --task FILE
//	    Check out the repo, let the ADK coding agent make the change through
//	    os.Root-confined tools, and verify it with the repo's checks and a
//	    CodeRabbit review. Writes a result, a patch and logs.
//	adk-worker serve [--queue DIR | --connect SOCKET --owner-login FILE] [--concurrency N]
//	    Take tasks from the orchestrator's queue, up to --concurrency at a
//	    time, run each as run does, and report the outcome back through the
//	    queue.
//	adk-worker version
//	    Say which build this is.
//
// adk-worker never publishes to GitHub or resolves pull requests: it omits
// publish and resolve and links no GitHub credential or publisher packages.
//
// Exit codes: 0 done (ready for a PR), 2 needs a person, 3 unreviewed, 1 failed.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/adk"
	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/worker/worker"
	"github.com/jkjamies/agy-sdlc/internal/worker/workercli"
)

const usage = "usage: adk-worker run --task FILE | serve [--queue DIR] [--concurrency N] | version  [--work DIR] [--state DIR] [--provider gemini|vertex]"

// commands are the ADK worker's commands, by name, which the runbook's
// Commands table lists, each, and no other.
func commands() map[string]func([]string) (int, error) {
	return map[string]func([]string) (int, error){
		"run":       runCmd,
		"serve":     serveCmd,
		"version":   versionCmd,
		"--version": versionCmd,
	}
}

func main() {
	var cmd func([]string) (int, error)
	if len(os.Args) > 1 {
		cmd = commands()[os.Args[1]]
	}
	if cmd == nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(1)
	}
	code, err := cmd(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "adk-worker:", err)
	}
	os.Exit(code)
}

// version is the release this build is, stamped in with -ldflags "-X main.version=...".
var version = "dev"

func versionCmd(args []string) (int, error) {
	return workercli.Version(os.Stdout, "adk-worker", version, args)
}

type env struct {
	workRoot        string
	stateRoot       string
	ownerLogin      string
	keepCheckout    bool
	provider        string
	apiKeyFile      string
	project         string
	location        string
	credentialsFile string
	defaultModel    string
	maxSteps        int
	maxStepsEnvErr  error
}

func newFlags(name string) (*flag.FlagSet, *env) {
	home, _ := os.UserHomeDir()
	workDef, stateDef, _ := workercli.DefaultPaths(home)
	maxStepsDef := adk.DefaultMaxSteps
	var maxStepsErr error
	if raw := strings.TrimSpace(os.Getenv("ADK_MAX_STEPS")); raw != "" {
		if n, err := strconv.Atoi(raw); err != nil || n < 1 {
			maxStepsErr = fmt.Errorf("ADK_MAX_STEPS %q must be a positive integer", raw)
		} else {
			maxStepsDef = n
		}
	}
	e := &env{maxStepsEnvErr: maxStepsErr}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&e.workRoot, "work", workDef, "checkouts; the agent may write only inside the active checkout")
	fs.StringVar(&e.stateRoot, "state", stateDef, "git directories and outputs; must be outside --work")
	fs.StringVar(&e.ownerLogin, "owner-login", "", "when this user isn't the orchestrator's: the owner's GitHub login file, which this user must not be able to read")
	fs.StringVar(&e.provider, "provider", cmp.Or(strings.TrimSpace(os.Getenv("ADK_PROVIDER")), models.ProviderGemini), "ADK model provider: gemini or vertex (env: ADK_PROVIDER)")
	fs.StringVar(&e.apiKeyFile, "api-key-file", strings.TrimSpace(os.Getenv("ADK_API_KEY_FILE")), "private file (0400/0600) holding the Gemini API key (env: ADK_API_KEY_FILE)")
	fs.StringVar(&e.project, "project", strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")), "GCP project ID for Vertex AI (env: GOOGLE_CLOUD_PROJECT)")
	fs.StringVar(&e.location, "location", strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_LOCATION")), "GCP location for Vertex AI, e.g. global (required for Gemini 3.x defaults) or a regional endpoint (env: GOOGLE_CLOUD_LOCATION)")
	fs.StringVar(&e.credentialsFile, "credentials-file", strings.TrimSpace(os.Getenv("ADK_CREDENTIALS_FILE")), "optional private Vertex AI service-account/ADC JSON file; ADC when empty (env: ADK_CREDENTIALS_FILE)")
	fs.StringVar(&e.defaultModel, "default-model", cmp.Or(strings.TrimSpace(os.Getenv("ADK_DEFAULT_MODEL")), adk.DefaultModel), "default model ID when a task and repo name none (env: ADK_DEFAULT_MODEL)")
	fs.IntVar(&e.maxSteps, "max-steps", maxStepsDef, "maximum LLM calls per ADK turn (env: ADK_MAX_STEPS)")
	return fs, e
}

func (e *env) adkConfig(fs *flag.FlagSet) (adk.Config, error) {
	if e.maxStepsEnvErr != nil && !flagSet(fs, "max-steps") {
		return adk.Config{}, e.maxStepsEnvErr
	}
	if e.maxSteps < 1 {
		return adk.Config{}, fmt.Errorf("--max-steps %d must be at least 1", e.maxSteps)
	}
	if !repoconfig.ValidModel(e.defaultModel) {
		return adk.Config{}, fmt.Errorf("--default-model %q is not a valid model ID", e.defaultModel)
	}
	mcfg := models.Config{
		Provider:        strings.TrimSpace(e.provider),
		APIKeyFile:      strings.TrimSpace(e.apiKeyFile),
		Project:         strings.TrimSpace(e.project),
		Location:        strings.TrimSpace(e.location),
		CredentialsFile: strings.TrimSpace(e.credentialsFile),
	}
	if err := mcfg.ValidateProvider(); err != nil {
		return adk.Config{}, err
	}
	return adk.Config{
		Models:       mcfg,
		DefaultModel: e.defaultModel,
		MaxSteps:     e.maxSteps,
	}, nil
}

func (e *env) secretPaths(mcfg models.Config) []string {
	paths := workercli.OwnerLoginSecretPaths(e.ownerLogin)
	paths = append(paths, mcfg.SecretFiles()...)
	if mcfg.Provider == models.ProviderVertex && strings.TrimSpace(mcfg.CredentialsFile) == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			paths = append(paths, filepath.Join(home, ".config", "gcloud"))
		}
		if gac := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); gac != "" {
			paths = append(paths, workercli.ExpandHome(gac))
		}
	}
	return paths
}

func (e *env) cliOptions(cfg adk.Config) workercli.Options {
	return workercli.Options{
		Binary:       "adk-worker",
		RuntimeLabel: "adk",
		WorkRoot:     e.workRoot,
		StateRoot:    e.stateRoot,
		OwnerLogin:   e.ownerLogin,
		KeepCheckout: e.keepCheckout,
		NewAgent:     adk.NewFactory(cfg),
		Secrets: func() []string {
			return e.secretPaths(cfg.Models)
		},
		ReadableSecret: func() (string, bool) {
			return workercli.ReadableOwnerLogin(e.ownerLogin)
		},
	}
}

func runCmd(args []string) (int, error) {
	fs, e := newFlags("run")
	taskPath := fs.String("task", "", "task JSON file")
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave the task's checkout in place after the run, for debugging")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	cfg, err := e.adkConfig(fs)
	if err != nil {
		return 1, err
	}
	return workercli.Run(e.cliOptions(cfg), workercli.RunRequest{
		TaskPath:   *taskPath,
		SharedUser: *shared,
	})
}

func serveCmd(args []string) (int, error) {
	home, _ := os.UserHomeDir()
	_, _, queueDef := workercli.DefaultPaths(home)
	fs, e := newFlags("serve")
	queueDir := fs.String("queue", queueDef, "the orchestrator's task queue, when both run as one user")
	connect := fs.String("connect", "", "the orchestrator's worker socket, when it runs as another user; instead of --queue")
	shared := fs.Bool("shared-user", false, "run even though this user can read the owner's GitHub login; for a single-user machine")
	fs.BoolVar(&e.keepCheckout, "keep-checkout", false, "leave each task's checkout in place after its run, for debugging")
	concurrency := fs.Int("concurrency", worker.DefaultConcurrency, fmt.Sprintf("how many tasks to run at once (1..%d)", worker.MaxConcurrency))
	idle := fs.Duration("idle", 30*time.Second, "how long to wait when the queue is empty")
	once := fs.Bool("once", false, "stop when the queue is empty")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}
	cfg, err := e.adkConfig(fs)
	if err != nil {
		return 1, err
	}
	return workercli.Serve(e.cliOptions(cfg), workercli.ServeRequest{
		QueueDir:    *queueDir,
		QueueSet:    flagSet(fs, "queue"),
		Connect:     *connect,
		SharedUser:  *shared,
		Concurrency: *concurrency,
		Idle:        *idle,
		Once:        *once,
	})
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}
