// Package server holds the live server's stack files. This test pins what the three
// Docker proxies in them may answer (Store steps 2.0b and 3.2a): the path lists,
// and the addresses two of them answer, are the only thing standing between a
// host process and every container's settings.
package server

import (
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The image, by tag and by digest (the digest is what Docker pulls).
const proxyImage = "ghcr.io/wollomatic/socket-proxy:1.13.1@sha256:e78e68ba3ea4a6bf8ee47865ac1d1f98d525c3660df948554e766283c40d3f4b"

// The proxies' rules, exactly. A change here is a change to what any program
// that reaches a proxy may read: update the cases below with it.
const (
	homepageGET   = `(/v1\.[0-9]+)?/(_ping|version|containers/json|containers/[^/.][^/]*/(json|stats))`
	monitoringGET = `(/v1\.[0-9]+)?/(_ping|version|info|containers/json|containers/[^/.][^/]*/stats|images/[^/.][^/]*(/[^/.][^/]*)*/json)`
	dozzleGET     = `(/v1\.[0-9]+)?/(_ping|version|info|events|containers/json|containers/[^/.][^/]*/(json|logs|stats))`
	pingHEAD      = `(/v1\.[0-9]+)?/_ping`
)

// Dozzle's proxy network (step 3.2a): its subnet, the proxy's own address on
// it, and Dozzle's, the one address the proxy answers. Dozzle's catalog entry
// (step 3.2) uses the same three.
const (
	dozzleSubnet    = "10.42.44.0/29"
	dozzleProxyAddr = "10.42.44.2"
	dozzleAddr      = "10.42.44.3"
	dozzleIPRange   = "10.42.44.4/30" // what Docker hands out by itself: neither address above
	dozzleGateway   = "10.42.44.1"    // the host
)

// service returns the lines of one service's block in a compose file: from its
// name to the next line, other than a comment, indented two spaces or less.
func service(t *testing.T, file, name string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		if line == "  "+name+":" {
			in = true
			continue
		}
		v := strings.TrimSpace(line)
		if in && v != "" && !strings.HasPrefix(v, "#") && !strings.HasPrefix(line, "   ") {
			break
		}
		if in {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s: no service %s", file, name)
	}
	return out
}

var (
	keyLine    = regexp.MustCompile(`^    ([A-Za-z_]+):(.*)$`)
	yamlAnchor = regexp.MustCompile(`(^|[\s:\[,{-])[&*][A-Za-z0-9_]`)
	quotedKey  = regexp.MustCompile(`^\s*(- )?["'][^"']*["']\s*:`)
)

// keys returns the service's settings (its top-level keys) and what follows each
// key on its own line.
func keys(lines []string) map[string]string {
	got := map[string]string{}
	for _, l := range lines {
		if m := keyLine.FindStringSubmatch(l); m != nil {
			got[m[1]] = strings.TrimSpace(m[2])
		}
	}
	return got
}

// items returns the list items under one key, each without its "- " and any
// trailing comment. A line under the key that isn't a list item fails the test:
// these files never use compose's long forms.
func items(t *testing.T, lines []string, key string) []string {
	t.Helper()
	var out []string
	in := false
	for _, l := range lines {
		if keyLine.MatchString(l) {
			in = strings.HasPrefix(l, "    "+key+":")
			continue
		}
		v := strings.TrimSpace(l)
		if !in || v == "" || strings.HasPrefix(v, "#") {
			continue
		}
		if !strings.HasPrefix(l, "      - ") {
			t.Fatalf("%s: %q isn't a list item", key, l)
		}
		v = strings.TrimSpace(strings.TrimPrefix(v, "- "))
		if strings.HasPrefix(v, `"`) {
			if i := strings.Index(v[1:], `"`); i >= 0 {
				v = v[:i+2] // the quoted string; anything after is a comment
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out = append(out, v)
	}
	return out
}

// quoted returns items that must all be double-quoted strings, unquoted the way
// compose reads them ("\\" is one backslash).
func quoted(t *testing.T, lines []string, key string) []string {
	t.Helper()
	var out []string
	for _, v := range items(t, lines, key) {
		if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
			t.Fatalf("%s: item %q isn't a double-quoted string", key, v)
		}
		out = append(out, strings.ReplaceAll(v[1:len(v)-1], `\\`, `\`))
	}
	return out
}

// flags returns the proxy's command line as flag -> values.
func flags(t *testing.T, lines []string) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for _, v := range quoted(t, lines, "command") {
		k, val, ok := strings.Cut(v, "=")
		if !ok || !strings.HasPrefix(k, "-") {
			t.Fatalf("command item %q isn't -flag=value", v)
		}
		got[k] = append(got[k], val)
	}
	return got
}

// anchored compiles a pattern the way the proxy does ("^" + it + "$").
func anchored(t *testing.T, p string) *regexp.Regexp {
	t.Helper()
	r, err := regexp.Compile("^" + p + "$")
	if err != nil {
		t.Fatalf("%q: %v", p, err)
	}
	return r
}

type proxy struct {
	file, name string
	get        string   // the -allowGET pattern, exactly
	extra      []string // settings beyond the common ones
	allow      []string // GETs its callers make
	refuse     []string // GETs it must refuse, besides neither
}

// The settings every proxy has, and the only ones, besides each one's extra:
// no environment (the proxy also reads SP_* variables, which add methods or
// per-container rules), no entrypoint, no labels, no other mounts.
var common = []string{"image", "container_name", "restart", "user", "read_only", "cap_drop", "security_opt", "command", "volumes"}

func checkProxy(t *testing.T, p proxy) map[string][]string {
	t.Helper()
	lines := service(t, p.file, p.name)
	where := p.file + " " + p.name
	k := keys(lines)
	want := map[string]bool{}
	for _, s := range append(append([]string{}, common...), p.extra...) {
		want[s] = true
		if _, ok := k[s]; !ok {
			t.Errorf("%s: no %s", where, s)
		}
	}
	for s := range k {
		if !want[s] {
			t.Errorf("%s: unexpected setting %s", where, s)
		}
	}
	for _, l := range lines {
		v := strings.TrimSpace(l)
		if v == "" || strings.HasPrefix(v, "#") {
			continue
		}
		switch {
		case strings.Contains(l, "SP_"):
			t.Errorf("%s: %q: the proxy takes settings from SP_ variables; keep them all in command", where, v)
		case !keyLine.MatchString(l) && !strings.HasPrefix(l, "      "):
			t.Errorf("%s: %q: every line is a setting (four spaces in) or part of one", where, l)
		case strings.Contains(l, "<<") || yamlAnchor.MatchString(l) || quotedKey.MatchString(l):
			t.Errorf("%s: %q: no merge keys, anchors, aliases or quoted keys here, which could carry settings this test can't see", where, v)
		}
	}
	for s, v := range map[string]string{
		"image":          proxyImage,
		"container_name": p.name,
		"restart":        "unless-stopped",
		"user":           `"0:0"             # owns the socket; no capabilities beyond that`,
		"read_only":      "true",
		"cap_drop":       "[ALL]",
		"security_opt":   `["no-new-privileges:true"]`,
		"command":        "",
		"volumes":        "",
	} {
		if got := k[s]; got != v {
			t.Errorf("%s: %s: %q, want %q", where, s, got, v)
		}
	}
	if v := items(t, lines, "volumes"); len(v) != 1 || v[0] != "/var/run/docker.sock:/var/run/docker.sock:ro" {
		t.Errorf("%s: volumes %q: the only mount must be the Docker socket, read-only", where, v)
	}

	f := flags(t, lines)
	for fl := range f {
		switch fl {
		case "-listenip", "-allowfrom", "-allowGET", "-allowHEAD":
		default:
			t.Errorf("%s: unexpected flag %s (only GET and HEAD, never another method)", where, fl)
		}
	}
	if got := f["-listenip"]; len(got) != 1 || got[0] != "0.0.0.0" {
		t.Errorf("%s: -listenip = %v, want 0.0.0.0 (the default listens inside the container only)", where, got)
	}
	if got := f["-allowGET"]; len(got) != 1 || got[0] != p.get {
		t.Fatalf("%s: -allowGET = %q, want %q", where, got, p.get)
	}
	if got := f["-allowHEAD"]; len(got) != 1 || got[0] != pingHEAD {
		t.Fatalf("%s: -allowHEAD = %q, want %q", where, got, pingHEAD)
	}
	get := anchored(t, p.get)
	for _, path := range p.allow {
		if !get.MatchString(path) {
			t.Errorf("%s: GET %s refused, but its callers need it", where, path)
		}
	}
	for _, path := range append(append([]string{}, neither...), p.refuse...) {
		if get.MatchString(path) {
			t.Errorf("%s: GET %s allowed", where, path)
		}
	}
	head := anchored(t, pingHEAD)
	for _, path := range []string{"/_ping", "/v1.47/_ping"} {
		if !head.MatchString(path) {
			t.Errorf("%s: HEAD %s refused", where, path)
		}
	}
	for _, path := range []string{"/containers/json", "/containers/abc/archive", "/version", "/_ping/x"} {
		if head.MatchString(path) {
			t.Errorf("%s: HEAD %s allowed", where, path)
		}
	}
	return f
}

func has(lines []string, want string) bool {
	for _, l := range lines {
		if l == want || strings.TrimSpace(l) == want {
			return true
		}
	}
	return false
}

// Never answered by any of the proxies: a container's files, exec, attach or
// export, the image tarballs and history, the registry lookups, other API
// sections, and anything reached through a dot segment or a stray slash.
var neither = []string{
	"/containers/abc/archive", "/v1.47/containers/abc/archive",
	"/containers/abc/export", "/containers/abc/attach",
	"/containers/abc/attach/ws", "/containers/abc/top", "/containers/abc/changes",
	"/exec/abc/json", "/exec/abc/start", "/images/x/get", "/images/get", "/images/x/history",
	"/distribution/x/json",
	"/containers/../containers/abc/archive", "/containers/./json",
	"/containers/abc/logs/../archive", "/containers/../logs", "/containers/./logs", "/events/x",
	"/images/../containers/abc/json", "/images/x/../../containers/abc/json",
	"/images/x/./json", "/containers/abc/stats/../logs", "/containers/abc/stats/",
	"//containers/json", "/containers//stats",
	"/volumes", "/networks", "/secrets", "/configs", "/swarm", "/services", "/tasks",
	"/nodes", "/plugins", "/system/df", "/session", "/build",
}

// A container's logs and Docker's events: Dozzle's proxy answers them (to
// Dozzle alone), and the other two never do.
var logsAndEvents = []string{"/containers/abc/logs", "/v1.47/containers/abc/logs", "/events", "/v1.47/events"}

func TestHomepageProxy(t *testing.T) {
	f := checkProxy(t, proxy{
		file: "docker-compose.yml", name: "socket-proxy", get: homepageGET, extra: []string{"networks"},
		allow: []string{"/_ping", "/version", "/containers/json", "/v1.47/containers/json",
			"/containers/abc123/json", "/containers/homepage/stats", "/v1.41/containers/sonarr/stats"},
		refuse: append([]string{"/info", "/images/x/json", "/containers/a/b/json"}, logsAndEvents...),
	})
	lines := service(t, "docker-compose.yml", "socket-proxy")
	if n := items(t, lines, "networks"); len(n) != 1 || n[0] != "dockerproxy" {
		t.Errorf("socket-proxy: networks %q: its only network must be dockerproxy, which only Homepage shares", n)
	}
	onlyTheseJoin(t, "docker-compose.yml", "dockerproxy", "homepage", "socket-proxy")

	// Homepage's side of the dockerproxy network, never its gateway (the host).
	b, _ := os.ReadFile("docker-compose.yml")
	if !strings.Contains(string(b), "- subnet: 10.42.43.0/29") {
		t.Fatal("docker-compose.yml: the dockerproxy subnet moved; update -allowfrom and this test")
	}
	from := strings.Split(strings.Join(f["-allowfrom"], ","), ",")
	in := func(ip string) bool {
		for _, c := range from {
			_, n, err := net.ParseCIDR(c)
			if err != nil {
				t.Fatalf("-allowfrom %q is not a CIDR (a hostname is looked up on every request)", c)
			}
			if n.Contains(net.ParseIP(ip)) {
				return true
			}
		}
		return false
	}
	for i := 0; i < 8; i++ {
		ip := net.IPv4(10, 42, 43, byte(i)).String()
		want := i >= 2 // .0 is the network, .1 the gateway: the host itself
		if got := in(ip); got != want {
			t.Errorf("-allowfrom %v: %s allowed = %v, want %v", from, ip, got, want)
		}
	}
	for _, ip := range []string{"127.0.0.1", "172.17.0.1", "10.42.43.8", "10.42.42.1"} {
		if in(ip) {
			t.Errorf("-allowfrom %v reaches %s, past the dockerproxy network", from, ip)
		}
	}
}

// onlyTheseJoin fails if anything but the given services and the network's own
// definition mentions the network in the stack's compose file (a second
// network key naming mediastack_<network> included), or if those services
// carry a YAML anchor another service could reuse: each proxy hands every
// container's settings to an address on its network.
func onlyTheseJoin(t *testing.T, file, network string, services ...string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	anchor := regexp.MustCompile(`(^|[\s:\[,{-])&[A-Za-z0-9_]`)
	section, svc := "", ""
	for _, l := range strings.Split(string(b), "\n") {
		code := l
		if i := strings.Index(code, "#"); i >= 0 {
			code = code[:i]
		}
		if strings.TrimSpace(code) == "" {
			continue
		}
		switch {
		case !strings.HasPrefix(code, " "):
			section, svc = strings.TrimSuffix(strings.TrimSpace(code), ":"), ""
		case section == "services" && strings.HasPrefix(code, "  ") && !strings.HasPrefix(code, "   "):
			svc = strings.TrimSuffix(strings.TrimSpace(code), ":")
		}
		ours := false
		for _, s := range services {
			ours = ours || (section == "services" && svc == s)
		}
		if ours && anchor.MatchString(code) {
			t.Errorf("%s: %q (in %s): no YAML anchors in %s, which another service could reuse", file, strings.TrimSpace(l), svc, strings.Join(services, " or "))
		}
		if !strings.Contains(code, network) {
			continue
		}
		if ours || (section == "networks" && code == "  "+network+":") {
			continue
		}
		t.Errorf("%s: %q (in %s %s): only %s may join %s", file, strings.TrimSpace(l), section, svc, strings.Join(services, " and "), network)
	}
}

// Dozzle's proxy (step 3.2a) answers what Dozzle reads, logs and events
// included, on a network of its own at a fixed address, to Dozzle's fixed
// address alone: never the gateway (the host), nor anything else on any
// network.
func TestDozzleProxy(t *testing.T) {
	f := checkProxy(t, proxy{
		file: "docker-compose.yml", name: "dozzle-socket-proxy", get: dozzleGET, extra: []string{"networks"},
		allow: append([]string{"/_ping", "/v1.47/_ping", "/version", "/v1.47/version", "/info", "/v1.47/info",
			"/containers/json", "/v1.47/containers/json", "/containers/0123abcd/json", "/v1.47/containers/0123abcd/json",
			"/containers/0123abcd/stats", "/v1.47/containers/0123abcd/stats"}, logsAndEvents...),
		refuse: []string{"/images/x/json", "/images/json", "/containers/a/b/json", "/containers/a/b/logs",
			"/containers/abc/logs/x", "/containers/abc/logs/", "/v1.47/events/x", "/info/x", "/version/x",
			"/containers/.abc/logs", "/containers/abc/json/../logs"},
	})
	lines := service(t, "docker-compose.yml", "dozzle-socket-proxy")
	// Its one network, at its fixed address, as compose's long form says it
	// and nothing else under it.
	var nets []string
	in := false
	for _, l := range lines {
		if keyLine.MatchString(l) {
			in = strings.HasPrefix(l, "    networks:")
			continue
		}
		if v := strings.TrimSpace(l); in && v != "" && !strings.HasPrefix(v, "#") {
			nets = append(nets, l)
		}
	}
	if want := []string{"      dozzleproxy:", "        ipv4_address: " + dozzleProxyAddr}; strings.Join(nets, "\n") != strings.Join(want, "\n") {
		t.Errorf("dozzle-socket-proxy: networks %q, want %q: its only network is dozzleproxy, at its fixed address", nets, want)
	}
	onlyTheseJoin(t, "docker-compose.yml", "dozzleproxy", "dozzle-socket-proxy")

	// The network: internal, its subnet fixed, nothing else set.
	var def []string
	for _, l := range service(t, "docker-compose.yml", "dozzleproxy") {
		if v := strings.TrimSpace(l); v != "" && !strings.HasPrefix(v, "#") {
			def = append(def, l)
		}
	}
	if want := []string{"    internal: true", "    ipam:", "      config:", "        - subnet: " + dozzleSubnet,
		"          ip_range: " + dozzleIPRange, "          gateway: " + dozzleGateway}; strings.Join(def, "\n") != strings.Join(want, "\n") {
		t.Errorf("networks: dozzleproxy is %q, want %q", def, want)
	}
	// Docker never hands Dozzle's or its proxy's address to anything else.
	_, ipRange, err := net.ParseCIDR(dozzleIPRange)
	if err != nil {
		t.Fatal(err)
	}
	_, sub, _ := net.ParseCIDR(dozzleSubnet)
	for _, a := range []string{dozzleAddr, dozzleProxyAddr, dozzleGateway} {
		if ipRange.Contains(net.ParseIP(a)) {
			t.Errorf("the ip_range %s takes %s, which Docker could then hand out", dozzleIPRange, a)
		}
	}
	if ones, _ := ipRange.Mask.Size(); !sub.Contains(ipRange.IP) || ones < 29 {
		t.Errorf("the ip_range %s isn't inside %s", dozzleIPRange, dozzleSubnet)
	}

	// Who it answers: Dozzle's address alone.
	if got := f["-allowfrom"]; len(got) != 1 || got[0] != dozzleAddr+"/32" {
		t.Fatalf("dozzle-socket-proxy: -allowfrom = %q, want %s/32 (Dozzle's fixed address, and nothing else)", got, dozzleAddr)
	}
	_, subnet, err := net.ParseCIDR(dozzleSubnet)
	if err != nil {
		t.Fatal(err)
	}
	_, from, err := net.ParseCIDR(f["-allowfrom"][0])
	if err != nil {
		t.Fatalf("-allowfrom %q is not a CIDR (a hostname is looked up on every request)", f["-allowfrom"][0])
	}
	for i := 0; i < 8; i++ {
		ip := net.IPv4(10, 42, 44, byte(i))
		if !subnet.Contains(ip) {
			t.Fatalf("%s isn't in %s", ip, dozzleSubnet)
		}
		if got, want := from.Contains(ip), ip.String() == dozzleAddr; got != want {
			t.Errorf("-allowfrom %v: %s allowed = %v, want %v (.1 is the gateway: the host itself)", from, ip, got, want)
		}
	}
	for _, ip := range []string{"127.0.0.1", "172.17.0.1", "10.42.43.2", "10.42.42.42", "10.42.44.11", "0.0.0.0"} {
		if from.Contains(net.ParseIP(ip)) {
			t.Errorf("-allowfrom %v reaches %s, past Dozzle's address", from, ip)
		}
	}
	if ip := net.ParseIP(dozzleProxyAddr); !subnet.Contains(ip) || dozzleProxyAddr == dozzleAddr || ip.Equal(net.IPv4(10, 42, 44, 1)) {
		t.Errorf("the proxy's address %s must be in %s, and be neither Dozzle's nor the gateway", dozzleProxyAddr, dozzleSubnet)
	}
}

// The stack's fixed subnets don't overlap each other or the pools Docker
// gives networks it makes itself (172.17.0.0/16 and up, 192.168.0.0/16), so
// none can take another's addresses on a fresh setup.
func TestTheSubnetsDontClash(t *testing.T) {
	b, err := os.ReadFile("docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var nets []*net.IPNet
	for _, m := range regexp.MustCompile(`(?m)^\s+- subnet: ([0-9.]+/[0-9]+)\s*$`).FindAllStringSubmatch(string(b), -1) {
		_, n, err := net.ParseCIDR(m[1])
		if err != nil {
			t.Fatal(err)
		}
		nets = append(nets, n)
	}
	if len(nets) < 3 {
		t.Fatalf("found %d IPv4 subnets, want dockerproxy's, dozzleproxy's and the VPN's", len(nets))
	}
	overlap := func(a, b *net.IPNet) bool { return a.Contains(b.IP) || b.Contains(a.IP) }
	_, docker1, _ := net.ParseCIDR("172.16.0.0/12")
	_, docker2, _ := net.ParseCIDR("192.168.0.0/16")
	for i, a := range nets {
		for _, b := range nets[i+1:] {
			if overlap(a, b) {
				t.Errorf("%s and %s overlap", a, b)
			}
		}
		if overlap(a, docker1) || overlap(a, docker2) {
			t.Errorf("%s is in Docker's own address pools", a)
		}
	}
}

// The monitoring project joins neither proxy network: its own proxy answers
// by path only.
func TestMonitoringJoinsNoProxyNetwork(t *testing.T) {
	b, err := os.ReadFile("monitoring/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"dockerproxy", "dozzleproxy"} {
		if strings.Contains(string(b), n) {
			t.Errorf("monitoring/compose.yaml mentions %s", n)
		}
	}
}

func TestMonitoringProxy(t *testing.T) {
	f := checkProxy(t, proxy{
		file: "monitoring/compose.yaml", name: "mon-socket-proxy", get: monitoringGET, extra: []string{"ports"},
		allow: []string{"/_ping", "/version", "/info", "/containers/json", "/v1.45/containers/json",
			"/containers/abc/stats", "/images/ghcr.io/bigboot/autokuma:latest/json",
			"/images/sha256:0123abcd/json", "/v1.45/images/localhost:5000/x@sha256:ab/json"},
		refuse: append([]string{"/containers/abc/json", "/v1.47/containers/abc/json", "/images/json"}, logsAndEvents...),
	})
	if got := f["-allowfrom"]; len(got) != 1 || got[0] != "0.0.0.0/0" {
		t.Errorf("mon-socket-proxy: -allowfrom = %v: every caller of a published port comes from the bridge gateway, so this is 0.0.0.0/0 and the path list is the control", got)
	}
	lines := service(t, "monitoring/compose.yaml", "mon-socket-proxy")
	if p := quoted(t, lines, "ports"); len(p) != 1 || p[0] != "127.0.0.1:2376:2375" {
		t.Errorf("mon-socket-proxy: ports %v: want only 127.0.0.1:2376:2375 (for the Beszel agent)", p)
	}
}

// Beszel's key is read from a file on the server, so the compose file in this
// repo is the live one byte for byte, with nothing held back.
func TestBeszelKeyIsAFile(t *testing.T) {
	lines := service(t, "monitoring/compose.yaml", "beszel-agent")
	inline := regexp.MustCompile(`^\s+(BESZEL_AGENT_)?KEY:`)
	for _, l := range lines {
		if inline.MatchString(l) {
			t.Errorf("beszel-agent: %q; use KEY_FILE", strings.TrimSpace(l))
		}
	}
	if !has(lines, `KEY_FILE: "/run/secrets/beszel/key"   # the hub's public key, copied from ../beszel-key`) {
		t.Error("beszel-agent: no KEY_FILE")
	}
	if !has(lines, "- /etc/aurorapro-monitoring/beszel:/run/secrets/beszel:ro") {
		t.Error("beszel-agent: the key's folder is not mounted")
	}
}

// No proxy that answers by API section (tecnativa's CONTAINERS=1 answers every
// read under /containers) is left in the stack files.
func TestNoSectionProxyLeft(t *testing.T) {
	for _, f := range []string{"docker-compose.yml", "monitoring/compose.yaml", "setup.sh", "stack"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "tecnativa/docker-socket-proxy") {
			t.Errorf("%s still uses tecnativa/docker-socket-proxy", f)
		}
	}
}
