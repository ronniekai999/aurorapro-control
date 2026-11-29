package engine

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// The review's checks for an app on a Docker proxy's network (catalog
// ProxyNet: Dozzle's, made by the stack's step 3.2a). The stack makes the
// network and the proxy, never the Store: these check both are there as it
// makes them, so the app starts next to its proxy and nothing else. A check
// that finds either missing says what to deploy.

// proxyNetworkCheckName and proxyCheckName are the checks' names in a review.
func proxyNetworkCheckName(p *catalog.ProxyNet) string {
	return "Proxy network there: " + p.Network + " (" + p.Subnet + ", internal)"
}

func proxyCheckName(p *catalog.ProxyNet) string {
	return "Its Docker proxy running: " + p.Proxy + ", alone on " + p.Network + " at " + p.ProxyAddress
}

// checkProxyNetwork: Docker has the network, internal, with the subnet the
// catalog names and an ip_range that holds neither the app's address nor
// the proxy's (so Docker hands neither to anything that joins without one),
// and nothing on it but the proxy (the app's address is free, and nothing
// else is next to the proxy, which answers by address).
func (e *Engine) checkProxyNetwork(ctx context.Context, p *catalog.ProxyNet) error {
	out, err := e.Run.Run(ctx, "docker", "network", "inspect", "--format",
		"{{.Name}}|{{.Internal}}|{{range .IPAM.Config}}{{.Subnet}},{{.IPRange}} {{end}}|{{range .Containers}}{{.Name}} {{end}}", p.Network)
	if err != nil {
		if noSuchNetwork(out, p.Network) {
			return fmt.Errorf("Docker has no network %s: deploy %s first", p.Network, p.Deploy)
		}
		return fmt.Errorf("couldn't ask Docker about %s: %s", p.Network, firstLine(out, err))
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 4 || f[0] != p.Network {
		return fmt.Errorf("couldn't read Docker's answer about %s", p.Network)
	}
	configs := strings.Fields(f[2])
	subnet, ipRange, _ := strings.Cut(strings.Join(configs, " "), ",")
	if f[1] != "true" || len(configs) != 1 || subnet != p.Subnet || !rangeLeavesOut(ipRange, p.Subnet, p.Address, p.ProxyAddress) {
		return fmt.Errorf("%s isn't as the stack makes it (internal, %s alone, Docker's own addresses from a range that leaves out %s and %s): deploy %s first", p.Network, p.Subnet, p.ProxyAddress, p.Address, p.Deploy)
	}
	var others []string
	for _, n := range strings.Fields(f[3]) {
		if n != p.Proxy {
			others = append(others, n)
		}
	}
	if len(others) > 0 {
		sort.Strings(others)
		return fmt.Errorf("%s has %s on it: only %s belongs there, since it answers by address", p.Network, strings.Join(others, ", "), p.Proxy)
	}
	return nil
}

// rangeLeavesOut says whether ipRange is a range inside subnet that holds
// none of addrs.
func rangeLeavesOut(ipRange, subnet string, addrs ...string) bool {
	_, r, err := net.ParseCIDR(ipRange)
	if err != nil || r.String() != ipRange {
		return false
	}
	_, n, err := net.ParseCIDR(subnet)
	if err != nil || !n.Contains(r.IP) {
		return false
	}
	for _, a := range addrs {
		if ip := net.ParseIP(a); ip == nil || r.Contains(ip) {
			return false
		}
	}
	return true
}

// stackProject is the stack's compose project: its networks are
// mediastack_<name> (catalog ProxyNet requires that of a proxy's network).
const stackProject = "mediastack"

// checkProxy: the proxy's container is the stack's (compose project
// mediastack, service Proxy), running, on its network alone, at its address.
func (e *Engine) checkProxy(ctx context.Context, p *catalog.ProxyNet) error {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		`{{index .Config.Labels "com.docker.compose.project"}}|{{index .Config.Labels "com.docker.compose.service"}}|{{.State.Running}}|{{range $n, $c := .NetworkSettings.Networks}}{{$n}}={{$c.IPAddress}} {{end}}`, p.Proxy)
	if err != nil {
		if noSuchContainer(out, p.Proxy) {
			return fmt.Errorf("there's no %s container: deploy %s first", p.Proxy, p.Deploy)
		}
		return fmt.Errorf("couldn't ask Docker about %s: %s", p.Proxy, firstLine(out, err))
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 4 {
		return fmt.Errorf("couldn't read Docker's answer about %s", p.Proxy)
	}
	if f[0] != stackProject || f[1] != p.Proxy {
		return fmt.Errorf("the %s container isn't the stack's (compose project %s, service %s): deploy %s first", p.Proxy, stackProject, p.Proxy, p.Deploy)
	}
	if f[2] != "true" {
		return fmt.Errorf("%s isn't running: start it in the stack's folder (docker compose up -d %s), or deploy %s first", p.Proxy, p.Proxy, p.Deploy)
	}
	if want := p.Network + "=" + p.ProxyAddress; strings.TrimSpace(f[3]) != want {
		return fmt.Errorf("%s isn't as the stack makes it (on %s alone, at %s): deploy %s first", p.Proxy, p.Network, p.ProxyAddress, p.Deploy)
	}
	return nil
}

// noSuchNetwork and noSuchContainer say whether Docker's answer is that the
// network or container asked about isn't there, in the words Docker's
// versions use, naming it exactly: "network <name> not found" or "No such
// network: <name>"; "No such container: <name>" or "No such object: <name>".
func noSuchNetwork(out, name string) bool {
	return saysLine(out, "network "+name+" not found", "No such network: "+name)
}

func noSuchContainer(out, name string) bool {
	return saysLine(out, "No such container: "+name, "No such object: "+name)
}

// saysLine says whether a line of out ends with one of the endings (after
// its spaces), so a name is matched whole, not as the start of another.
func saysLine(out string, endings ...string) bool {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		for _, e := range endings {
			if strings.HasSuffix(l, e) && (len(l) == len(e) || strings.ContainsAny(l[len(l)-len(e)-1:len(l)-len(e)], " :")) {
				return true
			}
		}
	}
	return false
}
