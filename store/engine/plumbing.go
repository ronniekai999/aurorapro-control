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
	"time"

	"github.com/ronniekai999/aurorapro-control/store/render"
)

const (
	// tinyauthHealth is Tinyauth's health path: GET /api/healthz from v4 on
	// (its v3 to v4 guide; v3's was /api/healthcheck, which v5 answers
	// 404: the live v5.2.0 did, Dec 10), asked on the address the
	// Caddyfile's forward_auth dials: Tinyauth runs on the host network and
	// publishes no port.
	tinyauthHealth = "/api/healthz"
	// summaryPath is the Store tile's route: the one path of the Store
	// page's host Caddy lets past Tinyauth (deploy/store.caddy). Any HTTP
	// answer there means Caddy is up: the page's own (its fixed 503
	// included), or Caddy's own 502 while the page's socket is down.
	summaryPath = "/api/summary"
	// The probe kinds step 1.3 adds (UpdateProbe.Kind).
	probeCaddy    = "caddy"
	probeTinyauth = "tinyauth"
	probeFront    = "front"

	stepGuardPassed = "the Store page's host still asks for Tinyauth's login"
)

// guardedAddr is an address the guard checks ask through Caddy, as a browser
// would: Tinyauth's login must answer it.
type guardedAddr struct{ host, path string }

// guardedAddrs are the guard checks' addresses:
//   - the Store page's host, and its tile's route in another case and with a
//     query, which the route's exact matcher sends to Tinyauth
//     (deploy/store.caddy), so a new Caddy can't open a way past it. That
//     route's forward_auth is inside an explicit route, so its order is fixed
//     whatever Caddy's directive order says;
//   - the stack's own domain's /sonarr/ (server/Caddyfile): its forward_auth
//     has a matcher (@tinyauth_admin) and runs ahead of the handle blocks
//     beside it only by Caddy's default directive order, as DASH_HOST's,
//     VPN_HOST's and every Store app's route (render.Caddy's handle {
//     forward_auth; reverse_proxy }) do too. So a new Caddy that changes that
//     order or its matcher handling fails here, while the Store page's host
//     still asks for the login. Tinyauth answers it before anything is
//     proxied, whether or not Sonarr runs.
func guardedAddrs(domain string) []guardedAddr {
	store := storeHost(domain)
	return []guardedAddr{{store, "/"}, {store, "/API/SUMMARY"}, {store, summaryPath + "?x"}, {domain, "/sonarr/"}}
}

// storeHost is the Store page's host (deploy/store.caddy's store.{$DOMAIN}).
func storeHost(domain string) string { return "store." + domain }

// RouteProber asks Caddy on the host for a path of one of its sites, with the
// site's real certificate (system.HTTP).
type RouteProber interface {
	// Answers is nil when Caddy gives any HTTP answer.
	Answers(ctx context.Context, host, path string) error
	// Guarded is nil when the answer is Tinyauth's: a redirect to its
	// login for this address, or a 401 carrying its header. A request with
	// no HTTP answer returns ErrGuardUnavailable.
	Guarded(ctx context.Context, host, path string) error
}

// ErrGuardUnavailable means the guarded request got no HTTP response from Caddy.
var ErrGuardUnavailable = errors.New("the guarded route didn't give an HTTP answer")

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

// PageGate runs the Store page's local-users check. Suspend closes the page
// before Tinyauth changes and prevents ordinary checks from clearing it.
// CheckNow records the active container's result even while suspended, and
// Resume makes that result available to the page.
type PageGate interface {
	CheckNow(ctx context.Context) GateState
	Suspend()
	Resume()
	SetJournalReadable(readable bool)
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
	errNoGate       = fixedErr("the engine has no way to run the Store page's check here, so Tinyauth isn't changed")
	errPageOff      = fixedErr("the Store page's check finds an OAuth or LDAP setting or a config file in the new Tinyauth, so the page would be off")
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

func (e *Engine) tinyauthGate(ent UpdateEntry) PageGate {
	if plumbingKind(ent) == probeTinyauth {
		return e.Gate
	}
	return nil
}

// guardChecks is step 1.3's: Tinyauth answering on its own address first
// (else they can't tell), then the Store tile's route through Caddy, then
// each guarded address answered by Tinyauth's login. kind is the entry being
// judged: for Tinyauth's, Caddy not answering can't tell either.
func (e *Engine) guardChecks(ctx context.Context, kind string) error {
	const authUnavailable = cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: Tinyauth didn't answer on " + render.TinyauthAddr)
	const caddyUnavailable = cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: Caddy didn't answer")
	rp, ok := e.Probe.(RouteProber)
	if !ok {
		return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: the engine can't ask them")
	}
	st, err := e.stack()
	if err != nil {
		return cantTell("couldn't tell whether Caddy's sites still ask for Tinyauth's login: the stack's domain couldn't be read")
	}
	if err := e.healthAt(ctx, render.TinyauthAddr, tinyauthHealth); err != nil {
		return authUnavailable
	}
	host := storeHost(st.Domain)
	if err := rp.Answers(ctx, host, summaryPath); err != nil {
		if kind == probeTinyauth {
			return caddyUnavailable
		}
		return fmt.Errorf("Caddy didn't answer the Store tile's route: %v", err)
	}
	for _, a := range guardedAddrs(st.Domain) {
		if err := rp.Guarded(ctx, a.host, a.path); err != nil {
			// Either dependency may have dropped since the first checks. In
			// particular, Caddy can answer 502 when Tinyauth stops responding.
			if e.healthAt(ctx, render.TinyauthAddr, tinyauthHealth) != nil {
				return authUnavailable
			}
			if kind == probeTinyauth && (errors.Is(err, ErrGuardUnavailable) || rp.Answers(ctx, a.host, a.path) != nil) {
				return caddyUnavailable
			}
			return fmt.Errorf("https://%s%s doesn't ask for Tinyauth's login: %v", a.host, a.path, err)
		}
	}
	return nil
}

// plumbingAfter judges a Caddy or Tinyauth update once it answers its probe:
// the guard checks, and, for Tinyauth, the page's check against what it said
// before. A confirmed on before requires on after. A failure marks the
// image; can't tell leaves the entry `update` with its words.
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
		return e.step(op, stepGuardPassed)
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
		return nil // the current check still determines whether the page can open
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
func (e *Engine) gateAfterPutBack(ctx context.Context, op *Op, gate PageGate, err error) {
	if e.stopping() {
		return
	}
	c, cancel := e.untilStopping(ctx)
	defer cancel()
	e.logf(op.ID, "→ the Store page's check after the put-back: %s", gateWords(gate.CheckNow(c).word()))
	if err == nil && c.Err() == nil {
		gate.Resume()
	}
}

func gateWords(w string) string {
	switch w {
	case pageOn:
		return "on (Tinyauth has local users only)"
	case pageOff:
		return "off (an OAuth or LDAP setting or a config file)"
	}
	return "couldn't tell"
}

// validateTimeout bounds each of Caddy's validates (Engine.ValidateTimeout's
// default): one reads the config and loads its modules, seconds on the
// server, so one still running after this is cut short and can't tell.
const validateTimeout = 2 * time.Minute

func (e *Engine) validateTimeout() time.Duration {
	if e.ValidateTimeout > 0 {
		return e.ValidateTimeout
	}
	return validateTimeout
}

// Caddy's validate runs setup.sh's command in the image's own shell (Ronnie,
// Dec 8), so a refused config has an exit status of its own: caddy validate
// exits 1 for a config it refuses, and so do compose's own errors (no daemon,
// no such image or service, a file it can't read, a container it can't start,
// an image with no /bin/sh: compose 5.8.1, measured Dec 8), so the script
// turns caddy's 1 alone into validateRefused and leaves every other status as
// it was. 86 is a status none of them gives for its own errors: compose's
// are 1 and the docker CLI's 125 to 127 (measured), a shell's 2, 126 and 127,
// a signal's 128 and up (an interrupted compose client 130), caddy's own 1 to
// 3, and the sysexits some tools use 64 to 78; compose hands a container's
// status through as it is. The script's output, like compose's, is never
// read or logged (rule 9).
const (
	validateRefused = 86
	validateScript  = `caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile; s=$?; if [ "$s" -eq 1 ]; then exit 86; fi; exit "$s"`
)

// validated is what one of Caddy's validates says.
type validated int

const (
	validatePasses   validated = iota
	validateRefuses            // the script's validateRefused: caddy validate refused the config
	validateCantTell           // anything else: see caddyValidates
)

// exitCoder is a command's error carrying its exit status (system.Exec's
// *exec.ExitError); a command not run has none, and one killed by a signal
// has ExitCode -1. compose run exits with its container's status.
type exitCoder interface{ ExitCode() int }

// validateCaddy is rule 4.5: while the old Caddy still runs, its live config
// is validated by the recorded candidate image (compose
// run, setup.sh's command in the image's shell, so its environment and
// mounts are the service's own). On refusal, the recorded old image tries
// the same config. Either way a refusal is put back with nothing stopped:
// failed last time when the old image passes, `update` when both refuse. A
// validate that can't tell (caddyValidates) is put back too, the entry left
// `update` with those words, never failed last time; an engine stop during
// one that doesn't pass is put back for the stop. Compose's output is never
// logged (rule 9).
func (e *Engine) validateCaddy(ctx context.Context, op *Op) error {
	run := op.Update
	first := e.caddyValidates(ctx, run.Entry, run.Candidate)
	if first == validatePasses {
		id, ok, err := e.imageID(ctx, run.Ref)
		if err != nil || !ok || id != run.Candidate {
			run.Reason = string(errCaddyRefMoved)
			return errCaddyRefMoved
		}
		return e.step(op, "Caddy's config validates with the new image")
	}
	if e.stopping() {
		return errStopping
	}
	if first == validateCantTell {
		run.Reason = string(errValidateNew)
		return errValidateNew
	}
	switch e.caddyValidates(ctx, run.Entry, run.Running) {
	case validatePasses:
		run.Failed = true
		return errCaddyRefuses
	case validateCantTell:
		if e.stopping() {
			return errStopping
		}
		run.Reason = string(errValidateOld)
		return errValidateOld
	}
	if e.stopping() {
		return errStopping
	}
	run.Reason = string(errCaddyConfig)
	return errCaddyConfig
}

// What a validate that can't tell says (cantTell: the entry stays update).
const (
	errValidateNew   = cantTell("couldn't tell whether Caddy's config validates with the new image (Docker or compose didn't run the validate to its end in the image's shell, or it was cut short), so nothing was stopped")
	errValidateOld   = cantTell("couldn't tell whether Caddy's config validates: the new image refused it, but Docker or compose didn't run the old image's validate to its end in its shell (or it was cut short), so nothing was stopped")
	errCaddyRefMoved = fixedErr("Caddy's reference no longer names the candidate that was validated, so nothing was stopped")
)

// caddyValidates runs one validate (validateScript, in the image's /bin/sh as
// the one-off's entrypoint, with the service's own environment and mounts),
// with the immutable image ID in a scratch override, bounded (validateTimeout)
// and cut short by an engine stop. It passes
// when the validate exits 0, and refuses only on validateRefused. Anything
// else can't tell: no exit status (docker not run, the validate killed by its
// bound or a stop), compose's own 1 (its errors, an image with no /bin/sh),
// the docker CLI's own, another of caddy's (a panic's 2, caddy missing: the
// shell's 127), a container killed (137, say), or the scratch override not
// written.
func (e *Engine) caddyValidates(ctx context.Context, ent UpdateEntry, image string) validated {
	svc := ent.Services[0]
	scratch, err := e.scratchOverride(ent, []string{svc}, image)
	if err != nil {
		return validateCantTell
	}
	defer os.Remove(scratch)
	args := ent.composeArgs()
	args = append(args, "-f", scratch, "run", "--rm", "--no-deps", "-T", pullNever, "--entrypoint", "/bin/sh", svc, "-c", validateScript)
	c, cancel := e.untilStopping(ctx)
	defer cancel()
	c, cancelBound := context.WithTimeout(c, e.validateTimeout())
	defer cancelBound()
	_, err = e.Run.Run(c, "docker", args...)
	var st exitCoder
	switch {
	case err == nil:
		return validatePasses
	case c.Err() != nil:
		return validateCantTell // cut short: its bound, or an engine stop
	case errors.As(err, &st) && st.ExitCode() == validateRefused:
		return validateRefuses
	}
	return validateCantTell
}

// caddyRecreatePlan keeps the service's normal image reference and settings
// hash. Check the project before running validation or staging a container.
func (e *Engine) caddyRecreatePlan(ctx context.Context, run *UpdateRun) (*ApplyRun, error) {
	svc := run.Entry.Services[0]
	old, ok, err := e.live(ctx, svc)
	if err != nil {
		return nil, err
	}
	if !ok || !old.Running || old.ID != run.Containers[svc] || old.Image != run.Running || !old.inProject(run.Entry, svc, run.CaddyProject) {
		return nil, fixedErr("Caddy's original Compose container changed during the update")
	}
	plan := &ApplyRun{
		Entry: run.Entry, Made: run.Ref, Running: run.Candidate, Project: run.CaddyProject,
	}
	if err := e.verifyApplyProject(ctx, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

// caddyPutBackPlan selects the old reference and its recorded immutable
// image. For an earlier journal without the project name, only the
// original container's recorded full ID can establish its project.
func (e *Engine) caddyPutBackPlan(ctx context.Context, op *Op) (*ApplyRun, error) {
	run := op.Update
	if run.CaddyProject == "" {
		svc := run.Entry.Services[0]
		c, ok, err := e.live(ctx, svc)
		if err != nil {
			return nil, err
		}
		if !ok || c.ID != run.Containers[svc] || c.Image != run.Running || c.Made != run.Made || !c.inProject(run.Entry, svc, "") {
			return nil, fixedErr("the Caddy journal and surviving original container don't identify its original Compose project, so the Store left it alone")
		}
		run.CaddyProject = c.Project
		if err := e.save(op); err != nil {
			return nil, err
		}
	}
	return &ApplyRun{Entry: run.Entry, Made: run.Made, Running: run.Running, Project: run.CaddyProject}, nil
}

// plumbingApplied reports guard failures as apply-settings warnings.
func (e *Engine) plumbingApplied(ctx context.Context, op *Op) {
	kind := plumbingKind(op.Apply.Entry)
	if kind == "" {
		return
	}
	if err := e.guardChecks(ctx, kind); err != nil {
		e.applyWarn(op, fmt.Sprintf("after its settings were applied: %v", err))
	}
}

// gateAfterApply checks the active settings even if settings_up had to
// fall back to starting the existing container, or its health check failed.
func (e *Engine) gateAfterApply(ctx context.Context, op *Op) {
	gate := e.tinyauthGate(op.Apply.Entry)
	if gate == nil || e.stopping() {
		return
	}
	c, cancel := e.untilStopping(ctx)
	defer cancel()
	switch gate.CheckNow(c) {
	case GateOff:
		e.applyWarn(op, "the Store page's check finds an OAuth or LDAP setting or a config file in Tinyauth now, so the page is off")
	case GateCantTell:
		e.applyWarn(op, "the Store page's check couldn't read Tinyauth's settings now, so the page is off until it can")
	}
	if c.Err() == nil {
		gate.Resume()
	}
}
