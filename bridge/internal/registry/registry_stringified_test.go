package registry

// Board T-055: the `command` field decodes tolerantly at the registry —
// a stringified-list STRING (Python repr / JSON of a list that a
// transport collapsed to one string) builds a provider whose ONLY
// behavior is the qualified terminal missing_interpreter envelope (edit
// the capability; no start, no retries). Any other string scalar keeps
// the strict contract: command must be a list of argv strings.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iowap-org/iowap-bridge-daemon/internal/provider"
)

// Spec mode (T-044): the node serves its registry entry 1:1 — a mangled
// providers.yaml command rides the spec as a string scalar.
func TestInstantiateSpecStringifiedCommandTolerated(t *testing.T) {
	spec := map[string]any{
		"type":    "process",
		"command": `['python', 'scripts\systeminfo.py']`,
	}
	p, err := Instantiate("mangled.cap", spec)
	if err != nil {
		t.Fatalf("Instantiate: %v — the stringified-list string must build (the runner qualifies the exec), not 422", err)
	}
	_, _, execErr := p.Exec(context.Background(), "t1", json.RawMessage(`{}`), 10*time.Second, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter", execErr)
	}
	if !strings.Contains(execErr.Message, "stringified list") ||
		!strings.Contains(execErr.Message, "edit the capability (fields or script upload)") {
		t.Errorf("message %q lacks the qualified edit-the-capability hint", execErr.Message)
	}
	if strings.Contains(execErr.Message, "starting ") {
		t.Errorf("message %q looks like a start attempt (the dockerlog dead end)", execErr.Message)
	}
}

// A plain string scalar is NOT tolerated: a non-list command stays a
// spec/load error (the node-side T-055 validation keeps that shape out
// of the store in the first place).
func TestInstantiatePlainStringCommandStillInvalid(t *testing.T) {
	spec := map[string]any{
		"type":    "process",
		"command": "python scripts/tool.py",
	}
	if _, err := Instantiate("plain.cap", spec); err == nil {
		t.Error("Instantiate with a plain string command = nil error, want the strict contract error")
	}
}

// File registry (providers.yaml, the daemon watch path): the same
// tolerant decode — the mangled legacy entry loads and the exec carries
// the qualified envelope instead of the whole file dying on a type error.
// The fixture path uses forward slashes so the YAML needs no escapes.
func TestLoadStringifiedCommandTolerated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "providers.yaml")
	providersYaml := `providers:
- name: mangled.script
  type: process
  # single-quoted YAML scalar: the WHOLE string below is one command
  # value (the mangled repr the dockerlog showed), not a flow list.
  command: '[''python'', ''scripts/tool.py'']'
`
	if err := os.WriteFile(path, []byte(providersYaml), 0o600); err != nil {
		t.Fatalf("write providers: %v", err)
	}
	provs, err := Load(path)
	if err != nil || len(provs) != 1 {
		t.Fatalf("Load = (%d providers, %v), want 1 provider (tolerant decode, board T-055)", len(provs), err)
	}
	_, _, execErr := provs[0].Exec(context.Background(), "t1", json.RawMessage(`{}`), 10*time.Second, t.TempDir())
	if execErr == nil || execErr.Code != provider.CodeMissingInterpreter || execErr.Retryable {
		t.Fatalf("execErr = %v, want terminal missing_interpreter (qualified, no retries)", execErr)
	}
	if !strings.Contains(execErr.Message, "stringified list") {
		t.Errorf("message %q lacks the qualified hint", execErr.Message)
	}
}
