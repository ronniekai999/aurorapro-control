package render

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

var update = flag.Bool("update", false, "rewrite the golden files")

var st = stack.Stack{Dir: "/opt/mediastack", AppData: "/srv/appdata", DataRoot: "/data",
	Domain: "aurorapro.app", PUID: "999", PGID: "986", TZ: "America/Indiana/Indianapolis"}

func golden(t *testing.T, name, got string) {
	t.Helper()
	file := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run go test ./store/render -update to write it)", err)
	}
	if string(want) != got {
		t.Fatalf("%s differs:\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

func bazarr(t *testing.T) catalog.App {
	a, ok := catalog.Get("bazarr")
	if !ok {
		t.Fatal("no bazarr")
	}
	return a
}

func TestBazarrFiles(t *testing.T) {
	a := bazarr(t)
	golden(t, "bazarr.compose.yaml", Compose(a, a.Defaults(), st, false))
	golden(t, "bazarr.tile.compose.yaml", Compose(a, a.Defaults(), st, true))
	golden(t, "bazarr.caddy", Caddy(a, a.Defaults()))
}

func TestSettingsReachTheFiles(t *testing.T) {
	a := bazarr(t)
	s := catalog.Settings{Subdomain: "subs", Group: "Download", Kuma: false}
	c := Compose(a, s, st, true)
	for _, want := range []string{`homepage.group: "Download"`, `homepage.href: "https://subs.aurorapro.app"`} {
		if !strings.Contains(c, want) {
			t.Errorf("compose lacks %s", want)
		}
	}
	if strings.Contains(c, "kuma.") {
		t.Error("a Kuma check without the setting")
	}
	if r := Caddy(a, s); !strings.HasPrefix(strings.SplitN(r, "\n", 2)[1], "subs.{$DOMAIN} {") {
		t.Errorf("route: %s", r)
	}
}

func TestEveryStoreRouteIsBehindTinyauth(t *testing.T) {
	for _, a := range catalog.Apps {
		r := Caddy(a, a.Defaults())
		if strings.Count(r, "forward_auth "+TinyauthAddr) != 1 {
			t.Errorf("%s: no Tinyauth:\n%s", a.ID, r)
		}
		// Every reverse_proxy outside the Tinyauth handle is the public health path's.
		if a.Health.Public && strings.Count(r, "reverse_proxy") != 2 {
			t.Errorf("%s: unexpected routes:\n%s", a.ID, r)
		}
		c := Compose(a, a.Defaults(), st, true)
		if strings.Contains(c, "docker.sock") {
			t.Errorf("%s: the Docker socket is mounted", a.ID)
		}
		if !strings.Contains(c, `"127.0.0.1:`) || strings.Contains(c, `"0.0.0.0:`) {
			t.Errorf("%s: its port isn't on 127.0.0.1 only", a.ID)
		}
	}
}

func TestQuoting(t *testing.T) {
	if got := q(`a"b\c` + "\n"); got != `"a\"b\\c\n"` {
		t.Fatal(got)
	}
}
