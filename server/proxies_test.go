// Package server holds the live server's stack files. This test pins what the two
// Docker proxies in them may answer (Store step 2.0b): the path lists are the
// only thing standing between a host process and every container's settings.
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
	pingHEAD      = `(/v1\.[0-9]+)?/_ping`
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

// Never answered by either proxy: a container's files, logs, exec, attach or
// export, the image tarballs and history, the registry lookups, events, other
// API sections, and anything reached through a dot segment or a stray slash.
var neither = []string{
	"/containers/abc/archive", "/v1.47/containers/abc/archive",
	"/containers/abc/logs", "/containers/abc/export", "/containers/abc/attach",
	"/containers/abc/attach/ws", "/containers/abc/top", "/containers/abc/changes",
	"/exec/abc/json", "/exec/abc/start", "/images/x/get", "/images/get", "/images/x/history",
	"/distribution/x/json", "/events",
	"/containers/../containers/abc/archive", "/containers/./json",
	"/images/../containers/abc/json", "/images/x/../../containers/abc/json",
	"/images/x/./json", "/containers/abc/stats/../logs", "/containers/abc/stats/",
	"//containers/json", "/containers//stats",
	"/volumes", "/networks", "/secrets", "/configs", "/swarm", "/services", "/tasks",
	"/nodes", "/plugins", "/system/df", "/session", "/build",
}

func TestHomepageProxy(t *testing.T) {
	f := checkProxy(t, proxy{
		file: "docker-compose.yml", name: "socket-proxy", get: homepageGET, extra: []string{"networks"},
		allow: []string{"/_ping", "/version", "/containers/json", "/v1.47/containers/json",
			"/containers/abc123/json", "/containers/homepage/stats", "/v1.41/containers/sonarr/stats"},
		refuse: []string{"/info", "/images/x/json", "/containers/a/b/json"},
	})
	lines := service(t, "docker-compose.yml", "socket-proxy")
	if n := items(t, lines, "networks"); len(n) != 1 || n[0] != "dockerproxy" {
		t.Errorf("socket-proxy: networks %q: its only network must be dockerproxy, which only Homepage shares", n)
	}
	onlyHomepageJoins(t, "docker-compose.yml")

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

// onlyHomepageJoins fails if anything but Homepage, socket-proxy and the network's
// own definition mentions dockerproxy (a second network key naming
// mediastack_dockerproxy included), or if those two services carry a YAML anchor
// another service could reuse: socket-proxy hands container inspect, every
// container's environment, to any address on that network but the gateway.
func onlyHomepageJoins(t *testing.T, file string) {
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
		ours := section == "services" && (svc == "homepage" || svc == "socket-proxy")
		if ours && anchor.MatchString(code) {
			t.Errorf("%s: %q (in %s): no YAML anchors in Homepage or socket-proxy, which another service could reuse", file, strings.TrimSpace(l), svc)
		}
		if !strings.Contains(code, "dockerproxy") {
			continue
		}
		if ours || (section == "networks" && code == "  dockerproxy:") {
			continue
		}
		t.Errorf("%s: %q (in %s %s): only Homepage and socket-proxy may join dockerproxy", file, strings.TrimSpace(l), section, svc)
	}
}

func TestMonitoringProxy(t *testing.T) {
	f := checkProxy(t, proxy{
		file: "monitoring/compose.yaml", name: "mon-socket-proxy", get: monitoringGET, extra: []string{"ports"},
		allow: []string{"/_ping", "/version", "/info", "/containers/json", "/v1.45/containers/json",
			"/containers/abc/stats", "/images/ghcr.io/bigboot/autokuma:latest/json",
			"/images/sha256:0123abcd/json", "/v1.45/images/localhost:5000/x@sha256:ab/json"},
		refuse: []string{"/containers/abc/json", "/v1.47/containers/abc/json", "/images/json"},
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
