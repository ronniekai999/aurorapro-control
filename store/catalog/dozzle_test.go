package catalog

import (
	"strings"
	"testing"
)

// Dozzle's entry, as Ronnie decided it (Nov 29): the official image, behind
// Tinyauth with no login of its own, actions and the shell off by setting,
// no analytics, its own proxy network at its fixed address and never the
// stack's network or the socket, its tile a link, and the review's first
// word on what it reads.
func TestDozzlesEntry(t *testing.T) {
	a, ok := Get("dozzle")
	if !ok {
		t.Fatal("no dozzle")
	}
	if a.Image != "amir20/dozzle:latest" || a.Login != "none" || a.Widget != nil || a.StackNetwork || a.LinuxServer {
		t.Errorf("image %q, login %q, widget %v, stack network %v, linuxserver %v", a.Image, a.Login, a.Widget, a.StackNetwork, a.LinuxServer)
	}
	if a.Group != "Run the server" || a.Health != (Health{Path: "/healthcheck", Public: true}) {
		t.Errorf("group %q, health %+v", a.Group, a.Health)
	}
	if len(a.Volumes) != 1 || a.Volumes[0] != (Volume{Kind: "appdata", Target: "/data"}) {
		t.Errorf("volumes %+v: its settings folder only", a.Volumes)
	}
	want := map[string]string{
		"DOZZLE_REMOTE_HOST":          "tcp://" + a.ProxyNet.ProxyAddress + ":2375",
		"DOZZLE_ENABLE_ACTIONS":       "false",
		"DOZZLE_ENABLE_SHELL":         "false",
		"DOZZLE_AUTH_PROVIDER":        "none",
		"DOZZLE_NO_ANALYTICS":         "true",
		"DOZZLE_ENABLE_MCP":           "false",
		"DOZZLE_IMAGE_CHECK_MODE":     "off",
		"DOZZLE_DISABLE_SETUP_WIZARD": "true",
	}
	got := map[string]string{}
	for _, e := range a.Env {
		got[e.Name] = e.Value
	}
	if len(got) != len(want) {
		t.Errorf("env %v, want exactly %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("env %s = %q, want %q", k, got[k], v)
		}
	}
	if p := a.ProxyNet; p == nil || *p != (ProxyNet{Network: "mediastack_dozzleproxy", Subnet: "10.42.44.0/29", Address: "10.42.44.3",
		Proxy: "dozzle-socket-proxy", ProxyAddress: "10.42.44.2", Deploy: "the stack's step 3.2a (Dozzle's Docker proxy)"}) {
		t.Errorf("proxy network %+v", a.ProxyNet)
	}
	if len(a.Risks) == 0 || a.Risks[0] != "Dozzle can read every container's logs and settings, their environment variables (API keys) included, and can change nothing: its proxy answers it reads only." {
		t.Errorf("its first risk must say what it reads, plainly: %q", a.Risks)
	}
	if !strings.Contains(strings.Join(a.Risks, " "), "Tinyauth is the only thing in front of it") {
		t.Error("its risks must say it has no login of its own")
	}
}

// A Docker proxy's network belongs to one app: no two share one, or an
// address, and none joins the stack's own proxy networks this way.
func TestProxyNetworksBelongToOneApp(t *testing.T) {
	seen := map[string]string{}
	for _, a := range Apps {
		p := a.ProxyNet
		if p == nil {
			continue
		}
		for _, k := range []string{"network " + p.Network, "proxy " + p.Proxy} {
			if other, ok := seen[k]; ok {
				t.Errorf("%s and %s share %s", a.ID, other, k)
			}
			seen[k] = a.ID
		}
	}
	if seen["network mediastack_dozzleproxy"] != "dozzle" {
		t.Errorf("mediastack_dozzleproxy is Dozzle's: %v", seen)
	}
}

func TestCheckRefusesBadProxyNetworks(t *testing.T) {
	good := dozzle
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(p *ProxyNet, a *App){
		"the stack's default network":  func(p *ProxyNet, a *App) { p.Network = "mediastack_default" },
		"Homepage's proxy network":     func(p *ProxyNet, a *App) { p.Network = "mediastack_dockerproxy" },
		"another project's network":    func(p *ProxyNet, a *App) { p.Network = "lumi_default" },
		"a network name with a slash":  func(p *ProxyNet, a *App) { p.Network = "mediastack_x/y" },
		"a public subnet":              func(p *ProxyNet, a *App) { p.Subnet = "8.8.8.0/29"; p.Address = "8.8.8.3"; p.ProxyAddress = "8.8.8.2" },
		"a subnet not written as one":  func(p *ProxyNet, a *App) { p.Subnet = "10.42.44.3/29" },
		"a wide subnet":                func(p *ProxyNet, a *App) { p.Subnet = "10.42.0.0/16" },
		"an IPv6 subnet":               func(p *ProxyNet, a *App) { p.Subnet = "fd00::/64" },
		"an address outside it":        func(p *ProxyNet, a *App) { p.Address = "10.42.45.3" },
		"the gateway's address":        func(p *ProxyNet, a *App) { p.Address = "10.42.44.1" },
		"the network's own address":    func(p *ProxyNet, a *App) { p.Address = "10.42.44.0" },
		"its last address":             func(p *ProxyNet, a *App) { p.Address = "10.42.44.7" },
		"an address spelled otherwise": func(p *ProxyNet, a *App) { p.Address = "10.42.44.03" },
		"the proxy's address taken":    func(p *ProxyNet, a *App) { p.Address = p.ProxyAddress },
		"the proxy at the gateway":     func(p *ProxyNet, a *App) { p.ProxyAddress = "10.42.44.1" },
		"no proxy":                     func(p *ProxyNet, a *App) { p.Proxy = "" },
		"the app as its own proxy":     func(p *ProxyNet, a *App) { p.Proxy = a.ID },
		"no Deploy":                    func(p *ProxyNet, a *App) { p.Deploy = "" },
		"a Deploy on two lines":        func(p *ProxyNet, a *App) { p.Deploy = "step\n3.2a" },
		"the stack's network as well":  func(p *ProxyNet, a *App) { a.StackNetwork = true },
		"a health path with a quote":   func(p *ProxyNet, a *App) { a.Health.Path = "/health'check" },
		"a health path with a tick":    func(p *ProxyNet, a *App) { a.Health.Path = "/health`check" },
	}
	for name, breakIt := range cases {
		a := good
		p := *good.ProxyNet
		a.ProxyNet = &p
		breakIt(&p, &a)
		if err := a.Check(); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}
