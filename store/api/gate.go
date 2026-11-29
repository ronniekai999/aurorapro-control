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
// The engine checks Tinyauth's settings instead, by their names: at its start
// and every hour. While one is an OAuth or LDAP setting, or it can't tell,
// it answers the page nothing (Gate).

// ReasonPageOff is the reason the engine gives the page when Gate is closed.
const ReasonPageOff = "page_off"

// Gate holds the last Tinyauth check: nil while Tinyauth has local users
// only. Until the first check it's closed.
type Gate struct {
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

// Watch checks now and then every interval until ctx ends, logging one line
// each time the result changes. The line names a setting, never its value.
func (g *Gate) Watch(ctx context.Context, every time.Duration, check func(context.Context) error, log func(string)) {
	run := func() {
		c, cancel := context.WithTimeout(ctx, time.Minute)
		err := check(c)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if g.Set(err) {
			if err == nil {
				log("Store page: on (Tinyauth has local users only)")
			} else {
				log("Store page: off: " + err.Error())
			}
		}
	}
	run()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// Tinyauth checks the Tinyauth container's settings by name.
type Tinyauth struct {
	Run       engine.Runner // docker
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
// TINYAUTH_LDAP_ADDRESS, their --oauth. and --ldap. flags) and v4's.
var (
	notLocalEnvRE  = regexp.MustCompile(`(?i)^(TINYAUTH_)?(OAUTH_PROVIDERS_|PROVIDERS_|LDAP_ADDRESS$|GITHUB_CLIENT_ID$|GOOGLE_CLIENT_ID$|GENERIC_CLIENT_ID$)`)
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
	out, err := t.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format", tmpl, t.Container)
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
