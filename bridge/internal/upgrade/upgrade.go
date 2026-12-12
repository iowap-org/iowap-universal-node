// Package upgrade implements the tray's MANUAL node-upgrade action
// (board T-049): the vendored universal-node compose profile is pulled
// (`docker compose pull`) and the container recreated (`docker compose
// up -d`) through the daemon's existing compose pathway — the same
// blueprint the bootstrap executes, no new tooling.
//
// The sequence is atomic at the pull boundary: a pull failure returns
// before any recreate is attempted, so the running container stays
// untouched (never a "half-upgraded" state). The compose env (tokens,
// workspace) is resolved by the caller — main wires internal/tokenres,
// which returns the CURRENT container values, so the recreate never
// rotates the MCP bearer silently. No auto-upgrade in v1: the only
// trigger is the tray menu item, enabled by the tray's digest check.
//
// The steps are pin-aware (T-279 digest-pin follow-up): every compose
// action runs as `docker compose -f <profile> -f <override>` with a
// digest override file naming exactly the digest the update check
// planned (Plan.To). With an unpinned profile the override is
// redundant (Plan.To is what the mutable tag resolves to) — identical
// behavior. With a pinned profile (immutable digest or version tag)
// the override is what makes the upgrade work at all: the vendored
// profile legitimately lags behind until its re-vendor, and the
// override moves the running container onto the current digest
// regardless (fresh bootstraps keep pulling the profile's pin).
package upgrade

import (
	"context"
	"fmt"
	"strings"

	"github.com/iowap-org/iowap-bridge-daemon/internal/bootstrap"
)

// Step is one compose action of an upgrade plan.
type Step string

const (
	// StepPull fetches the plan's digest (`docker compose pull` against
	// profile + digest override — the pull target is Plan.To itself,
	// never the profile's possibly older pin).
	StepPull Step = "pull"
	// StepRecreate replaces the running container with the freshly
	// pulled image (`docker compose up -d` — an image change makes
	// compose recreate the service; named volumes, the workspace bind
	// and node.yaml state survive; MCP sessions restart with it).
	StepRecreate Step = "recreate"
)

// Plan is the upgrade action set for one digest change.
type Plan struct {
	// Image is the repository path the digests belong to.
	Image string
	// From is the digest currently pulled (local RepoDigest).
	From string
	// To is the digest the upgrade moves to (remote latest digest).
	To string
	// Steps is the ordered action set; empty means nothing to do.
	Steps []Step
}

// PlanFor is the pure upgrade decision: two matched digests → steps.
// Equal digests → an empty plan (nothing to do). A missing digest is an
// unknown state — an error, never a silent no-op (the tray shows
// "cannot check" instead of a false "up to date").
func PlanFor(imageRepo, from, to string) (Plan, error) {
	if imageRepo == "" {
		return Plan{}, fmt.Errorf("upgrade: empty image repository")
	}
	if from == "" {
		return Plan{}, fmt.Errorf("upgrade: no local digest known for %s", imageRepo)
	}
	if to == "" {
		return Plan{}, fmt.Errorf("upgrade: no remote digest for %s", imageRepo)
	}
	if from == to {
		return Plan{Image: imageRepo, From: from, To: to}, nil
	}
	return Plan{
		Image: imageRepo,
		From:  from,
		To:    to,
		Steps: []Step{StepPull, StepRecreate},
	}, nil
}

// OverrideService is the compose service key of the universal-node
// service in the vendored profile (services.universal-node). The
// override file addresses this same key — profile and override change
// together through the iowap-docker re-vendor.
const OverrideService = "universal-node"

// OverrideYAML renders the digest-driven compose override file for the
// plan (board T-049, T-279 digest-pin follow-up). Its whole content is
// services.<OverrideService>.image = <Image>@<To>; the merge rule of
// `docker compose -f <profile> -f <override>` then puts every action of
// the plan onto exactly the planned digest: the pull fetches Plan.To
// directly and the recreate brings the container onto it — even when
// the vendored profile still pins an older digest or tag (the
// profile's own image ref governs fresh bootstraps and the re-vendor
// chain, never the manual upgrade). An unpinned profile gets identical
// behavior: Plan.To is the digest the mutable tag resolves to, so the
// override is redundant, harmless.
//
// Fail-loud: a plan whose To is not an immutable digest cannot name a
// pullable target — an error, never a silent no-op (the update check's
// registry reads report sha256).
func OverrideYAML(plan Plan) ([]byte, error) {
	if plan.Image == "" {
		return nil, fmt.Errorf("upgrade: empty image repository in plan")
	}
	if !isDigest(plan.To) {
		return nil, fmt.Errorf(
			"upgrade: plan.To %q is not an immutable digest — refusing a non-digest pull target", plan.To)
	}
	return []byte(fmt.Sprintf(
		"# Digest override for the tray node upgrade (board T-049): merged\n"+
			"# behind the vendored profile (`-f <profile> -f <this>`), it pins the\n"+
			"# service image to exactly the digest the update check planned.\n"+
			"# Rendered per plan by the upgrade path — never handwritten.\n"+
			"services:\n  %s:\n    image: %s@%s\n",
		OverrideService, plan.Image, plan.To)), nil
}

// isDigest accepts immutable digests only: sha256:<64 hex> or
// sha512:<128 hex> lowercase (what the registry digest reads of the
// update check report). Tags and unknown algorithms fail the override.
func isDigest(s string) bool {
	alg, body, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	algLen := map[string]int{"sha256": 64, "sha512": 128}[alg]
	if algLen == 0 || len(body) != algLen {
		return false
	}
	for _, r := range body {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// composeArgs maps a step onto its `docker compose …` arguments.
func composeArgs(step Step) ([]string, error) {
	switch step {
	case StepPull:
		return []string{"pull"}, nil
	case StepRecreate:
		return []string{"up", "-d"}, nil // recreate on image change
	}
	return nil, fmt.Errorf("upgrade: unknown step %q", step)
}

// ComposeRunner executes one compose action for the profile with the
// caller's interpolation env. override is the plan's digest-override
// compose file (OverrideYAML) — the runner merges it behind the
// profile. Production: CLI — the daemon's existing `docker compose -f
// <tmpfile> [-f <override>] <args…>` pathway (bootstrap).
type ComposeRunner interface {
	Compose(ctx context.Context, env map[string]string, override []byte, args ...string) (string, error)
}

// Reporter receives one line per plan event (step start, OK, failure).
// The tray shares this channel for its status line; secrets must never
// go through it (the env is compose-only).
type Reporter func(msg string)

// Logger receives the raw compose output — tool chatter stays in the
// daemon log, out of the tray.
type Logger func(msg string)

// Run executes the plan's steps in order, atomically: the sequence is
// pull → recreate and the first failure ends the run — a failed pull
// never reaches the recreate, the running container stays as-is. Every
// step runs against profile + digest override (OverrideYAML — the
// override is computed BEFORE the first compose call, so a non-digest
// plan fails loud before anything touches the container). Each step's
// result is reported; the compose CLI output goes to the logger.
func Run(ctx context.Context, env map[string]string, plan Plan, runner ComposeRunner, report Reporter, log Logger) error {
	if runner == nil {
		return fmt.Errorf("upgrade: no compose runner")
	}
	if report == nil {
		report = func(string) {}
	}
	if log == nil {
		log = func(string) {}
	}
	if len(plan.Steps) == 0 {
		report("Node upgrade: image already current — no steps")
		return nil
	}
	override, err := OverrideYAML(plan)
	if err != nil {
		return err
	}
	for i, step := range plan.Steps {
		args, err := composeArgs(step)
		if err != nil {
			return err
		}
		report(fmt.Sprintf("Node upgrade: step %d/%d — docker compose %s (image %s → %s)",
			i+1, len(plan.Steps), step, short(plan.From), short(plan.To)))
		out, err := runner.Compose(ctx, env, override, args...)
		if strings.TrimSpace(out) != "" {
			log(fmt.Sprintf("docker compose %s output: %s", step, strings.TrimSpace(out)))
		}
		if err != nil {
			if step == StepPull {
				report(fmt.Sprintf("Node upgrade: pull FAILED — recreate skipped, the container stays in place: %v", err))
			} else {
				report(fmt.Sprintf("Node upgrade: recreate FAILED: %v", err))
			}
			return fmt.Errorf("docker compose %s failed: %w", step, err)
		}
		report(fmt.Sprintf("Node upgrade: %s OK", step))
	}
	return nil
}

// CLI is the production ComposeRunner: the vendored universal-node
// profile re-executed on the daemon's existing compose pathway
// (bootstrap.ExecComposeOverride — `docker compose -f <tmpfile>
// [-f <override>] <args…>`). Profile carries the same bytes the
// bootstrap runs (bootstrap.Profile()); override carries the plan's
// digest pin (OverrideYAML).
type CLI struct {
	Profile []byte
}

// Compose runs `docker compose -f <profile> [-f <override>] <args…>`
// with the env for the profile's ${...:-} interpolation.
func (c CLI) Compose(ctx context.Context, env map[string]string, override []byte, args ...string) (string, error) {
	return bootstrap.ExecComposeOverride(ctx, c.Profile, override, env, args...)
}

func short(digest string) string {
	if len(digest) > 19 {
		return digest[:19]
	}
	return digest
}
