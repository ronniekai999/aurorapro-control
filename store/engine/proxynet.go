package engine

import (
	"context"
	"fmt"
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
// catalog names, and nothing on it but the proxy (the app's address is free,
// and nothing else is next to the proxy, which answers by address).
func (e *Engine) checkProxyNetwork(ctx context.Context, p *catalog.ProxyNet) error {
	out, err := e.Run.Run(ctx, "docker", "network", "inspect", "--format",
		"{{.Name}}|{{.Internal}}|{{range .IPAM.Config}}{{.Subnet}} {{end}}|{{range .Containers}}{{.Name}} {{end}}", p.Network)
	if err != nil {
		if noSuch(out) {
			return fmt.Errorf("Docker has no network %s: deploy %s first", p.Network, p.Deploy)
		}
		return fmt.Errorf("couldn't ask Docker about %s: %s", p.Network, firstLine(out, err))
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 4 || f[0] != p.Network {
		return fmt.Errorf("couldn't read Docker's answer about %s", p.Network)
	}
	if subnets := strings.Fields(f[2]); f[1] != "true" || len(subnets) != 1 || subnets[0] != p.Subnet {
		return fmt.Errorf("%s isn't as the stack makes it (internal, %s alone): deploy %s first", p.Network, p.Subnet, p.Deploy)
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

// checkProxy: the proxy's container is there and running, on its network
// alone, at its address.
func (e *Engine) checkProxy(ctx context.Context, p *catalog.ProxyNet) error {
	out, err := e.Run.Run(ctx, "docker", "inspect", "--type", "container", "--format",
		"{{.State.Running}}|{{range $n, $c := .NetworkSettings.Networks}}{{$n}}={{$c.IPAddress}} {{end}}", p.Proxy)
	if err != nil {
		if noSuch(out) {
			return fmt.Errorf("there's no %s container: deploy %s first", p.Proxy, p.Deploy)
		}
		return fmt.Errorf("couldn't ask Docker about %s: %s", p.Proxy, firstLine(out, err))
	}
	running, nets, ok := strings.Cut(strings.TrimSpace(out), "|")
	if !ok {
		return fmt.Errorf("couldn't read Docker's answer about %s", p.Proxy)
	}
	if running != "true" {
		return fmt.Errorf("%s isn't running: start it in the stack's folder (docker compose up -d %s), or deploy %s first", p.Proxy, p.Proxy, p.Deploy)
	}
	if want := p.Network + "=" + p.ProxyAddress; strings.TrimSpace(nets) != want {
		return fmt.Errorf("%s isn't as the stack makes it (on %s alone, at %s): deploy %s first", p.Proxy, p.Network, p.ProxyAddress, p.Deploy)
	}
	return nil
}

// noSuch says whether Docker's answer is that the thing asked about isn't
// there ("No such network", "No such container", or "network … not found").
func noSuch(out string) bool {
	return strings.Contains(out, "No such") || strings.Contains(out, "not found")
}
