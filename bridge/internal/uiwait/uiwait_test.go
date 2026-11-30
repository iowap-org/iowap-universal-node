package uiwait

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// recorder captures the sleep choreography (initial delay first, one
// Interval between probes — board T-059: 1–2 s rhythm, 5 failed checks →
// give up + error, NO browser).
type recorder struct {
	sleeps []time.Duration
}

func (r *recorder) sleeper(ctx context.Context, d time.Duration) error {
	r.sleeps = append(r.sleeps, d)
	return nil
}

// failN returns a prober failing the first n calls, then succeeding.
func failN(times int) (Prober, *int) {
	calls := 0
	prober := func(ctx context.Context, url string) error {
		calls++
		if calls > times {
			return nil
		}
		return fmt.Errorf("not listening yet (call %d)", calls)
	}
	return prober, &calls
}

func alwaysFail(ctx context.Context, url string) error {
	return fmt.Errorf("connection refused")
}

func TestWaitReadyFirstProbeSucceedsAfterInitialDelay(t *testing.T) {
	rec := &recorder{}
	prober := func(ctx context.Context, url string) error { return nil }
	if err := WaitReady(context.Background(), "http://127.0.0.1:7783", prober, rec.sleeper, Options{InitialDelay: 1500 * time.Millisecond}); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	want := []time.Duration{1500 * time.Millisecond}
	if len(rec.sleeps) != 1 || rec.sleeps[0] != want[0] {
		t.Fatalf("sleep choreography = %v, want initial delay only %v", rec.sleeps, want)
	}
}

func TestWaitReadyRetriesThenSucceeds(t *testing.T) {
	rec := &recorder{}
	prober, calls := failN(2)
	if err := WaitReady(context.Background(), "http://127.0.0.1:7783", prober, rec.sleeper, Options{InitialDelay: 1500 * time.Millisecond, Interval: 1500 * time.Millisecond}); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if *calls != 3 {
		t.Fatalf("probes = %d, want 3 (two failures then success)", *calls)
	}
	if len(rec.sleeps) != 3 || rec.sleeps[0] != 1500*time.Millisecond || rec.sleeps[1] != 1500*time.Millisecond || rec.sleeps[2] != 1500*time.Millisecond {
		t.Fatalf("sleep choreography = %v, want initial + one Interval per retry", rec.sleeps)
	}
}

func TestWaitReadyGivesUpAfterFiveFailedProbes(t *testing.T) {
	rec := &recorder{}
	url := "http://127.0.0.1:7783"
	err := WaitReady(context.Background(), url, alwaysFail, rec.sleeper, Options{InitialDelay: 1500 * time.Millisecond, Interval: 1500 * time.Millisecond})
	if err == nil {
		t.Fatalf("WaitReady: nil error after 5 failed probes")
	}
	for _, want := range []string{"not ready", "5", url} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not carry %q", err.Error(), want)
		}
	}
	// 5 probes: the initial delay + 4 Interval sleeps in between.
	if len(rec.sleeps) != 5 {
		t.Fatalf("sleeps = %d (%v), want 5 (initial + 4 between-probe)", len(rec.sleeps), rec.sleeps)
	}
}

func TestWaitReadyMaxTriesDefaultIsFive(t *testing.T) {
	// Zero Options must ride the T-059 defaults (1–2 s rhythm, 5 tries).
	rec := &recorder{}
	err := WaitReady(context.Background(), "http://x", alwaysFail, rec.sleeper, Options{})
	if err == nil || !strings.Contains(err.Error(), "5") {
		t.Fatalf("zero-options give-up error = %v, want the 5-try contract", err)
	}
	if len(rec.sleeps) != 5 {
		t.Fatalf("sleeps = %d, want 5", len(rec.sleeps))
	}
	if rec.sleeps[0] != 1500*time.Millisecond || rec.sleeps[1] != 1500*time.Millisecond {
		t.Fatalf("default delays = %v, want 1.5 s rhythm", rec.sleeps)
	}
}

func TestWaitReadyContextCancelledDuringSleep(t *testing.T) {
	// A cancelled context must end the wait — never an endless loop while
	// the daemon is shutting down.
	prober := func(ctx context.Context, url string) error { return fmt.Errorf("nope") }
	cancelled := func(ctx context.Context, d time.Duration) error { return context.Canceled }
	err := WaitReady(context.Background(), "http://127.0.0.1:7783", prober, cancelled, Options{})
	if err == nil {
		t.Fatalf("cancelled sleep swallowed")
	}
}

func TestProbeHTTPReadyWhenServerAnswers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		_, _ = w.Write([]byte("onboarding form"))
	}))
	defer server.Close()
	if err := ProbeHTTP(context.Background(), server.URL); err != nil {
		t.Fatalf("ProbeHTTP(200): %v", err)
	}
}

func TestProbeHTTPRefusedWhenNothingListens(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot pick a free port: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("closing the probe port: %v", err)
	}
	if err := ProbeHTTP(context.Background(), "http://"+addr); err == nil {
		t.Fatalf("ProbeHTTP on a closed port: nil error")
	}
}

func TestProbeHTTPNon2xxIsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer server.Close()
	err := ProbeHTTP(context.Background(), server.URL)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("ProbeHTTP(500) = %v, want a status-carrying failure", err)
	}
}

func TestOpenWhenReadyGivesUpWithoutOpening(t *testing.T) {
	opened := ""
	opener := func(url string) error { opened = url; return nil }
	rec := &recorder{}
	err := openWhenReady(context.Background(), "http://127.0.0.1:7783", alwaysFail, rec.sleeper, opener)
	if err == nil {
		t.Fatalf("give-up path: nil error")
	}
	if opened != "" {
		t.Fatalf("browser opened despite give-up: %s", opened)
	}
}

func TestOpenWhenReadyOpensAfterReady(t *testing.T) {
	rec := &recorder{}
	opened := ""
	opener := func(url string) error { opened = url; return nil }
	prober, _ := failN(1)
	if err := openWhenReady(context.Background(), "http://127.0.0.1:7783", prober, rec.sleeper, opener); err != nil {
		t.Fatalf("openWhenReady: %v", err)
	}
	if opened != "http://127.0.0.1:7783" {
		t.Fatalf("opener got %q", opened)
	}
}
