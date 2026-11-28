package process

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/iowap-org/iowap-bridge-daemon/internal/provider"
)

// The process tests spawn real shell commands — POSIX only (CI and the
// local check run the golang:1.23 linux image).
func needShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("process provider tests need a POSIX shell")
	}
}

func testConfig(command []string) Config {
	return Config{Name: "script.cleanup", Summary: "Run a script", Command: command}
}

// Happy path: argv substitution, stdin JSON, stdout in the result and
// artifact glob collection.
func TestExecHappyPath(t *testing.T) {
	needShell(t)
	ws := t.TempDir()
	// Script: read the stdin JSON, write two artifacts, echo a line.
	script := `
in=$(cat)
echo "$in" > in.json
mkdir -p out
echo "A" > out/a.png
echo "B" > out/b.png
echo "done"`
	cfg := testConfig([]string{"sh", "-c", script})
	cfg.ArtifactsGlob = "out/*.png"
	p := New(cfg)

	result, artifacts, execErr := p.Exec(context.Background(), "t-1",
		json.RawMessage(`{"target":"x","n":2}`), time.Minute, ws)
	if execErr != nil {
		t.Fatalf("Exec: %v", execErr)
	}

	// stdin received the raw params JSON.
	raw, err := os.ReadFile(filepath.Join(ws, "in.json"))
	if err != nil || strings.TrimSpace(string(raw)) != `{"target":"x","n":2}` {
		t.Errorf("stdin JSON = %q, err %v", raw, err)
	}
	// Artifacts globbed, sorted, workspace-relative.
	if len(artifacts) != 2 || artifacts[0].Path != "out/a.png" || artifacts[0].Name != "a.png" ||
		artifacts[1].Path != "out/b.png" {
		t.Errorf("artifacts = %+v", artifacts)
	}
	// Result carries exit code and stdout.
	if result["exit_code"] != 0 || result["stdout"] != "done" {
		t.Errorf("result = %v", result)
	}
}

// Argv templates substitute params and the task ID; a missing variable is
// invalid_params.
func TestExecArgvSubstitution(t *testing.T) {
	needShell(t)
	ws := t.TempDir()
	p := New(testConfig([]string{"sh", "-c", `echo "$1" > out.txt`, "echo", "{{task_id}}-{{name}}"}))
	result, _, execErr := p.Exec(context.Background(), "t-7", json.RawMessage(`{"name":"doc"}`), time.Minute, ws)
	if execErr != nil {
		t.Fatalf("Exec: %v", execErr)
	}
	raw, _ := os.ReadFile(filepath.Join(ws, "out.txt"))
	if strings.TrimSpace(string(raw)) != "t-7-doc" {
		t.Errorf("argv substitution produced %q", raw)
	}
	if result["exit_code"] != 0 {
		t.Errorf("result = %v", result)
	}

	// Missing variable → terminal invalid_params, nothing executed.
	p = New(testConfig([]string{"sh", "-c", `echo boom > shouldNotExist.txt`, "echo", "{{missing}}"}))
	_, _, execErr = p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, ws)
	if execErr == nil || execErr.Code != provider.CodeInvalidParams {
		t.Errorf("missing variable: %v", execErr)
	}
	if _, err := os.Stat(filepath.Join(ws, "shouldNotExist.txt")); err == nil {
		t.Error("command ran despite missing substitution variable")
	}
}

// Non-object params are invalid_params.
func TestExecNonObjectParams(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "true"}))
	if _, _, err := p.Exec(context.Background(), "t", json.RawMessage(`[1]`), time.Minute, ""); err == nil || err.Code != provider.CodeInvalidParams {
		t.Errorf("err = %v, want invalid_params", err)
	}
}

// A non-zero exit is a terminal capability.failed carrying the stderr tail.
func TestExecNonZeroExit(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "echo some stderr >&2; exit 3"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeCapabilityFailed || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal capability.failed", execErr)
	}
	if !strings.Contains(execErr.Message, "some stderr") {
		t.Errorf("message %q lacks the stderr tail", execErr.Message)
	}
}

// An unresolvable command head never reaches the start: the pre-exec
// interpreter check fails first and the envelope is terminal
// missing_interpreter with the qualified hint + the attempted command
// (board T-054 fail-fast — no process start, no retries).
func TestExecMissingInterpreterPreExecFailFast(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"definitely-missing-iowap-xyz", "--version"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil {
		t.Fatal("Exec returned nil error, want missing_interpreter")
	}
	if execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "PATH/interpreter-Feld prüfen") {
		t.Errorf("message %q lacks the generic head hint", execErr.Message)
	}
	if !strings.Contains(execErr.Message, "attempted interpreter/command: definitely-missing-iowap-xyz --version") {
		t.Errorf("message %q lacks the attempted interpreter/command", execErr.Message)
	}
	// The pre-exec envelope is not the old start-failure wrapper: a
	// "starting …"-shaped message would mean a start WAS attempted.
	if strings.Contains(execErr.Message, "starting ") {
		t.Errorf("message %q looks like a start attempt — the check must fail BEFORE any start", execErr.Message)
	}
}

// The python head class carries the Windows Store python-manager hint.
func TestExecMissingInterpreterPythonStoreHint(t *testing.T) {
	needShell(t)
	t.Setenv("PATH", t.TempDir()) // python resolvable nowhere
	p := New(testConfig([]string{"python3", "-c", "print('x')"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter {
		t.Fatalf("execErr = %v, want missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "Windows Store python manager") ||
		!strings.Contains(execErr.Message, "interpreter: im providers-Entry") {
		t.Errorf("message %q lacks the store-manager/interpreter-field hint", execErr.Message)
	}
}

// js-side head class: node carries the winget hint (generic head map,
// no script-type whitelist).
func TestExecMissingInterpreterNodeHint(t *testing.T) {
	needShell(t)
	t.Setenv("PATH", t.TempDir())
	p := New(testConfig([]string{"node.exe", "server.js"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter {
		t.Fatalf("execErr = %v, want missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "winget install NodeJS") {
		t.Errorf("message %q lacks the winget hint", execErr.Message)
	}
}

// Store-alias stub (board T-054): the stub head resolves in PATH,
// starts and dies printing "Python was not found …" — qualified alias
// hint, terminal, no retries. The TEXT signal alone triggers it (on
// POSIX the exit code wraps to 113, proving the two signals are
// independent).
func TestExecStoreAliasStubTextHint(t *testing.T) {
	needShell(t)
	ws := t.TempDir()
	stub := `echo "Python was not found; run without arguments to install from the Microsoft Store, or disable this shortcut from Settings > Apps > App execution aliases." >&2; exit 2`
	p := New(testConfig([]string{"sh", "-c", stub}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, ws)
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "Windows Store alias detected") ||
		!strings.Contains(execErr.Message, "app execution aliases") {
		t.Errorf("message %q lacks the alias hint", execErr.Message)
	}
	if !strings.Contains(execErr.Message, "attempted interpreter/command: sh -c") {
		t.Errorf("message %q lacks the attempted interpreter/command", execErr.Message)
	}
}

// Unit test of the stub detector: either signal alone fires (9009 is
// the Windows exit code, the text is the stub echo).
func TestStoreAliasStubDetector(t *testing.T) {
	if !storeAliasStub(9009, "") {
		t.Error("exit 9009 alone must detect the store alias stub")
	}
	if !storeAliasStub(2, "Python was not found; run without arguments to install from the Microsoft Store.") {
		t.Error("the store text alone must detect the stub")
	}
	if !storeAliasStub(2, "python was not found") {
		t.Error("detection is case-insensitive")
	}
	if storeAliasStub(0, "") || storeAliasStub(1, "normal stderr") {
		t.Error("a normal run must not misfire the stub detector")
	}
}

// A relative script head missing in the workspace is the file-fail
// class: terminal, re-upload hint with the absolute path, attempted
// command — and definitively NO process start (board T-054).
func TestExecScriptFileMissingHint(t *testing.T) {
	needShell(t)
	ws := t.TempDir()
	p := New(testConfig([]string{"scripts/tool.py", "--run"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, ws)
	if execErr == nil {
		t.Fatal("Exec returned nil error, want the file-fail hint")
	}
	if execErr.Code != provider.CodeCapabilityFailed || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal capability.failed", execErr)
	}
	if !strings.Contains(execErr.Message, "script not found at "+filepath.ToSlash(filepath.Join(ws, "scripts", "tool.py"))) {
		t.Errorf("message %q lacks the absolute script path", execErr.Message)
	}
	if !strings.Contains(execErr.Message, "re-upload via dashboard (capability edit → script upload)") {
		t.Errorf("message %q lacks the re-upload hint", execErr.Message)
	}
	if !strings.Contains(execErr.Message, "attempted interpreter/command: scripts/tool.py --run") {
		t.Errorf("message %q lacks the attempted command", execErr.Message)
	}
}

// An ABSOLUTE head that misses on the host is the interpreter/command
// class (not the script-re-upload class): missing_interpreter with the
// generic hint, Windows drive paths included (the exe runs on Windows).
func TestExecAbsoluteHeadMissingIsInterpreterClass(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"C:\\iowap\\bin\\iowap-cmd.exe", "--run"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter {
		t.Fatalf("execErr = %v, want missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "PATH/interpreter-Feld prüfen") {
		t.Errorf("message %q lacks the generic hint", execErr.Message)
	}
	if strings.Contains(execErr.Message, "re-upload via dashboard") {
		t.Errorf("an absolute binary head must not get the script re-upload hint")
	}
}

// The `interpreter:` field wins resolution over the raw command head:
// the spawn uses the field, not the templated head.
func TestExecInterpreterFieldOverridesHead(t *testing.T) {
	needShell(t)
	cfg := testConfig([]string{"python", "--version", "from-interpreter-field"})
	cfg.Interpreter = "/bin/echo"
	p := New(cfg)
	result, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr != nil {
		t.Fatalf("Exec: %v", execErr)
	}
	if result["exit_code"] != 0 || !strings.Contains(result["stdout"].(string), "from-interpreter-field") {
		t.Errorf("result = %v, want echo-fed stdout (interpreter field must spawn, not python)", result)
	}
}

// A missing interpreter-field value fails the check with the field's
// own name in the qualified hint.
func TestExecInterpreterFieldMissing(t *testing.T) {
	needShell(t)
	cfg := testConfig([]string{"python", "tool.py"})
	cfg.Interpreter = "iowap-missing-interp"
	p := New(cfg)
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter {
		t.Fatalf("execErr = %v, want missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "iowap-missing-interp") {
		t.Errorf("message %q lacks the interpreter value", execErr.Message)
	}
}

// A start failure that is NOT a missing file (directory-as-head →
// permission/exec error) keeps the honest retryable
// provider.unavailable — T-054 is fail-fast for MISSING things only.
func TestExecStartFailureNonMissingKeepsRetryable(t *testing.T) {
	needShell(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "iowap-dir-head"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(testConfig([]string{filepath.Join(dir, "iowap-dir-head")}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeProviderUnavail || !execErr.Retryable {
		t.Errorf("execErr = %v, want retryable provider.unavailable (non-missing start failure keeps today's class)", execErr)
	}
}

// Native resolution is untouched: a PATH-resolved head (the .ps1 case —
// powershell is host-bound) runs through the same unmodified flow.
func TestExecPs1NativeResolutionUnaffected(t *testing.T) {
	needShell(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "iowap-ps"), []byte("#!/bin/sh\necho ps1-ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	p := New(testConfig([]string{"iowap-ps", "-File", "script.ps1"}))
	result, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr != nil || result["exit_code"] != 0 || !strings.Contains(result["stdout"].(string), "ps1-ok") {
		t.Errorf("result = %v, err = %v, want the native head to run untouched", result, execErr)
	}
}

// Exceeding the timeout kills the process → retryable timeout.
func TestExecTimeout(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "sleep 5"}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), 100*time.Millisecond, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeTimeout || !execErr.Retryable {
		t.Errorf("execErr = %v, want retryable timeout", execErr)
	}
}

// stdin_json: false keeps the params away from the process stdin.
func TestExecStdinDisabled(t *testing.T) {
	needShell(t)
	ws := t.TempDir()
	no := false
	cfg := testConfig([]string{"sh", "-c", `wc -c < /dev/stdin > bytes.txt`})
	cfg.StdinJSON = &no
	p := New(cfg)
	if _, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{"a":1}`), time.Minute, ws); execErr != nil {
		t.Fatalf("Exec: %v", execErr)
	}
	raw, _ := os.ReadFile(filepath.Join(ws, "bytes.txt"))
	if strings.TrimSpace(string(raw)) != "0" {
		t.Errorf("stdin had %q bytes content", raw)
	}
}

// No artifacts_glob → no artifacts, no error.
func TestExecNoGlob(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "true"}))
	_, artifacts, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr != nil || artifacts != nil {
		t.Errorf("artifacts = %v, err = %v", artifacts, execErr)
	}
}

// An empty glob match set is fine (the command simply produced nothing).
func TestExecGlobNoMatches(t *testing.T) {
	needShell(t)
	cfg := testConfig([]string{"sh", "-c", "true"})
	cfg.ArtifactsGlob = "out/*.png"
	p := New(cfg)
	_, artifacts, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr != nil || len(artifacts) != 0 {
		t.Errorf("artifacts = %v, err = %v", artifacts, execErr)
	}
}

// An invalid glob pattern fails the task terminally.
func TestExecInvalidGlob(t *testing.T) {
	needShell(t)
	cfg := testConfig([]string{"sh", "-c", "true"})
	cfg.ArtifactsGlob = "out/[" // malformed pattern
	p := New(cfg)
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeCapabilityFailed {
		t.Errorf("execErr = %v, want capability.failed", execErr)
	}
}

// --- Health --------------------------------------------------------------------

func TestHealthResolvable(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "true"}))
	if got := p.ProbeOnce(context.Background()); got != provider.HealthOK {
		t.Errorf("ProbeOnce = %q, want ok", got)
	}
	if got := p.Health(); got != provider.HealthOK {
		t.Errorf("Health = %q, want ok", got)
	}

	missing := New(testConfig([]string{"/nonexistent/binary-xyz"}))
	for i := 0; i < 3; i++ {
		if got := missing.ProbeOnce(context.Background()); got != provider.HealthDown {
			t.Errorf("probe %d = %q, want down", i+1, got)
		}
	}
	cap := missing.Capability()
	if cap.Health != provider.HealthDown || cap.Name != "script.cleanup" {
		t.Errorf("capability = %+v", cap)
	}
}

// T-054: the probe logs the QUALIFIED cause — same resolution core as
// the pre-exec check, advisory semantics unchanged.
func TestProbeReturnsQualifiedCause(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", "true"}))
	if got := p.ProbeReason(); got != "" {
		t.Errorf("ProbeReason (resolvable) = %q, want empty", got)
	}

	missing := New(testConfig([]string{"definitely-missing-iowap-xyz"}))
	if got := missing.ProbeOnce(context.Background()); got != provider.HealthDown {
		t.Errorf("ProbeOnce = %q, want down", got)
	}
	if got := missing.ProbeReason(); got == "" || !strings.Contains(got, "PATH/interpreter-Feld prüfen") {
		t.Errorf("ProbeReason (missing) = %q, want the qualified generic cause", got)
	}

	// The python class shows the store-manager hint in the probe cause.
	t.Setenv("PATH", t.TempDir())
	py := New(testConfig([]string{"python", "-V"}))
	_ = py.ProbeOnce(context.Background())
	if got := py.ProbeReason(); !strings.Contains(got, "Windows Store python manager") {
		t.Errorf("ProbeReason (python) = %q, want the store-manager hint", got)
	}
}

// An empty command is never healthy.
func TestHealthEmptyCommand(t *testing.T) {
	p := New(Config{Name: "x"})
	if got := p.Health(); got != provider.HealthDown {
		t.Errorf("Health = %q, want down", got)
	}
}

// T-048 (advisory probe accuracy): a RELATIVE script path resolves
// against the daemon's process cwd — probe-ok exactly when the file
// exists there; the health field is advisory metadata either way.
func TestHealthRelativeScriptResolvesAgainstDaemonCwd(t *testing.T) {
	needShell(t)
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "scripts"), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "scripts", "tool.py"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	old, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	defer os.Chdir(old)
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	present := New(testConfig([]string{"scripts/tool.py", "--run"}))
	if got := present.ProbeOnce(context.Background()); got != provider.HealthOK {
		t.Errorf("ProbeOnce (script present relative to daemon cwd) = %q, want ok", got)
	}

	// Same entry, but the file is gone → probes down (still only the
	// advisory field changes; the manifest keeps the entry).
	absent := New(testConfig([]string{"scripts/tool.py", "--run"}))
	if err := os.Remove(filepath.Join(tmp, "scripts", "tool.py")); err != nil {
		t.Fatalf("remove script: %v", err)
	}
	for i := 0; i < 3; i++ {
		if got := absent.ProbeOnce(context.Background()); got != provider.HealthDown {
			t.Errorf("probe %d (script gone) = %q, want down", i+1, got)
		}
	}
}
