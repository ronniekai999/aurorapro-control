package server

import (
	"net"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Every catalog app on a Docker proxy's network (catalog ProxyNet; step 3.2:
// Dozzle) names it as the stack's compose file makes it (step 3.2a): the
// network (internal, its subnet, Docker's own addresses from an ip_range
// that leaves out the app's, the proxy's and the gateway's), the proxy
// alone on it at the address the app asks, answering the app's address
// alone, on 2375.
func TestEveryProxyNetMatchesTheStack(t *testing.T) {
	found := 0
	for _, a := range catalog.Apps {
		p := a.ProxyNet
		if p == nil {
			continue
		}
		found++
		key, ok := strings.CutPrefix(p.Network, "mediastack_")
		if !ok {
			t.Errorf("%s: %s isn't one of the stack's networks", a.ID, p.Network)
			continue
		}
		// The network's definition: internal, and one IPAM config.
		def := map[string]string{}
		for _, l := range service(t, "docker-compose.yml", key) {
			v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "- "))
			if k, val, ok := strings.Cut(v, ":"); ok && !strings.HasPrefix(v, "#") {
				def[k] = strings.TrimSpace(val)
			}
		}
		if def["internal"] != "true" || def["subnet"] != p.Subnet || def["gateway"] == "" || def["ip_range"] == "" {
			t.Errorf("%s: networks: %s is %v, want internal, subnet %s, a gateway and an ip_range", a.ID, key, def, p.Subnet)
		}
		_, subnet, _ := net.ParseCIDR(p.Subnet)
		_, ipRange, err := net.ParseCIDR(def["ip_range"])
		if err != nil || subnet == nil || !subnet.Contains(ipRange.IP) {
			t.Errorf("%s: ip_range %q isn't inside %s", a.ID, def["ip_range"], p.Subnet)
		} else {
			for _, ip := range []string{p.Address, p.ProxyAddress, def["gateway"]} {
				if ipRange.Contains(net.ParseIP(ip)) {
					t.Errorf("%s: ip_range %s holds %s, which Docker could then hand out", a.ID, def["ip_range"], ip)
				}
			}
		}
		if gw := net.ParseIP(def["gateway"]); gw == nil || gw.String() == p.Address || gw.String() == p.ProxyAddress {
			t.Errorf("%s: the gateway %q is the app's or the proxy's address", a.ID, def["gateway"])
		}
		// The proxy: alone on the network, at its address, answering the
		// app's address alone, on its default port.
		onlyTheseJoin(t, "docker-compose.yml", key, p.Proxy)
		lines := service(t, "docker-compose.yml", p.Proxy)
		f := flags(t, lines)
		if got := f["-allowfrom"]; len(got) != 1 || got[0] != p.Address+"/32" {
			t.Errorf("%s: %s -allowfrom %q isn't the app's address %s alone", a.ID, p.Proxy, got, p.Address)
		}
		if _, ok := f["-proxyport"]; ok {
			t.Errorf("%s: %s's port moved from 2375, which the app asks", a.ID, p.Proxy)
		}
		var nets []string
		in := false
		for _, l := range lines {
			if keyLine.MatchString(l) {
				in = strings.HasPrefix(l, "    networks:")
				continue
			}
			if v := strings.TrimSpace(l); in && v != "" && !strings.HasPrefix(v, "#") {
				nets = append(nets, v)
			}
		}
		if want := []string{key + ":", "ipv4_address: " + p.ProxyAddress}; strings.Join(nets, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: %s's networks %q, want %q", a.ID, p.Proxy, nets, want)
		}
		// The app asks the proxy at its address and port.
		asks := false
		for _, e := range a.Env {
			asks = asks || e.Value == "tcp://"+p.ProxyAddress+":2375"
		}
		if !asks {
			t.Errorf("%s: nothing in its environment names tcp://%s:2375", a.ID, p.ProxyAddress)
		}
	}
	if found == 0 {
		t.Fatal("no catalog app on a proxy network: Dozzle is (3.2)")
	}
}

// Dozzle's entry names the addresses server/proxies_test.go pins, and asks
// its proxy as its remote host, never through DOCKER_HOST (its local
// client's).
func TestDozzlesCatalogEntryMatchesItsProxy(t *testing.T) {
	a, ok := catalog.Get("dozzle")
	if !ok || a.ProxyNet == nil {
		t.Fatal("no dozzle, or no proxy network in its entry")
	}
	p := a.ProxyNet
	if p.Network != "mediastack_dozzleproxy" || p.Subnet != dozzleSubnet || p.Address != dozzleAddr || p.ProxyAddress != dozzleProxyAddr || p.Proxy != "dozzle-socket-proxy" {
		t.Errorf("the catalog's %+v differs from the compose file's (network mediastack_dozzleproxy, %s, Dozzle at %s, dozzle-socket-proxy at %s)", *p, dozzleSubnet, dozzleAddr, dozzleProxyAddr)
	}
	host := ""
	for _, e := range a.Env {
		if e.Name == "DOZZLE_REMOTE_HOST" {
			host = e.Value
		}
		if e.Name == "DOCKER_HOST" {
			t.Error("Dozzle's DOCKER_HOST would be its local client's: leave it out")
		}
	}
	if host != "tcp://"+p.ProxyAddress+":2375" {
		t.Errorf("DOZZLE_REMOTE_HOST %q isn't the proxy's address and port", host)
	}
}
