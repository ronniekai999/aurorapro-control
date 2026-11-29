package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The Store page trusts Tinyauth's Remote-User, which is the same for a
// local, an OAuth and an LDAP login, so the page is for a Tinyauth with local
// users only. Caddy refuses a login that carries Remote-Sub or Remote-Groups,
// but Tinyauth leaves both out when they're empty (an LDAP user in no group,
// an OAuth login with neither), so that check can't see every such login.
// The engine checks Tinyauth's settings instead, by their names: before it
// serves, every hour after (every minute while it can't tell), and again just
// before it runs a page's install or remove. While one is an OAuth or LDAP
// setting, or it can't tell, it answers the page nothing (Gate).

// ReasonPageOff is the reason the engine gives the page when Gate is closed.
const ReasonPageOff = "page_off"

// Gate holds the last Tinyauth check: nil while Tinyauth has local users
// only. Until the first check it's closed.
type Gate struct {
	// Probe is the check (Tinyauth.Check); Log gets one line per change of
	// result, naming a setting, never its value. A Gate with no Probe keeps
	// whatever Set gave it.
	Probe func(context.Context) error
	Log   func(string)

	mu  sync.Mutex
	err error
	set bool
}

var errNotChecked = errors.New("the engine hasn't checked Tinyauth's settings yet")

// Err is why the page may not be answered now, or nil.
func (g *Gate) Err() error {
	if g == nil {
		return errors.New("the engine has no Tinyauth check")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.set {
		return errNotChecked
	}
	return g.err
}

// Set records a check's result and says whether that changed what the gate
// says.
func (g *Gate) Set(err error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	changed := !g.set || (g.err == nil) != (err == nil) || (err != nil && g.err.Error() != err.Error())
	g.err, g.set = err, true
	return changed
}

// Check runs the probe now (bounded to a minute), records its result and
// logs a change. It returns what the gate says afterwards. With no Probe, it
// returns what the gate already says.
func (g *Gate) Check(ctx context.Context) error {
	if g == nil || g.Probe == nil {
		return g.Err()
	}
	c, cancel := context.WithTimeout(ctx, time.Minute)
	err := g.Probe(c)
	cancel()
	if ctx.Err() != nil {
		return g.Err()
	}
	if g.Set(err) && g.Log != nil {
		if err == nil {
			g.Log("Store page: on (Tinyauth has local users only)")
		} else {
			g.Log("Store page: off: " + err.Error())
		}
	}
	return err
}

// cantTell says whether the last result was "can't tell" (not a setting
// found): those are checked again sooner.
func (g *Gate) cantTell() bool {
	err := g.Err()
	var nl NotLocalError
	return err != nil && !errors.As(err, &nl)
}

// Watch checks again until ctx ends: every interval, or after retry while
// the last result was "can't tell" (Docker didn't answer, say). The first
// check is the caller's (Check, before the engine serves).
func (g *Gate) Watch(ctx context.Context, every, retry time.Duration) {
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
// NotLocalError naming the setting if not, any other error if it can't tell
// (Docker doesn't answer, no such container, a config file it can't read).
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
			return fmt.Errorf("Tinyauth reads a config file (%s), which the engine can't check, so the page stays off", shown(n))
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
