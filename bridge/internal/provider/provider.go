// Package provider defines the bridge-provider contract (SPEC §3/§5):
// every host capability is exposed by a Provider that reports a manifest
// entry and executes tasks.
package provider

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"time"
)

// Manifest health values (SPEC §3).
const (
	HealthOK       = "ok"
	HealthDegraded = "degraded"
	HealthDown     = "down"
)

// Error codes (SPEC §5).
const (
	CodeCapabilityFailed = "capability.failed" // terminal
	CodeInvalidParams    = "invalid_params"    // terminal
	CodeProviderUnavail  = "provider.unavailable"
	CodeTimeout          = "timeout"
	// CodeMissingInterpreter is a terminal exec error for a command head
	// that does not resolve on this host (board T-054 LEAN): the pre-exec
	// interpreter check refuses the start, the envelope carries the
	// qualified hint (store manager / winget / interpreter field) plus the
	// attempted interpreter/command, and nothing retries a missing thing.
	CodeMissingInterpreter = "missing_interpreter"
)

// --- Stringified-list command shapes (board T-055) --------------------------
//
// The field failure (dockerlog.txt): a command value arrives as ONE string
// carrying a list literal (Python repr / JSON of a list) — `['python',
// 'scripts\\systeminfo.1.1.py']` — the transport that should have kept
// argv FIELDS collapsed it to text, and a comma re-split turned the head
// into `['python'` (exec: executable not found, 3 honest retries, dead end).
// The daemon refuses such a command BEFORE any start: terminal
// missing_interpreter envelope, edit-the-capability hint, no retries.

var (
	// reBracketHead: the VALUE ITSELF opens a list literal — an optional
	// leading quote (the double-stringified form) then `[` with a quote
	// right behind (raw `['`/`["` or escaped `[\"`). Anchored so a
	// program head with a later bracket payload (`jq ["a", "b"]`) keeps
	// executing; the comma-split transport form anchors the residue to
	// element 0, which is where the head survives.
	reBracketHead = regexp.MustCompile(`^\s*(?:\\*["'])?\s*\\*\[\s*(?:\\*["'])`)
	// reListSep: a quote-comma-quote pair — two quoted elements joined by
	// a list separator (`", "`, `', '`, `\", \": the repr/JSON of ≥2
	// elements without brackets).
	reListSep = regexp.MustCompile(`["']\s*,\s*(?:\\?["'])`)
	// reJSONArg: a quote immediately followed by `:` — a JSON
	// object/array-KEY signature (`{"a": "b"}'). A list literal never
	// carries a quote-colon, so an argument with this shape is payload
	// quoting, NOT a collapsed list, and stays executable.
	reJSONArg = regexp.MustCompile(`["']\s*:`)
	// reQuoteStart: the value opens with a quote (the bare
	// quote-comma-quote list literals start quoted).
	reQuoteStart = regexp.MustCompile(`^\s*(?:\\*["'])`)
)

// StringifiedListShape reports whether ONE command value carries the
// recognizable shape of a stringified list (board T-055): a bracketed
// quoted list opening the value (the repr/JSON/dockerlog forms, plus the
// comma-split head residue), or a quoted value containing a
// quote-comma-quoted-elements list. Quoted payload in a clean command
// (`echo "a, b"`, `--json '{"a": "b"}'`, `jq ["a", "b"]`) does not match —
// quoting stays legitimate.
func StringifiedListShape(text string) bool {
	if reBracketHead.MatchString(text) {
		return true
	}
	if reJSONArg.MatchString(text) || !reQuoteStart.MatchString(text) {
		return false // JSON payload or a program-first command line
	}
	return reListSep.MatchString(text)
}

// StringifiedList applies the shape detection to a whole argv: any element
// opening a bracketed-quoted list head qualifies (the comma-split form
// leaves `['python',` in its first element); for a single-element command
// the full shape check runs (an unbracketed repr list rides as one value).
func StringifiedList(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	if len(argv) == 1 {
		return StringifiedListShape(argv[0])
	}
	for _, el := range argv {
		if reBracketHead.MatchString(el) {
			return true
		}
	}
	return false
}

// CapNamePattern is the manifest capability name pattern (SPEC §3,
// names arrive WITHOUT the node-side "host." prefix).
var CapNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{1,63}$`)

// ValidCapName reports whether name matches the manifest pattern.
func ValidCapName(name string) bool {
	return CapNamePattern.MatchString(name)
}

// Artifact references a file the provider wrote under the workspace dir.
// Path is relative to the workspace root (the node reads it via the
// shared workspace volume, SPEC §5).
type Artifact struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ExecError is a task-level failure returned by Exec. The HTTP layer
// maps it onto a 200 "failed" response; Retryable drives the node's
// terminal-vs-requeue decision.
type ExecError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *ExecError) Error() string { return e.Code + ": " + e.Message }

// Terminal returns a terminal (non-retryable) exec error.
func Terminal(code, msg string) *ExecError {
	return &ExecError{Code: code, Message: msg}
}

// Retryable returns a retryable exec error.
func Retryable(code, msg string) *ExecError {
	return &ExecError{Code: code, Message: msg, Retryable: true}
}

// Capability is one manifest entry (SPEC §3). InputSchema is the raw
// JSON Schema passed through 1:1 — the node never re-validates.
type Capability struct {
	Name        string
	Summary     string
	InputSchema json.RawMessage
	LongRun     bool
	Health      string
	// MaxParallel and Cost come from providers.yaml (board T-030: the
	// Node dashboard writes max_parallel/cost). MaxParallel is the
	// per-capability concurrency slot count, Cost the scheduling point
	// cost. Both default to 1 — the registry normalizes them before the
	// value reaches the manifest.
	MaxParallel int
	Cost        int
}

// Provider is one host capability source.
type Provider interface {
	Capability() Capability
	// Exec runs one task. params is the raw "params" object from the
	// exec request. The provider writes any output files under
	// workspaceDir and returns their workspace-relative paths.
	Exec(ctx context.Context, taskID string, params json.RawMessage, timeout time.Duration, workspaceDir string) (map[string]any, []Artifact, *ExecError)
}

// HealthProber is optionally implemented by providers whose health is
// observed in the background (probe loop, optional process start).
type HealthProber interface {
	// ProbeOnce performs one health probe and returns the resulting
	// health value (provider.HealthOK / HealthDown).
	ProbeOnce(ctx context.Context) string
	// StartHealthLoop probes every interval until ctx is done.
	StartHealthLoop(ctx context.Context, interval time.Duration)
	// Health returns the current health value.
	Health() string
}

// SanitizeRelPath cleans a workspace-relative artifact path and rejects
// anything that could escape the workspace: absolute paths, ".."
// segments, and backslashes (Windows separators would resolve outside
// the intended tree). Returns the cleaned POSIX-style path.
func SanitizeRelPath(rel string) (string, bool) {
	if rel == "" || strings.ContainsRune(rel, '\\') {
		return "", false
	}
	if strings.ContainsRune(rel, ':') {
		return "", false // drive letters ("C:/...") and other device syntax
	}
	if path.IsAbs(rel) {
		return "", false
	}
	cleaned := path.Clean(rel)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return cleaned, true
}
