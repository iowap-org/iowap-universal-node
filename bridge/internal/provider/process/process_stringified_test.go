package process

// Board T-055: a command value that arrived as a STRINGIFIED LIST (a
// Python repr / JSON of a list — the dockerlog `starting "['python'"`
// shape) is refused BEFORE the pre-exec interpreter check and any start:
// terminal missing_interpreter envelope with the edit-the-capability hint,
// no start, no retries. Clean commands with quoted payload keep running —
// the detector must not break real quoting.

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/iowap-org/iowap-bridge-daemon/internal/provider"
)

func TestExecStringifiedCommandTerminalEnvelope(t *testing.T) {
	needShell(t)
	// The dockerlog field form rides the spec/spec-decode as ONE element.
	p := New(testConfig([]string{`['python', 'scripts\systeminfo.py']`}))
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil {
		t.Fatal("Exec returned nil error, want missing_interpreter")
	}
	if execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "stringified list") ||
		!strings.Contains(execErr.Message, "edit the capability") {
		t.Errorf("message %q lacks the edit-the-capability hint", execErr.Message)
	}
	if !strings.Contains(execErr.Message, "attempted interpreter/command") {
		t.Errorf("message %q lacks the attempted interpreter/command", execErr.Message)
	}
	// No start was ever attempted: the "starting …" wrapper (the
	// dockerlog failure shape) must not appear.
	if strings.Contains(execErr.Message, "starting ") {
		t.Errorf("message %q looks like a start attempt", execErr.Message)
	}
}

// The comma-split transport form: the bracket head survives in element 0
// and the interpreter field CANNOT heal the broken command — the guard
// runs before the head merge (T-054 interpreter-override cannot turn a
// list literal into a runnable argv).
func TestExecStringifiedCommandSurvivesInterpreterField(t *testing.T) {
	needShell(t)
	cfg := testConfig([]string{"['python',", `'scripts\x.py']`})
	cfg.Interpreter = "/bin/sh"
	p := New(cfg)
	_, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter (interpreter field does not heal a stringified command)", execErr)
	}
	if !strings.Contains(execErr.Message, "stringified list") {
		t.Errorf("message %q lacks the stringified qualification", execErr.Message)
	}
}

// A clean command carrying quoted payload (`sh -c 'echo "a, b"'` — a
// quoted list INSIDE one token, program head first) keeps running: the
// detector is the edit-the-capability hint, not a quoting gate.
func TestExecCorrectCommandWithPayloadQuotesUnaffected(t *testing.T) {
	needShell(t)
	p := New(testConfig([]string{"sh", "-c", `echo "a, b"`}))
	result, _, execErr := p.Exec(context.Background(), "t", json.RawMessage(`{}`), time.Minute, t.TempDir())
	if execErr != nil {
		t.Fatalf("Exec: %v (a clean quoted-payload command must run unchanged)", execErr)
	}
	if result["stdout"] != `a, b` {
		t.Errorf("stdout = %v, want 'a, b'", result["stdout"])
	}
}

// The probe carries the qualification too (advisory, but honest about
// WHY the head will never resolve).
func TestProbeQualifiesStringifiedCommand(t *testing.T) {
	needShell(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX-only probe expectations")
	}
	p := New(testConfig([]string{`['python', 'scripts\tool.py']`}))
	if got := p.ProbeReason(); !strings.Contains(got, "stringified list") {
		t.Errorf("ProbeReason = %q, want the stringified qualifier", got)
	}
}
