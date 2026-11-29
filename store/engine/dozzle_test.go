package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
)

// proxyRunner plays Docker's answers about Dozzle's proxy network and its
// proxy (as the stack's step 3.2a makes them, unless a test says otherwise),
// and hands every other command to the world's fakeRunner.
type proxyRunner struct {
	*fakeRunner
	net, proxy       string // the answers to the two inspects
	netErr, proxyErr error  // when set, those inspects fail with their answer
}

const (
	proxyNetOK = "mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy \n"
	proxyOK    = "mediastack|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n"
)

func (p *proxyRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(cmd, "docker network inspect") && strings.HasSuffix(cmd, " mediastack_dozzleproxy"):
		p.fakeRunner.mu.Lock()
		p.fakeRunner.calls = append(p.fakeRunner.calls, cmd)
		p.fakeRunner.mu.Unlock()
		return p.net, p.netErr
	case strings.HasPrefix(cmd, "docker inspect --type container") && strings.HasSuffix(cmd, " dozzle-socket-proxy"):
		p.fakeRunner.mu.Lock()
		p.fakeRunner.calls = append(p.fakeRunner.calls, cmd)
		p.fakeRunner.mu.Unlock()
		return p.proxy, p.proxyErr
	}
	return p.fakeRunner.Run(ctx, name, args...)
}

func dozzleWorld(t *testing.T) (*world, *proxyRunner) {
	t.Helper()
	w := newWorld(t)
	pr := &proxyRunner{fakeRunner: w.run, net: proxyNetOK, proxy: proxyOK}
	w.e.Run = pr
	w.run.onUp = nil // Dozzle writes no key for a tile
	return w, pr
}

func dozzleDefaults(t *testing.T) catalog.Settings {
	a, ok := catalog.Get("dozzle")
	if !ok {
		t.Fatal("no dozzle")
	}
	return a.Defaults()
}

func checkNamed(r Review, prefix string) (Check, bool) {
	for _, c := range r.Checks {
		if strings.HasPrefix(c.Name, prefix) {
			return c, true
		}
	}
	return Check{}, false
}

func TestDozzlesReviewPassesWithItsProxyThere(t *testing.T) {
	w, _ := dozzleWorld(t)
	before := w.tree()
	r, err := w.e.Review(context.Background(), "dozzle", dozzleDefaults(t))
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK {
		t.Fatalf("checks: %+v", r.Checks)
	}
	if got := w.tree(); strings.Join(got, "\n") != strings.Join(before, "\n") {
		t.Fatal("the review changed files")
	}
	for _, name := range []string{
		"Proxy network there: mediastack_dozzleproxy (10.42.44.0/29, internal)",
		"Its Docker proxy running: dozzle-socket-proxy, alone on mediastack_dozzleproxy at 10.42.44.2",
	} {
		if c, ok := checkNamed(r, name); !ok || !c.OK {
			t.Errorf("no passing check %q: %+v", name, r.Checks)
		}
	}
	if _, ok := checkNamed(r, "Stack network there"); ok {
		t.Error("Dozzle doesn't join the stack's network, so it isn't checked")
	}
	// The review says plainly what it reads, first.
	want := "Dozzle can read every container's logs and settings, their environment variables (API keys) included, and can change nothing: its proxy answers it reads only."
	if len(r.Risks) == 0 || r.Risks[0] != want {
		t.Errorf("the review's first risk: %q", r.Risks)
	}
	for _, x := range r.Risks {
		if strings.Contains(x, render.StackNetwork) {
			t.Errorf("a stack network risk for an app that doesn't join it: %q", x)
		}
	}
	compose := strings.Join(r.Files[0].Lines, "\n")
	if !strings.Contains(compose, `ipv4_address: "10.42.44.3"`) || !strings.Contains(compose, `name: "mediastack_dozzleproxy"`) || strings.Contains(compose, "docker.sock") {
		t.Errorf("the compose file shown:\n%s", compose)
	}
	if r.Files[0].Note != "" || !strings.Contains(r.Files[2].Note, "not shown") || strings.Contains(r.Files[2].Note, render.TileKeyVar) {
		t.Errorf("no widget, so no tile key: %+v", r.Files)
	}
}

// Without the stack's step 3.2a deployed, or with its network or proxy not
// as it makes them, the review fails, saying what to do; the install refuses.
func TestDozzlesReviewFailsWithoutItsProxy(t *testing.T) {
	gone := errors.New("exit status 1")
	for name, c := range map[string]struct {
		net, proxy       string
		netErr, proxyErr error
		check, says      string
	}{
		"no network (new Docker)": {"Error response from daemon: network mediastack_dozzleproxy not found\n", proxyOK, gone, nil,
			"Proxy network there", "Docker has no network mediastack_dozzleproxy: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no network (old Docker)": {"Error: No such network: mediastack_dozzleproxy\n", proxyOK, gone, nil,
			"Proxy network there", "Docker has no network mediastack_dozzleproxy: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no proxy": {proxyNetOK, "Error: No such container: dozzle-socket-proxy\n", nil, gone,
			"Its Docker proxy running", "there's no dozzle-socket-proxy container: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"no proxy (older Docker)": {proxyNetOK, "Error: No such object: dozzle-socket-proxy\n", nil, gone,
			"Its Docker proxy running", "there's no dozzle-socket-proxy container: deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another thing not found": {"Error response from daemon: plugin \"bridge\" not found\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy: Error response from daemon: plugin"},
		"another network missing": {"Error: No such network: mediastack_dozzleproxy2\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy"},
		"another container missing": {proxyNetOK, "Error: No such container: dozzle-socket-proxy-old\n", nil, gone,
			"Its Docker proxy running", "couldn't ask Docker about dozzle-socket-proxy"},
		"the proxy stopped": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |\n", "mediastack|dozzle-socket-proxy|false|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "dozzle-socket-proxy isn't running: start it in the stack's folder (docker compose up -d dozzle-socket-proxy), or deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"a container of another project by its name": {proxyNetOK, "lookalike|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "the dozzle-socket-proxy container isn't the stack's (compose project mediastack, service dozzle-socket-proxy): deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another of the stack's services by its name": {proxyNetOK, "mediastack|socket-proxy|true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "isn't the stack's"},
		"a container not compose's": {proxyNetOK, "||true|mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "isn't the stack's"},
		"the network not internal": {"mediastack_dozzleproxy|false|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "mediastack_dozzleproxy isn't as the stack makes it (internal, 10.42.44.0/29 alone, Docker's own addresses from a range that leaves out 10.42.44.2 and 10.42.44.3): deploy the stack's step 3.2a (Dozzle's Docker proxy) first"},
		"another subnet": {"mediastack_dozzleproxy|true|10.42.45.0/29,10.42.45.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"no ip_range": {"mediastack_dozzleproxy|true|10.42.44.0/29, |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range holding Dozzle's address": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.0/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range holding the proxy's address": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.2/31 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"an ip_range outside the subnet": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.45.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"two subnets": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 10.42.46.0/29,10.42.46.4/30 |dozzle-socket-proxy \n", proxyOK, nil, nil,
			"Proxy network there", "isn't as the stack makes it"},
		"something else on the network": {"mediastack_dozzleproxy|true|10.42.44.0/29,10.42.44.4/30 |dozzle-socket-proxy someapp \n", proxyOK, nil, nil,
			"Proxy network there", "mediastack_dozzleproxy has someapp on it: only dozzle-socket-proxy belongs there, since it answers by address"},
		"the proxy on another network too": {proxyNetOK, "mediastack|dozzle-socket-proxy|true|mediastack_default=172.18.0.9 mediastack_dozzleproxy=10.42.44.2 \n", nil, nil,
			"Its Docker proxy running", "dozzle-socket-proxy isn't as the stack makes it (on mediastack_dozzleproxy alone, at 10.42.44.2)"},
		"the proxy at another address": {proxyNetOK, "mediastack|dozzle-socket-proxy|true|mediastack_dozzleproxy=10.42.44.4 \n", nil, nil,
			"Its Docker proxy running", "isn't as the stack makes it"},
		"Docker not answering": {"Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?\n", proxyOK, gone, nil,
			"Proxy network there", "couldn't ask Docker about mediastack_dozzleproxy: Cannot connect to the Docker daemon"},
	} {
		t.Run(name, func(t *testing.T) {
			w, pr := dozzleWorld(t)
			pr.net, pr.proxy, pr.netErr, pr.proxyErr = c.net, c.proxy, c.netErr, c.proxyErr
			r, err := w.e.Review(context.Background(), "dozzle", dozzleDefaults(t))
			if err != nil {
				t.Fatal(err)
			}
			got, ok := checkNamed(r, c.check)
			if r.OK || !ok || got.OK || !strings.Contains(got.Detail, c.says) {
				t.Fatalf("ok=%v %q: %+v", r.OK, c.check, r.Checks)
			}
			if _, err := w.e.Install(context.Background(), "dozzle", dozzleDefaults(t), r.Hash, Root, nil); err == nil || !strings.Contains(err.Error(), "checks don't pass") {
				t.Fatalf("install: %v", err)
			}
			if w.exists(w.path("apps/dozzle")) || w.run.upCount != 0 {
				t.Fatal("the install changed something")
			}
		})
	}
}

// With its proxy there, Dozzle installs as any app does (no tile key: its
// tile is a link) and an undo takes it out, keeping its settings folder.
func TestDozzleInstallsAndUndoes(t *testing.T) {
	w, _ := dozzleWorld(t)
	s := dozzleDefaults(t)
	r, err := w.e.Review(context.Background(), "dozzle", s)
	if err != nil || !r.OK {
		t.Fatalf("%v %+v", err, r.Checks)
	}
	op, err := w.e.Install(context.Background(), "dozzle", s, r.Hash, Root, nil)
	if err != nil {
		t.Fatalf("install: %v (%+v)", err, op)
	}
	a, _ := catalog.Get("dozzle")
	b, _ := os.ReadFile(w.path("apps/dozzle/compose.yaml"))
	st, _ := w.e.stack()
	if string(b) != render.Compose(a, s, st, false) {
		t.Fatalf("compose.yaml:\n%s", b)
	}
	if len(op.Warnings) != 0 || w.run.upCount != 1 {
		t.Fatalf("warnings %v, %d starts", op.Warnings, w.run.upCount)
	}
	if env, _ := os.ReadFile(w.path("apps/dozzle/.env")); strings.Contains(string(env), render.TileKeyVar) {
		t.Fatal("a tile key for an app with no widget")
	}
	if _, err := w.e.Remove(context.Background(), "dozzle", Root, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if w.exists(w.path("apps/dozzle/compose.yaml")) || w.exists(w.path("caddy-apps/dozzle.caddy")) || !w.exists(w.appdata+"/dozzle") {
		t.Fatalf("after the undo: %v", w.tree())
	}
}
