// Package uiwait waits for the node-side onboarding UI to answer before the
// daemon opens the browser (board T-059).
//
// Field evidence: the bootstrap fires the browser hand-off while the
// universal-node container is still starting (first start can even pull the
// image first), and the browser lands on a dead 7783. Contract since
// T-059: one short initial delay (1–2 s), then a readiness probe — GET the
// onboarding URL and accept any 2xx/3xx answer; on failure wait one more
// interval and probe again; after FIVE failed probes give up with the URL
// and the honest count — the caller logs the error and does NOT open the
// browser (the tray's status line and the copyable URL take over). Every
// step honours the daemon context: a cancelled context ends the wait
// immediately, never an endless loop during shutdown.
package uiwait

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/iowap-org/iowap-bridge-daemon/internal/openbrowser"
)

// Prober reports whether the onboarding UI is reachable: nil = ready.
type Prober func(ctx context.Context, url string) error

// Sleeper waits one step, honouring the context (nil = elapsed).
type Sleeper func(ctx context.Context, d time.Duration) error

// Default rhythm (board T-059): 1–2 s delay/rhythm, 5 failed checks → give
// up with an error. The initial delay covers the container start gap, the
// interval is the retry rhythm.
const (
	defaultDelay    = 1500 * time.Millisecond
	defaultMaxTries = 5
)

// Options configures the wait. Zero values ride the T-059 defaults.
type Options struct {
	InitialDelay time.Duration // before the first probe
	Interval     time.Duration // between failed probes
	MaxTries     int           // probes before give-up (default 5)
}

func (o Options) resolved() Options {
	if o.InitialDelay <= 0 {
		o.InitialDelay = defaultDelay
	}
	if o.Interval <= 0 {
		o.Interval = defaultDelay
	}
	if o.MaxTries <= 0 {
		o.MaxTries = defaultMaxTries
	}
	return o
}

// ProbeHTTPClient is the HTTP client for the real readiness probe (bounded:
// a dead container must not hang the daemon for minutes).
var ProbeHTTPClient = &http.Client{Timeout: 2 * time.Second}

// ProbeHTTP checks the onboarding URL with a GET: any 2xx/3xx answer means
// the UI is up; connection failures, timeouts and 4xx/5xx are honest
// not-ready answers carrying the reason.
func ProbeHTTP(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("openbrowser wait: %w", err)
	}
	resp, err := ProbeHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("openbrowser wait: %s not reachable yet: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return nil
	}
	return fmt.Errorf("openbrowser wait: %s answered HTTP %d — not ready yet", url, resp.StatusCode)
}

// WaitReady probes until the UI answers or MaxTries probes have failed.
// Sleep choreography: the initial delay BEFORE the first probe (the
// container needs its start gap), then one Interval between probes.
// After MaxTries failed probes the error carries the URL and the count —
// the caller must NOT open the browser on this path.
func WaitReady(ctx context.Context, url string, prober Prober, sleeper Sleeper, opts Options) error {
	if url == "" {
		return fmt.Errorf("openbrowser wait: empty url")
	}
	o := opts.resolved()
	if sleeper(ctx, o.InitialDelay) != nil {
		return fmt.Errorf("openbrowser wait: cancelled during the initial delay")
	}
	for attempt := 1; attempt <= o.MaxTries; attempt++ {
		if prober(ctx, url) == nil {
			return nil
		}
		if attempt == o.MaxTries {
			break
		}
		if sleeper(ctx, o.Interval) != nil {
			return fmt.Errorf("openbrowser wait: cancelled while waiting for the onboarding UI")
		}
	}
	return fmt.Errorf(
		"openbrowser wait: onboarding UI %s not ready after %d checks — the container is probably still starting; open the URL manually once it is up",
		url, o.MaxTries,
	)
}

// openFn is the browser-open seam (tests inject a spy; production rides
// openbrowser.Open, itself best-effort).
var openFn = openbrowser.Open

// openWhenReady composes T-059 for the bootstrap hand-off: wait for the
// UI, then open the browser. On give-up the error travels to the caller —
// the browser is NEVER opened from a failed wait (the URL text is part of
// the error). The injected prober/sleeper are the test seams; nil rides
// the real HTTP probe and time.Sleep-through-context.
func openWhenReady(ctx context.Context, url string, prober Prober, sleeper Sleeper, opener func(string) error) error {
	if err := WaitReady(ctx, url, prober, sleeper, Options{}); err != nil {
		return err
	}
	return opener(url)
}

// OpenWhenReady is the production entry point: real HTTP readiness probe,
// T-059 rhythm, then openbrowser.Open. Best-effort end-to-end — the
// caller logs the give-up error and keeps serving (the URL is in it).
func OpenWhenReady(ctx context.Context, url string) error {
	return openWhenReady(ctx, url, ProbeHTTP, sleepContext, openFn)
}

// sleepContext is the production Sleeper: context-aware time.Sleep.
func sleepContext(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
