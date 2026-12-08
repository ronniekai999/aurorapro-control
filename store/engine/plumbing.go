package engine

// Container updates (plans/pending/container-updates.md), step 1.3: Caddy,
// Tinyauth, wg-easy and the monitoring entries. Caddy's config is validated
// with the new image before anything stops (rule 4.5); Caddy and Tinyauth are
// judged, once they answer, by the guard checks (Caddy's sites still ask for
// Tinyauth's login), and Tinyauth also by the Store page's local-users check
// (store/api's Gate), whose result the gate keeps.

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/ronniekai999/aurorapro-control/store/render"
)

const (
	// tinyauthHealth is Tinyauth's health path (its API docs:
	// GET /api/healthcheck), asked on the address the Caddyfile's
	// forward_auth dials: Tinyauth runs on the host network and publishes
	// no port.
	tinyauthHealth = "/api/healthcheck"
	// summaryPath is the Store tile's route: the one path of the Store
	// page's host Caddy lets past Tinyauth (deploy/store.caddy). Any HTTP
	// answer there means Caddy is up: the page's own (its fixed 503
	// included), or Caddy's own 502 while the page's socket is down.
	summaryPath = "/api/summary"
	// The probe kinds step 1.3 adds (UpdateProbe.Kind).
	probeCaddy    = "caddy"
	probeTinyauth = "tinyauth"
	probeFront    = "front"
)

// guardedPaths are asked of the Store page's host through Caddy as a browser
// would, and each must be answered by Tinyauth's login: the host itself, and
// the tile's route in another case and with a query, which the route's exact
// matcher sends to Tinyauth (deploy/store.caddy), so a new Caddy can't open a
// way past it.
var guardedPaths = []string{"/", "/API/SUMMARY", summaryPath + "?x"}

// storeHost is the Store page's host (deploy/store.caddy's store.{$DOMAIN}).
func storeHost(domain string) string { return "store." + domain }

// RouteProber asks Caddy on the host for a path of one of its sites, with the
// site's real certificate (system.HTTP).
type RouteProber interface {
	// Answers is nil when Caddy gives any HTTP answer.
	Answers(ctx context.Context, host, path string) error
	// Guarded is nil when the answer is Tinyauth's: a redirect to its
	// login for this address, or a 401 carrying its header.
	Guarded(ctx context.Context, host, path string) error
}

// FrontProber asks a front page on the address Docker publishes it at, as a
// draft's app's front page is asked (a redirect to a login answers).
type FrontProber interface {
	FrontPageAt(ctx context.Context, addr string) error
}

// GateState is the Store page's Tinyauth check as an update of Tinyauth
// reads it. Its zero value is "can't tell".
type GateState int

const (
	GateCantTell GateState = iota
	GateOn                 // Tinyauth has local users only: the page is answered
	GateOff                // an OAuth or LDAP setting: the page is off
)

// The words an update's record keeps for the page's check before it began.
const (
	pageOn       = "on"
	pageOff      = "off"
	pageCantTell = "cant_tell"
)

func (g GateState) word() string {
	switch g {
	case GateOn:
		return pageOn
	case GateOff:
		return pageOff
	}
	return pageCantTell
}

// PageGate runs the Store page's local-users check now and hands its result
// to the gate (store/api's Gate.Check): the API gives the engine one at start,
// before the start-up recover, since api imports engine and not the other way.
type PageGate interface {
	CheckNow(ctx context.Context) GateState
}

// cantTell is a check that couldn't tell (Tinyauth or Caddy not answering,
// the page's check unable to read Tinyauth's settings): an update it stops
// is put back with these words and the entry left `update`, never `failed
// last time`, so an outage of one never marks a good image of the other bad.
type cantTell string

func (c cantTell) Error() string { return string(c) }

const (
	errCaddyConfig  = fixedErr("Caddy's config doesn't validate, with the new image or the old one, so nothing was stopped: the config is what to fix")
	errCaddyRefuses = fixedErr("the new Caddy image refuses its config (the old image validates it), so nothing was stopped")
	errNoGate       = fixedErr("the engine has no way to run the Store page's check here, so Tinyauth isn't updated")
	errPageOff      = fixedErr("the Store page's check finds an OAuth or LDAP setting in the new Tinyauth, so the page would be off")
	errNoProbe      = fixedErr("the Store doesn't know how to ask this entry whether it answers")
)

// plumbingKind is the entry's step 1.3 kind: "caddy", "tinyauth", or "".
func plumbingKind(ent UpdateEntry) string {
	for _, p := range ent.Probes {
		if p.Kind == probeCaddy || p.Kind == probeTinyauth {
			return p.Kind
		}
	}
	return ""
}

// guardChecks is step 1.3's: Tinyauth answering on its own address first
// (else they can't tell), then the Store tile's route through Caddy, then
// each guarded path answered by Tinyauth's login. kind is the entry being
// judged: for Tinyauth's, Caddy not answering can't tell either.
func (e *Engine) guardChecks(ctx context.Context, kind string) error {
	rp, ok := e.Probe.(RouteProber)
	if !ok {
		return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: the engine can't ask them")
	}
	st, err := e.stack()
	if err != nil {
		return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: the stack's domain couldn't be read")
	}
	if err := e.healthAt(ctx, render.TinyauthAddr, tinyauthHealth); err != nil {
		return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: Tinyauth didn't answer on " + render.TinyauthAddr)
	}
	host := storeHost(st.Domain)
	if err := rp.Answers(ctx, host, summaryPath); err != nil {
		if kind == probeTinyauth {
			return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: Caddy didn't answer")
		}
		return fmt.Errorf("Caddy didn't answer the Store tile's route: %v", err)
	}
	for _, p := range guardedPaths {
		if err := rp.Guarded(ctx, host, p); err != nil {
			return fmt.Errorf("https://%s%s doesn't ask for Tinyauth's login: %v", host, p, err)
		}
	}
	return nil
}

// plumbingAfter judges a Caddy or Tinyauth update once it answers its probe:
// the guard checks, and, for Tinyauth, the page's check against what it said
// before (a page on before and off after fails it; off or can't tell before
// doesn't count). A failure marks the image; can't tell leaves the entry
// `update` with its words.
func (e *Engine) plumbingAfter(ctx context.Context, op *Op) error {
	run := op.Update
	kind := plumbingKind(run.Entry)
	if kind == "" {
		return nil
	}
	err := e.guardChecks(ctx, kind)
	if err == nil && kind == probeTinyauth {
		err = e.judgeGate(ctx, op)
	}
	if err == nil {
		return e.step(op, "the Store page's host still asks for Tinyauth's login")
	}
	if e.stopping() {
		return errStopping
	}
	var ct cantTell
	if errors.As(err, &ct) {
		run.Reason = string(ct)
	} else {
		run.Failed = true
	}
	return err
}

// judgeGate runs the page's check on the new Tinyauth and hands its result
// to the gate.
func (e *Engine) judgeGate(ctx context.Context, op *Op) error {
	run := op.Update
	if e.Gate == nil {
		return cantTell("couldn't tell whether the new Tinyauth has local users only: the engine has no Store page's check")
	}
	after := e.Gate.CheckNow(ctx)
	e.logf(op.ID, "→ the Store page's check of the new Tinyauth: %s (before the update: %s)", gateWords(after.word()), gateWords(run.PageBefore))
	if run.PageBefore != pageOn {
		return nil // off or can't tell before: the update didn't change what the page says
	}
	switch after {
	case GateOff:
		return errPageOff
	case GateCantTell:
		return cantTell("couldn't tell whether the new Tinyauth has local users only: the Store page's check couldn't read its settings")
	}
	return nil
}

// gateAfterPutBack runs the page's check once more after a Tinyauth
// put-back, so the failed version's answer doesn't keep the page off for an
// hour (the gate's next check).
func (e *Engine) gateAfterPutBack(ctx context.Context, op *Op) {
	if e.Gate == nil {
		return
	}
	e.logf(op.ID, "→ the Store page's check after the put-back: %s", gateWords(e.Gate.CheckNow(ctx).word()))
}

func gateWords(w string) string {
	switch w {
	case pageOn:
		return "on (Tinyauth has local users only)"
	case pageOff:
		return "off (an OAuth or LDAP setting)"
	}
	return "couldn't tell"
}

// validateCaddy is rule 4.5: with the candidate on Caddy's tag and the old
// Caddy still running, its live config validated by the new image (compose
// run, as setup.sh does, so its environment and mounts are the service's
// own); on a refusal, again with the old image (a scratch override naming
// its rollback tag). Either way a refusal is put back with nothing stopped:
// failed last time when the old image passes, `update` when both refuse.
// Compose's output is never logged (rule 9).
func (e *Engine) validateCaddy(ctx context.Context, op *Op) error {
	run := op.Update
	if e.caddyValidates(ctx, run.Entry, "") {
		return e.step(op, "Caddy's config validates with the new image")
	}
	if e.stopping() {
		return errStopping
	}
	if e.caddyValidates(ctx, run.Entry, run.Rollback) {
		run.Failed = true
		return errCaddyRefuses
	}
	run.Reason = string(errCaddyConfig)
	return errCaddyConfig
}

func (e *Engine) caddyValidates(ctx context.Context, ent UpdateEntry, image string) bool {
	svc := ent.Services[0]
	args := ent.composeArgs()
	if image != "" {
		scratch, err := e.scratchOverride(ent, []string{svc}, image)
		if err != nil {
			return false
		}
		defer os.Remove(scratch)
		args = append(args, "-f", scratch)
	}
	args = append(args, "run", "--rm", "--no-deps", "-T", pullNever, svc,
		"caddy", "validate", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile")
	_, err := e.Run.Run(ctx, "docker", args...)
	return err == nil
}

// plumbingApplied is apply-settings' word on Caddy or Tinyauth once it
// answers: the guard checks, and for Tinyauth the page's check (handed to
// the gate), as warnings (the op ends done whatever they say).
func (e *Engine) plumbingApplied(ctx context.Context, op *Op) {
	kind := plumbingKind(op.Apply.Entry)
	if kind == "" {
		return
	}
	if err := e.guardChecks(ctx, kind); err != nil {
		e.applyWarn(op, fmt.Sprintf("after its settings were applied: %v", err))
	}
	if kind != probeTinyauth || e.Gate == nil {
		return
	}
	switch e.Gate.CheckNow(ctx) {
	case GateOff:
		e.applyWarn(op, "the Store page's check finds an OAuth or LDAP setting in Tinyauth now, so the page is off")
	case GateCantTell:
		e.applyWarn(op, "the Store page's check couldn't read Tinyauth's settings now, so the page is off until it can")
	}
}
