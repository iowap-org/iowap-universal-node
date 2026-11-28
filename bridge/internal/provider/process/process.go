// Package process implements the config-driven host-command provider
// (board T-019): a local command becomes a capability — params are
// substituted into the argv templates and/or piped to stdin as JSON,
// output files matching artifacts_glob are returned as artifacts.
//
// Security (deliberate, board T-019): this is the "invoke scripts" layer —
// the daemon operator explicitly vouches for every configured command.
package process

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/iowap-org/iowap-bridge-daemon/internal/provider"
	"github.com/iowap-org/iowap-bridge-daemon/internal/provider/subst"
)

const (
	// stderrTail is how much stderr is echoed in a failure message.
	stderrTail = 300
	// stdoutLimit bounds the stdout echoed in the result.
	stdoutLimit = 4096
	// maxHealthFailures before the capability reports down.
	maxHealthFailures = 3
	// storeAliasExit is the Windows exit code a Microsoft Store
	// app-execution-alias stub dies with (board T-054): the stub binary
	// resolves in PATH, starts, prints "Python was not found …" and
	// exits 9009. Detection is head-generic — any head hitting either
	// signal gets the store-alias hint.
	storeAliasExit = 9009
)

// Config describes one `type: process` provider from providers.yaml.
type Config struct {
	Name    string
	Summary string
	LongRun bool
	Schema  json.RawMessage

	// Command is the argv template; every element supports {{param}} /
	// {{task_id}} substitution.
	Command []string
	// StdinJSON pipes the raw params JSON to the process stdin
	// (default true; set to false for commands that don't read stdin).
	StdinJSON *bool
	// ArtifactsGlob is a glob pattern relative to the workspace dir; every
	// match becomes an artifact (workspace-relative path).
	ArtifactsGlob string
	// Interpreter overrides the resolved command head (board T-054 LEAN,
	// optional): when set — a bare name or an absolute path — it replaces
	// Command[0] for the pre-exec interpreter check AND for the actual
	// spawn. Use it when the templated head ("python", "node") is not on
	// PATH but a usable interpreter lives elsewhere on this host. This is
	// pure resolution: nothing is downloaded, no sidecar is started.
	Interpreter string
}

// Provider spawns a host command for every exec task.
type Provider struct {
	cfg Config

	mu       sync.Mutex
	failures int
}

// New builds the provider from its config entry.
func New(cfg Config) *Provider {
	return &Provider{cfg: cfg}
}

// Capability implements provider.Provider (SPEC §3).
func (p *Provider) Capability() provider.Capability {
	return provider.Capability{
		Name:        p.cfg.Name,
		Summary:     p.cfg.Summary,
		InputSchema: p.cfg.Schema,
		LongRun:     p.cfg.LongRun,
		Health:      p.Health(),
	}
}

// --- Health --------------------------------------------------------------------

// Health reports ok while the command is resolvable on the host.
func (p *Provider) Health() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failures < maxHealthFailures && p.commandResolvable() {
		return provider.HealthOK
	}
	return provider.HealthDown
}

// ProbeOnce checks command resolvability and returns the resulting health.
func (p *Provider) ProbeOnce(ctx context.Context) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.commandResolvable() {
		p.failures = 0
		return provider.HealthOK
	}
	p.failures++
	return p.healthLocked()
}

func (p *Provider) healthLocked() string {
	if p.failures >= maxHealthFailures || !p.commandResolvable() {
		return provider.HealthDown
	}
	return provider.HealthOK
}

// --- Interpreter check (board T-054 LEAN) ---------------------------------------

// resolutionClass says how a head-resolution failure should be reported:
// classHeadMissing = the interpreter/command head does not resolve (bare
// head off PATH, unresolvable interpreter field, absolute head missing on
// the host); classFileMissing = a relative script head misses in the
// workspace (re-upload class). Every failure is terminal — nothing
// retries a missing thing.
type resolutionClass int

const (
	resolved resolutionClass = iota
	classHeadMissing
	classFileMissing
)

type resolution struct {
	class  resolutionClass
	reason string // qualified cause; empty when resolved
	// path is the absolute path a classFileMissing head was checked at.
	path string
}

// effectiveHead is the head this resolution covers: the `interpreter:`
// field when set (board T-054: the field OVERRIDES Command[0] for check
// and spawn), the raw command head otherwise.
func (p *Provider) effectiveHead() string {
	if p.cfg.Interpreter != "" {
		return p.cfg.Interpreter
	}
	if len(p.cfg.Command) == 0 {
		return ""
	}
	return p.cfg.Command[0]
}

// resolveHead performs ONE head-resolution attempt — the exact same core
// the pre-exec check (Exec) and the advisory probe use. dir is the
// resolution root for RELATIVE path heads: the daemon cwd for the probe
// (historical semantics, documented below) and the exec's workspace dir
// for the run path (matching cmd.Dir at start time). A bare head
// resolves through exec.LookPath — on Windows that includes the store
// manager's registered interpreters, which is why plain "python" works
// without any download. Nothing here ever fetches anything.
func (p *Provider) resolveHead(head, dir string) resolution {
	if head == "" {
		return resolution{class: classHeadMissing, reason: "command is empty"}
	}
	if hasPathSeparator(head) {
		rel := !absPath(head)
		path := head
		if rel {
			path = filepath.Join(dir, filepath.FromSlash(head))
		}
		if _, err := os.Stat(path); err != nil {
			if rel {
				return resolution{class: classFileMissing, reason: err.Error(), path: path}
			}
			return resolution{class: classHeadMissing, reason: fmt.Sprintf(
				"command %q not resolvable — PATH/interpreter-Feld prüfen (%v)", head, err)}
		}
		return resolution{}
	}
	if _, err := exec.LookPath(head); err != nil {
		return resolution{class: classHeadMissing, reason: headHint(head)}
	}
	return resolution{}
}

// commandResolvable reports whether the configured command looks
// executable on this host. It feeds the (advisory) health field only —
// it never gates a manifest entry (T-048: health is metadata).
//
// Resolution root: this check runs with the DAEMON's process cwd — a
// relative head like `scripts/tool.py` is os.Stat'ed against the
// directory the bridge daemon was started from, NOT against the
// per-exec workspace dir (Exec only chdir's the CHILD via cmd.Dir). A
// head without any path separator resolves through the daemon's PATH
// via exec.LookPath. So a manifest entry for a relative script probes
// ok (health "ok", advisory) exactly when the file exists relative to
// the daemon cwd — if it is actually meant to live in the workspace,
// the entry still publishes and a missing script surfaces as an honest
// exec error at run time, not as a missing capability.
//
// T-054: the applied head is the `interpreter:` field when set, so the
// probe reflects the same resolution the exec will use.
func (p *Provider) commandResolvable() bool {
	if len(p.cfg.Command) == 0 && p.cfg.Interpreter == "" {
		return false
	}
	return p.resolveHead(p.effectiveHead(), ".").class == resolved
}

// ProbeReason runs a fresh resolution and returns the QUALIFIED cause
// of the last failure — empty when the head resolves (board T-054: the
// probe logs WHY a head is missing, not merely that it is; advisory
// semantics unchanged, T-048).
func (p *Provider) ProbeReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.cfg.Command) == 0 && p.cfg.Interpreter == "" {
		return "command is empty"
	}
	// T-055: a stringified-list command qualifies with its own cause —
	// the head class is not "unimplemented interpreter", it is a broken
	// transport shape the operator must edit (fields or script upload).
	if provider.StringifiedList(p.cfg.Command) {
		return fmt.Sprintf("command stored as a stringified list — edit the capability (fields or script upload); attempted command: %s",
			strings.Join(p.cfg.Command, " "))
	}
	res := p.resolveHead(p.effectiveHead(), ".")
	if res.class == resolved {
		return ""
	}
	return res.reason
}

// hasPathSeparator reports whether the head carries a path component.
// Backslashes are checked on every build — the exe runs on Windows and
// Windows-shaped heads must classify identically wherever the check
// runs (cross-compiled binaries included).
func hasPathSeparator(p string) bool { return strings.ContainsAny(p, `/\`) }

// absPath reports absolute paths REGARDLESS of the build OS: Windows
// drive ("C:\…", "C:/…") and UNC ("\\srv\share") forms must survive
// cross-compilation, the daemon host is Windows.
func absPath(p string) bool {
	if filepath.IsAbs(p) {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && (p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

// classStem folds a head to its class key: lowercased, Windows
// executable suffixes stripped, basenames reduced — "python.exe",
// "Python3." and "C:/py/py.exe" all map into the python class while an
// unknown shape stays exactly what it is. Classes are head-based, NOT a
// script-type whitelist: the check is generic for every script kind
// (python/node/js today, anything else falls through to the same
// resolution and generic hint).
func classStem(head string) string {
	lower := strings.ToLower(head)
	for _, ext := range []string{".exe", ".bat", ".cmd", ".com"} {
		lower = strings.TrimSuffix(lower, ext)
	}
	if i := strings.LastIndexAny(lower, `/\`); i >= 0 {
		lower = lower[i+1:]
	}
	return lower
}

// headHint returns the qualified install hint for an unresolvable bare
// head (board T-054): a class map head-pattern → install advice. Any
// head lands in exactly one class; api/http requests never reach this
// provider type.
func headHint(head string) string {
	switch classStem(head) {
	case "python", "python3", "py":
		return fmt.Sprintf(
			"interpreter %q not resolvable — install via Windows Store python manager (Settings → Apps → python) oder eine python-Location in PATH (python -m pip); alternativ interpreter: im providers-Entry setzen",
			head)
	case "node":
		return fmt.Sprintf(
			"Node.js %q not resolvable — `winget install NodeJS` oder interpreter: im providers-Entry setzen",
			head)
	default:
		return fmt.Sprintf("command %q not resolvable — PATH/interpreter-Feld prüfen", head)
	}
}

// storeAliasStub is the Microsoft Store app-execution-alias signature
// (board T-054): the alias stub resolves in PATH and starts, then dies
// with exit 9009 printing "Python was not found …". Either signal
// alone is sufficient, so a bare exit-9009 or the store text both map
// to the alias hint — head-generic, no whitelist.
func storeAliasStub(exitCode int, stderr string) bool {
	return exitCode == storeAliasExit ||
		strings.Contains(strings.ToLower(stderr), "python was not found")
}

// reject builds the terminal envelope for a failed pre-exec check: the
// exec is NOT started, there are no retries, and the qualified cause
// travels together with the attempted interpreter/command.
func (p *Provider) reject(check resolution, argv []string) *provider.ExecError {
	attempted := fmt.Sprintf("; attempted interpreter/command: %s", strings.Join(argv, " "))
	switch check.class {
	case classFileMissing:
		return provider.Terminal(provider.CodeCapabilityFailed,
			fmt.Sprintf("script not found at %s (%v) — re-upload via dashboard (capability edit → script upload) oder exe-workspace prüfen%s",
				check.path, check.reason, attempted))
	case classHeadMissing:
		return provider.Terminal(provider.CodeMissingInterpreter, check.reason+attempted)
	default:
		return nil
	}
}

// StartHealthLoop implements provider.HealthProber.
func (p *Provider) StartHealthLoop(ctx context.Context, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if got := p.ProbeOnce(ctx); got != provider.HealthOK {
					// T-054: the probe logs the QUALIFIED cause (same
					// resolution as the pre-exec check), not merely
					// "not resolvable".
					fmt.Printf("process %s: %s (health %s)\n", p.cfg.Name, p.ProbeReason(), got)
				}
			}
		}
	}()
}

// --- Exec (SPEC §5) --------------------------------------------------------------

// Exec runs the configured command with the substituted argv, pipes the
// params JSON to stdin (unless disabled), collects the exit status and
// globs the workspace for artifacts.
func (p *Provider) Exec(ctx context.Context, taskID string, params json.RawMessage, timeout time.Duration, workspaceDir string) (map[string]any, []provider.Artifact, *provider.ExecError) {
	if len(p.cfg.Command) == 0 {
		return nil, nil, provider.Terminal(provider.CodeCapabilityFailed, "provider is misconfigured: empty command")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	vars, err := subst.Vars(taskID, params)
	if err != nil {
		return nil, nil, provider.Terminal(provider.CodeInvalidParams, err.Error())
	}

	argv := make([]string, 0, len(p.cfg.Command))
	for i, elem := range p.cfg.Command {
		expanded, err := subst.Expand(elem, vars)
		if err != nil {
			return nil, nil, provider.Terminal(provider.CodeInvalidParams, fmt.Sprintf("command[%d]: %v", i, err))
		}
		argv = append(argv, expanded)
	}

	// Stringified-list guard (board T-055): a command value that arrived
	// as ONE string carrying a list literal (Python repr / JSON of a
	// list — the dockerlog `starting "['python'"` shape) is refused
	// BEFORE the interpreter check and any start: terminal
	// missing_interpreter envelope with the edit-the-capability hint,
	// never a start, never a retry — the shape cannot heal by running
	// and the node-side save validation (T-055) keeps the store clean.
	if provider.StringifiedList(argv) {
		return nil, nil, provider.Terminal(provider.CodeMissingInterpreter,
			fmt.Sprintf("command stored as a stringified list — edit the capability (fields or script upload); no interpreter/command was started; attempted interpreter/command: %s",
				strings.Join(argv, " ")))
	}

	// Interpreter field (board T-054): overrides the resolved head for
	// the check and the spawn — resolution precedence runs
	// interpreter-field > PATH/native on every host. PURE resolution, no
	// download.
	if p.cfg.Interpreter != "" {
		argv = append([]string{p.cfg.Interpreter}, argv[1:]...)
	}

	// Pre-exec interpreter check (board T-054 LEAN): the head must
	// resolve BEFORE any start attempt. A relative path head is checked
	// against the exec workspace (the child's cwd via cmd.Dir), a bare
	// head through LookPath. On failure the exec is never started, the
	// envelope is terminal with the qualified cause + attempted command,
	// and nothing retries.
	if res := p.resolveHead(argv[0], workspaceDir); res.class != resolved {
		return nil, nil, p.reject(res, argv)
	}

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = workspaceDir
	if p.cfg.StdinJSON == nil || *p.cfg.StdinJSON {
		cmd.Stdin = bytes.NewReader(params)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, provider.Retryable(provider.CodeTimeout, fmt.Sprintf("process %q did not finish within the task timeout", argv[0]))
		}
		if _, ok := err.(*exec.ExitError); ok {
			ran := exitCode(err)
			// Store-alias stub (board T-054): the Windows app-execution
			// alias resolves in PATH, starts, and dies with 9009 /
			// "Python was not found …" — an honest alias hint instead of
			// a cryptic exit code, terminal (no retries).
			if storeAliasStub(ran, stderr.String()) {
				return nil, nil, provider.Terminal(provider.CodeMissingInterpreter,
					fmt.Sprintf("process %q exited %d — Windows Store alias detected: real install via store-manager (python.org-Links deaktivieren in Settings → apps → app execution aliases); stderr: %s; attempted interpreter/command: %s",
						argv[0], ran, tail(stderr.String()), strings.Join(argv, " ")))
			}
			return nil, nil, provider.Terminal(provider.CodeCapabilityFailed, fmt.Sprintf("process %q exited %v: %s", argv[0], exitCode(err), tail(stderr.String())))
		}
		// The start itself failed — no process existed. A not-found error
		// right after a passed check is a deterministic miss (a workspace
		// file vanished between check and start): pre-exec-shaped
		// terminal feedback with the same hints, no retries. Every other
		// start failure (permissions, exec format, …) keeps the
		// honest retryable provider.unavailable.
		if errors.Is(err, fs.ErrNotExist) {
			if res := p.resolveHead(argv[0], workspaceDir); res.class != resolved {
				return nil, nil, p.reject(res, argv)
			}
			return nil, nil, provider.Retryable(provider.CodeProviderUnavail, fmt.Sprintf("starting %q: %v", argv[0], err))
		}
		return nil, nil, provider.Retryable(provider.CodeProviderUnavail, fmt.Sprintf("starting %q: %v", argv[0], err))
	}

	artifacts, execErr := p.collectArtifacts(workspaceDir)
	if execErr != nil {
		return nil, nil, execErr
	}

	result := map[string]any{"exit_code": 0}
	if s := strings.TrimSpace(stdout.String()); s != "" {
		result["stdout"] = truncate(s)
	}
	return result, artifacts, nil
}

func (p *Provider) collectArtifacts(workspaceDir string) ([]provider.Artifact, *provider.ExecError) {
	if p.cfg.ArtifactsGlob == "" {
		return nil, nil
	}
	matches, err := filepath.Glob(filepath.Join(workspaceDir, filepath.FromSlash(p.cfg.ArtifactsGlob)))
	if err != nil {
		return nil, provider.Terminal(provider.CodeCapabilityFailed, fmt.Sprintf("artifacts_glob %q: %v", p.cfg.ArtifactsGlob, err))
	}
	sort.Strings(matches)
	var artifacts []provider.Artifact
	for _, m := range matches {
		rel, err := filepath.Rel(workspaceDir, m)
		if err != nil {
			continue
		}
		artifacts = append(artifacts, provider.Artifact{
			Name: filepath.Base(rel),
			Path: filepath.ToSlash(rel),
		})
	}
	return artifacts, nil
}

func exitCode(err error) int {
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > stderrTail {
		return s[len(s)-stderrTail:]
	}
	return s
}

func truncate(s string) string {
	if len(s) > stdoutLimit {
		return s[:stdoutLimit]
	}
	return s
}
