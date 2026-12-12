package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeEngine is the mocked docker engine client.
type fakeEngine struct {
	pingErr    error
	running    bool
	runningErr error
	exists     bool
	existsErr  error
	started    string
	startErr   error
}

func (f *fakeEngine) Ping(ctx context.Context) error { return f.pingErr }
func (f *fakeEngine) ContainerRunning(ctx context.Context, name string) (bool, error) {
	return f.running, f.runningErr
}
func (f *fakeEngine) ContainerExists(ctx context.Context, name string) (bool, error) {
	return f.exists, f.existsErr
}
func (f *fakeEngine) StartContainer(ctx context.Context, name string) error {
	f.started = name
	return f.startErr
}

// recordingRunner captures the compose invocation.
type recordingRunner struct {
	called bool
	yaml   []byte
	env    map[string]string
	err    error
}

func (r *recordingRunner) run(ctx context.Context, yaml []byte, env map[string]string) error {
	r.called = true
	r.yaml = yaml
	r.env = env
	return r.err
}

func opts(runner *recordingRunner) Options {
	return Options{
		BridgeToken:  "bridge-token",
		MCPBearer:    "iw_mcp_fixed_test_bearer",
		WorkspaceDir: "/ws",
		RunCompose:   runner.run,
	}
}

func TestRunEngineDownReturnsActionableError(t *testing.T) {
	eng := &fakeEngine{pingErr: errors.New("dial pipe: access denied")}
	res, err := Run(context.Background(), eng, opts(&recordingRunner{}))
	if err == nil {
		t.Fatal("expected an error when the engine is unreachable")
	}
	if !strings.Contains(err.Error(), "Docker Desktop") {
		t.Fatalf("error must point at Docker Desktop, got: %v", err)
	}
	if res.Bearer != "" {
		t.Fatal("no bearer must be generated when the engine is down")
	}
}

func TestRunContainerRunningSkipsBootstrap(t *testing.T) {
	runner := &recordingRunner{}
	eng := &fakeEngine{running: true}
	res, err := Run(context.Background(), eng, opts(runner))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Skipped {
		t.Fatal("expected Skipped=true when the container is running")
	}
	if res.Bearer != "" {
		t.Fatal("skip must not generate a bearer")
	}
	if runner.called {
		t.Fatal("skip must not run the compose profile")
	}
}

// An existing but stopped container is started as-is: its env (and with it
// the MCP bearer the user already configured) stays untouched — no recreate.
func TestRunRestartsExistingStoppedContainer(t *testing.T) {
	runner := &recordingRunner{}
	eng := &fakeEngine{exists: true, running: false}
	res, err := Run(context.Background(), eng, opts(runner))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Skipped || !res.Restarted {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Bearer != "" {
		t.Fatal("restart must not hand out the bearer for re-display (hash-only, DEC #6)")
	}
	if eng.started != ContainerName {
		t.Fatalf("StartContainer(%q) expected, got %q", ContainerName, eng.started)
	}
	if runner.called {
		t.Fatal("restart must not run the compose profile — that would recreate the container and rotate the bearer")
	}
}

func TestRunStartExistingContainerErrorSurfaces(t *testing.T) {
	eng := &fakeEngine{exists: true, startErr: errors.New("start failed")}
	_, err := Run(context.Background(), eng, opts(&recordingRunner{}))
	if err == nil || !strings.Contains(err.Error(), "start") {
		t.Fatalf("expected the start error to surface, got: %v", err)
	}
}

func TestRunCreatesContainerWithVendoredProfileAndEnv(t *testing.T) {
	runner := &recordingRunner{}
	eng := &fakeEngine{running: false}
	res, err := Run(context.Background(), eng, opts(runner))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Skipped || res.Bearer != "iw_mcp_fixed_test_bearer" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !runner.called {
		t.Fatal("compose must have been executed")
	}
	if !strings.Contains(string(runner.yaml), "iowap-universal-node") {
		t.Fatal("compose must receive the vendored universal-node profile")
	}
	want := map[string]string{
		"IOWAP_BRIDGE_TOKEN":  "bridge-token",
		"IOWAP_MCP_BEARER":    "iw_mcp_fixed_test_bearer",
		"IOWAP_WORKSPACE_DIR": "/ws",
	}
	for k, v := range want {
		if runner.env[k] != v {
			t.Fatalf("compose env[%s] = %q, want %q", k, runner.env[k], v)
		}
	}
}

func TestRunComposeFailureSurfacesError(t *testing.T) {
	runner := &recordingRunner{err: fmt.Errorf("exit status 1 — pull failed")}
	_, err := Run(context.Background(), &fakeEngine{}, opts(runner))
	if err == nil || !strings.Contains(err.Error(), "compose") {
		t.Fatalf("expected the compose error to surface, got: %v", err)
	}
}

func TestRunChecksContainerError(t *testing.T) {
	runner := &recordingRunner{}
	eng := &fakeEngine{runningErr: errors.New("inspect failed")}
	_, err := Run(context.Background(), eng, opts(runner))
	if err == nil {
		t.Fatal("expected an error when the running-check fails")
	}
	if runner.called {
		t.Fatal("must not run compose when the container state is unknown")
	}
}

func TestRunRequiresDeps(t *testing.T) {
	if _, err := Run(context.Background(), &fakeEngine{}, Options{RunCompose: func(context.Context, []byte, map[string]string) error { return nil }}); err == nil {
		t.Fatal("missing bridge token must fail")
	}
	if _, err := Run(context.Background(), &fakeEngine{}, Options{BridgeToken: "t", RunCompose: func(context.Context, []byte, map[string]string) error { return nil }}); err == nil {
		t.Fatal("missing MCP bearer must fail")
	}
	if _, err := Run(context.Background(), &fakeEngine{}, Options{BridgeToken: "t", MCPBearer: "b"}); err == nil {
		t.Fatal("missing compose runner must fail")
	}
	if _, err := Run(context.Background(), nil, opts(&recordingRunner{})); err == nil {
		t.Fatal("nil engine must fail")
	}
}

func TestVendoredComposeFileIsTheSourceOfTruth(t *testing.T) {
	// DEC #7: the daemon never invents its own container config — the
	// embedded file must be the (provenance-marked) iowap-docker profile.
	s := string(composeFile)
	if !strings.HasPrefix(s, "# Vendored from iowap-docker@") {
		t.Fatal("vendored file must carry a provenance comment")
	}
	for _, marker := range []string{
		"container_name: iowap-universal-node",
		`${IOWAP_BRIDGE_TOKEN:-}`,
		`${IOWAP_MCP_BEARER:-}`,
		`${IOWAP_WORKSPACE_DIR:-`,
		"127.0.0.1:7781:7781",
	} {
		if !strings.Contains(s, marker) {
			t.Fatalf("vendored profile lost marker %q", marker)
		}
	}
}

// The tray's node upgrade (board T-049) re-executes the SAME profile as
// the bootstrap — the accessor must hand out the embedded bytes, never a
// drifting second copy.
func TestProfileAccessorIsTheEmbeddedFile(t *testing.T) {
	if len(Profile()) == 0 {
		t.Fatal("Profile() must return the embedded compose profile")
	}
	if len(Profile()) != len(composeFile) {
		t.Fatalf("Profile() length = %d, embedded = %d", len(Profile()), len(composeFile))
	}
	for i := range composeFile {
		if Profile()[i] != composeFile[i] {
			t.Fatalf("Profile() byte %d differs from the embedded file", i)
		}
	}
}

// --- ExecComposeOverride (argv construction through a fake docker) ----------

// fakeDockerShim prepends a PATH dir whose "docker" records its argv
// (NUL-separated at $FAKE_DOCKER_RECORD) and snapshots every *.yml
// argument under $FAKE_DOCKER_SNAP, so the test can read the temp files
// it was handed before ExecComposeOverride removes them.
func fakeDockerShim(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("PATH-shim fake docker needs a POSIX shell")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\0' "$@" >> "$FAKE_DOCKER_RECORD"
i=0
for a in "$@"; do
	case "$a" in
		*.yml) cp "$a" "$FAKE_DOCKER_SNAP/yml$i"; i=$((i+1)) ;;
	esac
done
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatalf("writing fake docker: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func argvOf(t *testing.T, record string) []string {
	t.Helper()
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("reading fake docker record: %v", err)
	}
	var argv []string
	for _, a := range bytes.Split(raw, []byte{0}) {
		if len(a) > 0 {
			argv = append(argv, string(a))
		}
	}
	return argv
}

// The upgrade path (board T-049, digest-pin follow-up) hands compose
// the profile AND the override: `docker compose -f <profile> -f
// <override> <args…>` — the merge order is load-bearing (the override's
// image pin must win).
func TestExecComposeOverrideMergesProfileBehindOverride(t *testing.T) {
	fakeDockerShim(t)
	record := filepath.Join(t.TempDir(), "argv")
	snap := t.TempDir()
	env := map[string]string{"FAKE_DOCKER_RECORD": record, "FAKE_DOCKER_SNAP": snap}
	profile := []byte("services:\n  universal-node:\n    image: ghcr.io/iowap-org/iowap-universal-node:latest\n")
	override := []byte("services:\n  universal-node:\n    image: ghcr.io/iowap-org/iowap-universal-node@sha256:" + strings.Repeat("f", 64) + "\n")
	if _, err := ExecComposeOverride(context.Background(), profile, override, env, "pull"); err != nil {
		t.Fatalf("ExecComposeOverride: %v", err)
	}
	argv := argvOf(t, record)
	if len(argv) != 6 {
		t.Fatalf("fake docker argv = %v, want \"compose -f <p> -f <o> pull\"", argv)
	}
	if argv[0] != "compose" || argv[1] != "-f" || argv[3] != "-f" || argv[5] != "pull" {
		t.Fatalf("fake docker argv = %v, want compose -f profile -f override pull", argv)
	}
	profileRead, err := os.ReadFile(filepath.Join(snap, "yml0"))
	if err != nil || string(profileRead) != string(profile) {
		t.Fatalf("first -f file lost the profile: %v %q", err, profileRead)
	}
	overrideRead, err := os.ReadFile(filepath.Join(snap, "yml1"))
	if err != nil || string(overrideRead) != string(override) {
		t.Fatalf("second -f file is not the override: %v %q", err, overrideRead)
	}
}

// Without an override the pathway must be byte-for-byte the old single
// file invocation (`docker compose -f <profile> <args…>`) — the
// bootstrap never grows a second -f by accident.
func TestExecComposeStepsStaysSingleFileArgv(t *testing.T) {
	fakeDockerShim(t)
	record := filepath.Join(t.TempDir(), "argv")
	snap := t.TempDir()
	env := map[string]string{"FAKE_DOCKER_RECORD": record, "FAKE_DOCKER_SNAP": snap}
	profile := []byte("services:\n  universal-node:\n    image: ghcr.io/iowap-org/iowap-universal-node:latest\n")
	if _, err := ExecComposeSteps(context.Background(), profile, env, "up", "-d"); err != nil {
		t.Fatalf("ExecComposeSteps: %v", err)
	}
	argv := argvOf(t, record)
	if len(argv) != 5 || argv[0] != "compose" || argv[1] != "-f" || argv[3] != "up" || argv[4] != "-d" {
		t.Fatalf("fake docker argv = %v, want compose -f profile up -d", argv)
	}
	profileRead, err := os.ReadFile(filepath.Join(snap, "yml0"))
	if err != nil || string(profileRead) != string(profile) {
		t.Fatalf("the single -f file lost the profile: %v %q", err, profileRead)
	}
	if _, statErr := os.Stat(filepath.Join(snap, "yml1")); !os.IsNotExist(statErr) {
		t.Fatal("no second compose file must exist without an override")
	}
}
