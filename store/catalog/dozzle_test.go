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
		"DOZZLE_AUTO_UPDATE":          "off",
		"DOZZLE_AUTO_CLEANUP":         "off",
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
	for _, w := range []string{"Dozzle Cloud", "webhook", "agent"} {
		if !strings.Contains(strings.Join(a.Risks, " "), w) {
			t.Errorf("its risks must say anyone past its door can send logs out through %s", w)
		}
	}
}

// A Docker proxy's network belongs to one app: no two share one, a proxy
// or an address, and no two subnets overlap.
func TestProxyNetworksBelongToOneApp(t *testing.T) {
	if bad := ProxyNetClashes(Apps); len(bad) > 0 {
		t.Errorf("the catalog: %q", bad)
	}
	d, _ := Get("dozzle")
	if d.ProxyNet == nil || d.ProxyNet.Network != "mediastack_dozzleproxy" {
		t.Fatalf("mediastack_dozzleproxy is Dozzle's: %+v", d.ProxyNet)
	}
	other := func(change func(p *ProxyNet)) App {
		p := ProxyNet{Network: "mediastack_otherproxy", Subnet: "10.42.45.0/29", Address: "10.42.45.3",
			Proxy: "other-socket-proxy", ProxyAddress: "10.42.45.2", Deploy: "a step"}
		change(&p)
		return App{ID: "other", ProxyNet: &p}
	}
	if bad := ProxyNetClashes([]App{d, other(func(*ProxyNet) {})}); len(bad) > 0 {
		t.Errorf("two apps apart: %q", bad)
	}
	for name, c := range map[string]struct {
		change func(p *ProxyNet)
		says   string
	}{
		"the same network":    {func(p *ProxyNet) { p.Network = "mediastack_dozzleproxy" }, "share network mediastack_dozzleproxy"},
		"the same proxy":      {func(p *ProxyNet) { p.Proxy = "dozzle-socket-proxy" }, "share proxy dozzle-socket-proxy"},
		"the same address":    {func(p *ProxyNet) { p.Address = "10.42.44.3" }, "share address 10.42.44.3"},
		"the proxy's address": {func(p *ProxyNet) { p.ProxyAddress = "10.42.44.2" }, "share address 10.42.44.2"},
		"the same subnet":     {func(p *ProxyNet) { p.Subnet = "10.42.44.0/29" }, "proxy networks overlap"},
		"a subnet holding it": {func(p *ProxyNet) { p.Subnet = "10.42.44.0/24" }, "proxy networks overlap"},
		"a subnet inside it":  {func(p *ProxyNet) { p.Subnet = "10.42.44.4/30" }, "proxy networks overlap"},
	} {
		if bad := ProxyNetClashes([]App{d, other(c.change)}); !strings.Contains(strings.Join(bad, "; "), c.says) {
			t.Errorf("%s: %q", name, bad)
		}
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
