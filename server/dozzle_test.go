package server

import (
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Dozzle's catalog entry (step 3.2) and its proxy in the stack's compose file
// (step 3.2a) name the same network, subnet and addresses: the address
// Dozzle joins at is the one -allowfrom lets in, and the address it asks is
// the proxy's.
func TestDozzlesCatalogEntryMatchesItsProxy(t *testing.T) {
	a, ok := catalog.Get("dozzle")
	if !ok || a.ProxyNet == nil {
		t.Fatal("no dozzle, or no proxy network in its entry")
	}
	p := a.ProxyNet
	if p.Network != "mediastack_dozzleproxy" || p.Subnet != dozzleSubnet || p.Address != dozzleAddr || p.ProxyAddress != dozzleProxyAddr || p.Proxy != "dozzle-socket-proxy" {
		t.Errorf("the catalog's %+v differs from the compose file's (network mediastack_dozzleproxy, %s, Dozzle at %s, dozzle-socket-proxy at %s)", *p, dozzleSubnet, dozzleAddr, dozzleProxyAddr)
	}
	f := flags(t, service(t, "docker-compose.yml", p.Proxy))
	if got := f["-allowfrom"]; len(got) != 1 || got[0] != p.Address+"/32" {
		t.Errorf("-allowfrom %q isn't Dozzle's address %s alone", got, p.Address)
	}
	if _, ok := f["-proxyport"]; ok {
		t.Error("the proxy's port moved from 2375; DOZZLE_REMOTE_HOST names it")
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
	if !strings.Contains(strings.Join(service(t, "docker-compose.yml", p.Proxy), "\n"), "ipv4_address: "+p.ProxyAddress) {
		t.Error("the proxy isn't at the address Dozzle asks")
	}
}
