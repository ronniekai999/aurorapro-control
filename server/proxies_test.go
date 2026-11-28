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

const proxyImage = "wollomatic/socket-proxy:1.13.1"

// service returns the lines of one service's block in a compose file.
func service(t *testing.T, file, name string) []string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case line == "  "+name+":":
			in = true
			continue
		case in && strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "   ") && strings.TrimSpace(line) != "" && !strings.HasPrefix(strings.TrimSpace(line), "#"):
			in = false // the next service
		case in && line != "" && !strings.HasPrefix(line, " "):
			in = false // the next top-level key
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

// flags returns the proxy's command-line flags, unquoted as compose reads them.
func flags(t *testing.T, lines []string) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, `- "-`) || !strings.HasSuffix(l, `"`) {
			continue
		}
		v := strings.ReplaceAll(l[3:len(l)-1], `\\`, `\`)
		k, val, ok := strings.Cut(v, "=")
		if !ok {
			t.Fatalf("flag without a value: %s", l)
		}
		got[k] = append(got[k], val)
	}
	return got
}

func has(lines []string, want string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) == want {
			return true
		}
	}
	return false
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

func checkProxy(t *testing.T, file, name string, allow, refuse []string) map[string][]string {
	t.Helper()
	lines := service(t, file, name)
	for _, want := range []string{
		"image: " + proxyImage,
		"read_only: true",
		"cap_drop: [ALL]",
		`security_opt: ["no-new-privileges:true"]`,
		"- /var/run/docker.sock:/var/run/docker.sock:ro",
	} {
		if !has(lines, want) {
			t.Errorf("%s %s: missing %q", file, name, want)
		}
	}
	f := flags(t, lines)
	for k := range f {
		switch k {
		case "-listenip", "-allowfrom", "-allowGET", "-allowHEAD":
		default:
			t.Errorf("%s %s: unexpected flag %s (only GET and HEAD, never another method)", file, name, k)
		}
	}
	if got := f["-listenip"]; len(got) != 1 || got[0] != "0.0.0.0" {
		t.Errorf("%s %s: -listenip = %v, want 0.0.0.0 (the default listens inside the container only)", file, name, got)
	}
	if len(f["-allowGET"]) != 1 || len(f["-allowHEAD"]) != 1 {
		t.Fatalf("%s %s: want one -allowGET and one -allowHEAD, got %v", file, name, f)
	}
	get := anchored(t, f["-allowGET"][0])
	for _, p := range allow {
		if !get.MatchString(p) {
			t.Errorf("%s %s: GET %s refused, but its callers need it", file, name, p)
		}
	}
	for _, p := range refuse {
		if get.MatchString(p) {
			t.Errorf("%s %s: GET %s allowed", file, name, p)
		}
	}
	head := anchored(t, f["-allowHEAD"][0])
	for _, p := range []string{"/_ping", "/v1.47/_ping"} {
		if !head.MatchString(p) {
			t.Errorf("%s %s: HEAD %s refused", file, name, p)
		}
	}
	for _, p := range []string{"/containers/json", "/containers/abc/archive", "/version"} {
		if head.MatchString(p) {
			t.Errorf("%s %s: HEAD %s allowed", file, name, p)
		}
	}
	return f
}

// Never answered by either proxy: a container's files, logs, exec or export,
// the image tarballs, events, and anything reached through a dot segment.
var neither = []string{
	"/containers/abc/archive", "/v1.47/containers/abc/archive",
	"/containers/abc/logs", "/containers/abc/export", "/containers/abc/attach",
	"/containers/abc/top", "/containers/abc/changes",
	"/exec/abc/json", "/images/x/get", "/images/get", "/events",
	"/containers/../containers/abc/archive", "/containers/./json",
	"/images/../containers/abc/json", "/images/x/../../containers/abc/json",
	"/images/x/./json", "/containers/abc/stats/../logs",
	"/volumes", "/networks", "/secrets", "/configs", "/swarm", "/plugins", "/system/df",
}

func TestHomepageProxy(t *testing.T) {
	f := checkProxy(t, "docker-compose.yml", "socket-proxy",
		[]string{"/_ping", "/version", "/containers/json", "/v1.47/containers/json",
			"/containers/abc123/json", "/containers/homepage/stats", "/v1.41/containers/sonarr/stats"},
		append([]string{"/info", "/images/x/json", "/containers/a/b/json"}, neither...))

	// Homepage's side of the dockerproxy network, never its gateway (the host).
	_, subnet, _ := net.ParseCIDR("10.42.43.0/29")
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
	if in("127.0.0.1") || in("172.17.0.1") || in("10.42.43.8") {
		t.Errorf("-allowfrom %v reaches past the dockerproxy network", from)
	}
	if !subnet.Contains(net.ParseIP("10.42.43.7")) {
		t.Fatal("unreachable")
	}
}

func TestMonitoringProxy(t *testing.T) {
	checkProxy(t, "monitoring/compose.yaml", "mon-socket-proxy",
		[]string{"/_ping", "/version", "/info", "/containers/json", "/v1.45/containers/json",
			"/containers/abc/stats", "/images/ghcr.io/bigboot/autokuma:latest/json",
			"/images/sha256:0123abcd/json", "/v1.45/images/localhost:5000/x@sha256:ab/json"},
		append([]string{"/containers/abc/json", "/v1.47/containers/abc/json", "/images/json"}, neither...))

	lines := service(t, "monitoring/compose.yaml", "mon-socket-proxy")
	if !has(lines, `- "127.0.0.1:2376:2375"   # for the Beszel agent, which runs on the host network`) {
		t.Error("mon-socket-proxy: its port must stay on 127.0.0.1 only")
	}
}

// Beszel's key is read from a file on the server, so the compose file in this
// repo is the live one byte for byte, with nothing held back.
func TestBeszelKeyIsAFile(t *testing.T) {
	lines := service(t, "monitoring/compose.yaml", "beszel-agent")
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "KEY:") {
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
