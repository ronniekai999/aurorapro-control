package catalog

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

// ProxyNet is a network the stack makes for one app's own Docker proxy
// (step 3.2a: mediastack_dozzleproxy, for Dozzle). The app joins it at
// Address, the one address the proxy answers, and reaches the proxy at
// ProxyAddress (named in the app's own Env, the way the app takes it). The
// stack's compose file makes the network and the proxy, never the Store:
// the review checks the network is there as the stack makes it (internal,
// Subnet) with nothing on it but Proxy, and Proxy running on it alone, at
// ProxyAddress.
type ProxyNet struct {
	Network      string // Docker's name for it: mediastack_<name>
	Subnet       string // its IPv4 subnet, as the stack's compose file makes it
	Address      string // the app's address on it, the only one the proxy answers
	Proxy        string // the proxy's container
	ProxyAddress string // the proxy's address on it
	// Deploy names what makes them, for the review to say when they're
	// missing: "the stack's step 3.2a (Dozzle's Docker proxy)".
	Deploy string
}

var (
	proxyNetRE   = regexp.MustCompile(`^mediastack_[a-z0-9]{1,32}$`)
	containerRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	privateNets  = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}
	notProxyNets = []string{"mediastack_default", "mediastack_dockerproxy"}
)

// proxyNetProblems reports what's wrong with an app's ProxyNet, and with
// its health path as a route puts it, for App.Check.
func (a App) proxyNetProblems() []string {
	var bad []string
	// render puts the public health path in a Caddy expression, between
	// single quotes, so it may hold none (nor a backslash or a backtick).
	if strings.ContainsAny(a.Health.Path, "'`\\") {
		bad = append(bad, "health path must have no quotes, backticks or backslashes")
	}
	p := a.ProxyNet
	if p == nil {
		return bad
	}
	if !proxyNetRE.MatchString(p.Network) || contains(notProxyNets, p.Network) {
		bad = append(bad, "proxy network must be one of the stack's (mediastack_<name>), never its default network or Homepage's proxy network")
	}
	if !containerRE.MatchString(p.Proxy) || p.Proxy == a.ID {
		bad = append(bad, "proxy must be a container name, not the app's own")
	}
	if strings.TrimSpace(p.Deploy) == "" || strings.ContainsAny(p.Deploy, "\n\r\"\\`$") {
		bad = append(bad, "proxy network's Deploy must say what makes it, on one line with no quotes, backslashes or $")
	}
	// A small private IPv4 subnet, written as itself; the two addresses on
	// it, neither the network's, its gateway's (the host's) nor its last.
	ip, subnet, err := net.ParseCIDR(p.Subnet)
	if err != nil || ip.To4() == nil || !ip.Equal(subnet.IP) || subnet.String() != p.Subnet {
		bad = append(bad, "proxy network's subnet must be an IPv4 network, written as itself")
		return bad
	}
	if ones, _ := subnet.Mask.Size(); ones < 24 || ones > 29 {
		bad = append(bad, "proxy network's subnet must be /24 to /29")
	}
	private := false
	for _, c := range privateNets {
		_, n, _ := net.ParseCIDR(c)
		private = private || n.Contains(subnet.IP)
	}
	if !private {
		bad = append(bad, "proxy network's subnet must be private")
	}
	host := func(what, s string) net.IP {
		a := net.ParseIP(s)
		if a == nil || a.To4() == nil || a.String() != s || !subnet.Contains(a) {
			bad = append(bad, fmt.Sprintf("proxy network's %s must be an IPv4 address in its subnet", what))
			return nil
		}
		a = a.To4()
		first, gw, last := subnet.IP.To4(), make(net.IP, 4), make(net.IP, 4)
		copy(gw, first)
		gw[3]++
		for i := range last {
			last[i] = first[i] | ^subnet.Mask[i]
		}
		if a.Equal(first) || a.Equal(gw) || a.Equal(last) {
			bad = append(bad, fmt.Sprintf("proxy network's %s can't be its subnet's first, gateway or last address", what))
		}
		return a
	}
	if x, y := host("address", p.Address), host("proxy address", p.ProxyAddress); x != nil && x.Equal(y) {
		bad = append(bad, "the app and its proxy can't share an address")
	}
	// Every app on the stack's network could reach it past Tinyauth, and
	// with it, what the proxy answers.
	if a.StackNetwork {
		bad = append(bad, "an app on a Docker proxy's network stays off the stack's network")
	}
	return bad
}

// ProxyNetClashes says where apps' Docker proxy networks clash: a network,
// a proxy or an address that two apps name, or subnets that overlap. Such a
// network belongs to one app, the only one its proxy answers, so the
// catalog has none (TestProxyNetworksBelongToOneApp).
func ProxyNetClashes(apps []App) []string {
	var bad []string
	type seen struct {
		id     string
		subnet *net.IPNet
	}
	var all []seen
	names := map[string]string{}
	for _, a := range apps {
		p := a.ProxyNet
		if p == nil {
			continue
		}
		for _, k := range []string{"network " + p.Network, "proxy " + p.Proxy, "address " + p.Address, "address " + p.ProxyAddress} {
			if other, ok := names[k]; ok && other != a.ID {
				bad = append(bad, fmt.Sprintf("%s and %s share %s", other, a.ID, k))
			}
			names[k] = a.ID
		}
		_, n, err := net.ParseCIDR(p.Subnet)
		if err != nil {
			bad = append(bad, a.ID+"'s proxy network has no subnet")
			continue
		}
		for _, o := range all {
			if o.subnet.Contains(n.IP) || n.Contains(o.subnet.IP) {
				bad = append(bad, fmt.Sprintf("%s's and %s's proxy networks overlap (%s, %s)", o.id, a.ID, o.subnet, n))
			}
		}
		all = append(all, seen{a.ID, n})
	}
	return bad
}
