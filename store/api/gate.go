package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// The Store page trusts Tinyauth's Remote-User, which is the same for a
// local, an OAuth and an LDAP login, so the page is for a Tinyauth with local
// users only. Caddy refuses a login that carries Remote-Sub or Remote-Groups,
// but Tinyauth leaves both out when they're empty (an LDAP user in no group,
// an OAuth login with neither), so that check can't see every such login.
// The engine checks Tinyauth's settings instead, by their names: before it
// serves, every hour after (within a minute after any check that couldn't
// tell), and again just before it runs a page's install or remove. While one is an OAuth or LDAP
// setting, or it can't tell, it answers the page nothing (Gate).

// ReasonPageOff is the reason the engine gives the page when Gate is closed.
const ReasonPageOff = "page_off"

// ReasonRefused marks an update refused before anything changed, for the
// page: its message is the engine's fixed words alone (engine.RefusalWords),
// never an error's own text, which can quote a path or a command's output.
const ReasonRefused = "refused"

// Gate holds the last Tinyauth check: nil while Tinyauth has local users
// only. Until the first check it's closed.
type Gate struct {
	// Probe is the check (Tinyauth.Check); Log gets one line per change of
	// result, naming a setting, never its value. A Gate with no Probe keeps
	// whatever Set gave it.
	Probe func(context.Context) error
	Log   func(string)

	initCheck sync.Once
	checking  chan struct{} // a check can time out waiting its turn

	mu                sync.Mutex
	err               error
	set               bool
	suspended         bool
	journalUnreadable bool
	generation        uint64        // discards checks spanning a gate change
	wake              chan struct{} // told when a result is "can't tell", so Watch retries soon
}

var errNotChecked = errors.New("the engine hasn't checked Tinyauth's settings yet")
var errGateSuspended = errors.New("Tinyauth is being changed or waiting to be put back")
var errGateJournal = errors.New("the engine couldn't read the operation journal to check whether Tinyauth is waiting to be put back")

// Err is why the page may not be answered now, or nil.
func (g *Gate) Err() error {
	if g == nil {
		return errors.New("the engine has no Tinyauth check")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.errLocked()
}

func (g *Gate) errLocked() error {
	if g.journalUnreadable {
		return errGateJournal
	}
	if g.suspended {
		return errGateSuspended
	}
	if !g.set {
		return errNotChecked
	}
	return g.err
}

// Set records a check's result and says whether that changed what the gate
// says. A "can't tell" result wakes Watch, whatever set it, so it's checked
// again within Watch's retry rather than its hour.
func (g *Gate) Set(err error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.suspended || g.journalUnreadable {
		return false
	}
	return g.setLocked(err)
}

func (g *Gate) setLocked(err error) bool {
	changed := !g.set || (g.err == nil) != (err == nil) || (err != nil && g.err.Error() != err.Error())
	g.err, g.set = err, true
	if isCantTell(err) {
		g.wakeWatch()
	}
	return changed
}

func (g *Gate) wakeWatch() {
	select {
	case g.wakeLocked() <- struct{}{}:
	default: // Watch has been told already
	}
}

// Suspend closes the page before Tinyauth can be replaced. Only the engine's
// explicit checks record a result until it resumes the gate.
func (g *Gate) Suspend() {
	g.mu.Lock()
	wasSuspended := g.suspended
	g.suspended = true
	g.generation++
	g.err, g.set = nil, false
	g.mu.Unlock()
	if !wasSuspended {
		g.logResult(errGateSuspended)
	}
}

// Resume uses the engine's check of the active Tinyauth, or stays closed if
// that check didn't finish. Watch can refresh the gate again from here.
func (g *Gate) Resume() {
	g.mu.Lock()
	wasSuspended := g.suspended
	g.suspended = false
	g.generation++
	g.wakeWatch()
	err := g.errLocked()
	g.mu.Unlock()
	if wasSuspended {
		g.logResult(err)
	}
}

// SetJournalReadable holds the page closed when recovery cannot determine
// whether a Tinyauth update is pending. Clearing it leaves any separate
// Tinyauth hold in effect.
func (g *Gate) SetJournalReadable(readable bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	unreadable := !readable
	if g.journalUnreadable == unreadable {
		return
	}
	g.journalUnreadable = unreadable
	g.generation++
	if unreadable {
		g.err, g.set = nil, false
	}
	g.wakeWatch()
}

func (g *Gate) wakeLocked() chan struct{} {
	if g.wake == nil {
		g.wake = make(chan struct{}, 1)
	}
	return g.wake
}

// errCheckCut is a check that didn't finish because its caller's context
// ended: it records nothing, and says no.
var errCheckCut = errors.New("the engine's check of Tinyauth's settings didn't finish")

// Check runs the probe now (bounded to a minute), records its result and
// logs a change. It returns the result: nil only when this check found
// local users only. Checks run one at a time, so a slow one can't record
// over a later one. When ctx ends first, it records nothing and returns an
// error (it fails closed). With no Probe, it returns what the gate already
// says.
func (g *Gate) Check(ctx context.Context) error {
	return g.check(ctx, false)
}

func (g *Gate) check(ctx context.Context, explicit bool) error {
	if g == nil || g.Probe == nil {
		return g.Err()
	}
	g.initCheck.Do(func() { g.checking = make(chan struct{}, 1) })
	select {
	case g.checking <- struct{}{}:
		defer func() { <-g.checking }()
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", errCheckCut, ctx.Err())
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %v", errCheckCut, ctx.Err())
	}
	g.mu.Lock()
	blocked, generation := g.suspended || g.journalUnreadable, g.generation
	blockedReason := g.errLocked()
	g.mu.Unlock()
	if blocked && !explicit {
		return blockedReason
	}
	c, cancel := context.WithTimeout(ctx, time.Minute)
	err := g.Probe(c)
	cancel()
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %v", errCheckCut, ctx.Err())
	}
	g.mu.Lock()
	if generation != g.generation {
		g.mu.Unlock()
		return errGateSuspended
	}
	changed := g.setLocked(err)
	g.mu.Unlock()
	if changed && !blocked {
		g.logResult(err)
	}
	return err
}

func (g *Gate) logResult(err error) {
	if g.Log == nil {
		return
	}
	if err == nil {
		g.Log("Store page: on (Tinyauth has local users only)")
	} else {
		g.Log("Store page: off: " + err.Error())
	}
}

// CheckNow is Check as the engine reads it (container updates 1.3: a
// Tinyauth update is judged by it, and the check after its put-back clears
// what a failed version left): on, off (an OAuth or LDAP setting, or a config
// file: the page is off because of either, so a new Tinyauth that adds one
// fails its update, never put back as can't tell and offered again by every
// check), or can't tell (anything else, a check cut short included). The gate
// keeps the result, as it keeps any check's; Watch still checks a config file
// again within its retry, as it did.
func (g *Gate) CheckNow(ctx context.Context) engine.GateState {
	err := g.check(ctx, true)
	var nl NotLocalError
	var cf ConfigFileError
	switch {
	case err == nil:
		return engine.GateOn
	case errors.As(err, &nl), errors.As(err, &cf):
		return engine.GateOff
	}
	return engine.GateCantTell
}

// isCantTell says whether a result is "can't tell" (an error that isn't an
// OAuth or LDAP setting found): those are checked again sooner, a config
// file among them (the engine can't read it).
func isCantTell(err error) bool {
	var nl NotLocalError
	return err != nil && !errors.As(err, &nl)
}

// cantTell says whether the last result was "can't tell".
func (g *Gate) cantTell() bool {
	err := g.Err()
	return err != errGateSuspended && err != errGateJournal && isCantTell(err)
}

// Watch checks again until ctx ends: every interval, or after retry while
// the last result was "can't tell" (Docker didn't answer, say). A "can't
// tell" from any check (the one right before a page's install, say) wakes
// it, so the next check comes within retry, not at the end of the hour it
// was waiting. The first check is the caller's (Check, before the engine
// serves).
func (g *Gate) Watch(ctx context.Context, every, retry time.Duration) {
	g.mu.Lock()
	wake := g.wakeLocked()
	g.mu.Unlock()
	for {
		wait := every
		if g.cantTell() {
			wait = retry
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop() // wait again, as the result now says
		case <-t.C:
			g.Check(ctx)
		}
	}
}

// Outputter runs a command and returns what it printed on stdout only, so
// nothing a command says on stderr is read as one of its names.
type Outputter interface {
	Output(ctx context.Context, name string, args ...string) (string, error)
}

// Tinyauth checks the Tinyauth container's settings by name.
type Tinyauth struct {
	Run       Outputter // docker
	Container string
}

// NotLocalError is an OAuth or LDAP setting Tinyauth has.
type NotLocalError struct{ Setting string }

func (e NotLocalError) Error() string {
	return "Tinyauth has an OAuth or LDAP setting (" + e.Setting + "); the page takes local Tinyauth users only, since another kind of login could carry the same name"
}

// ConfigFileError is Tinyauth reading a config file, which the engine can't
// check, so the page stays off.
type ConfigFileError struct{ Setting string }

func (e ConfigFileError) Error() string {
	return "Tinyauth reads a config file (" + e.Setting + "), which the engine can't check, so the page stays off"
}

// The Docker templates print names only: each environment variable's name,
// and each argument that starts with "-", up to any "=". A setting's value
// never leaves Docker.
const (
	envNamesTemplate = `{{range .Config.Env}}{{index (split . "=") 0}}{{println}}{{end}}`
	flagsTemplate    = `{{range .Config.Entrypoint}}{{if eq (printf "%.1s" .) "-"}}{{index (split . "=") 0}}{{println}}{{end}}{{end}}` +
		`{{range .Config.Cmd}}{{if eq (printf "%.1s" .) "-"}}{{index (split . "=") 0}}{{println}}{{end}}{{end}}`
)

// The same names install.sh refuses. Tinyauth v5's (TINYAUTH_OAUTH_PROVIDERS_*,
// any TINYAUTH_LDAP_*, their --oauth. and --ldap. flags) and v4's.
var (
	notLocalEnvRE  = regexp.MustCompile(`(?i)^(TINYAUTH_)?(OAUTH_PROVIDERS_|PROVIDERS_|LDAP_|GITHUB_CLIENT_ID$|GOOGLE_CLIENT_ID$|GENERIC_CLIENT_ID$)`)
	notLocalFlagRE = regexp.MustCompile(`(?i)^--?(oauth|ldap|providers)[.-]`)
	configEnvRE    = regexp.MustCompile(`(?i)^(TINYAUTH_)?CONFIG_?FILE$`)
	configFlagRE   = regexp.MustCompile(`(?i)^--?config`)
	settingNameRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

// Check says whether Tinyauth has local users only: nil if so, a
// NotLocalError naming the setting if not, a ConfigFileError naming the
// setting when it reads a config file (which the engine can't read), any
// other error if it can't tell (Docker doesn't answer, no such container).
// Errors never carry a value.
func (t Tinyauth) Check(ctx context.Context) error {
	env, err := t.names(ctx, envNamesTemplate)
	if err != nil {
		return err
	}
	if len(env) == 0 {
		return fmt.Errorf("Docker listed no settings for %s, so the engine can't tell what kind of logins Tinyauth has", t.Container)
	}
	flags, err := t.names(ctx, flagsTemplate)
	if err != nil {
		return err
	}
	for _, n := range env {
		if notLocalEnvRE.MatchString(n) {
			return NotLocalError{Setting: shown(n)}
		}
	}
	for _, f := range flags {
		if notLocalFlagRE.MatchString(f) {
			return NotLocalError{Setting: shown(f)}
		}
	}
	for _, n := range append(env, flags...) {
		if configEnvRE.MatchString(n) || configFlagRE.MatchString(n) {
			return ConfigFileError{Setting: shown(n)}
		}
	}
	return nil
}

// names runs one template over the container and returns its lines, each
// cut at "=" (the template does that already; this is a second line).
func (t Tinyauth) names(ctx context.Context, tmpl string) ([]string, error) {
	out, err := t.Run.Output(ctx, "docker", "inspect", "--type", "container", "--format", tmpl, t.Container)
	if err != nil {
		// Docker's own error names the container, never a setting's value.
		return nil, fmt.Errorf("couldn't read %s's settings (docker inspect: %v), so the engine can't tell what kind of logins it has", t.Container, err)
	}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		n, _, _ := strings.Cut(strings.TrimSpace(l), "=")
		if n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

// shown is a setting's name as the log and the page may show it.
func shown(name string) string {
	if settingNameRE.MatchString(name) {
		return name
	}
	return "a setting with an unusual name"
}
