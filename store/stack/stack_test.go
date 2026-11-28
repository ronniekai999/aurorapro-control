package stack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return dir
}

const good = `# Written by setup.sh
COMPOSE_PROFILES=proxy,plex
PUID=999
PGID=986
STACK_TZ=America/Indiana/Indianapolis
APPDATA=/srv/appdata
DATA_ROOT=/data
DOMAIN=aurorapro.app
EMBY_HOST=emby.aurorapro.app
DASH_HOST="dash.aurorapro.app"
DASH_PASS_HASH='$2a$14$notarealhashnotarealhashnotarealhashnotarealhashnot'
SONARR_API_KEY=notarealkey
VPN_HOST=vpn.aurorapro.app
`

func TestLoadReadsOnlyItsKeys(t *testing.T) {
	s, err := Load(write(t, good))
	if err != nil {
		t.Fatal(err)
	}
	if s.Domain != "aurorapro.app" || s.AppData != "/srv/appdata" || s.DataRoot != "/data" || s.PUID != "999" || s.PGID != "986" || s.TZ != "America/Indiana/Indianapolis" {
		t.Fatalf("%+v", s)
	}
	if strings.Join(s.Hosts, " ") != "emby.aurorapro.app dash.aurorapro.app vpn.aurorapro.app" {
		t.Fatalf("hosts %v", s.Hosts)
	}
	// Nothing else from the file is kept anywhere in the result.
	if strings.Contains(strings.Join([]string{s.Dir, s.AppData, s.DataRoot, s.Domain, s.PUID, s.PGID, s.TZ, strings.Join(s.Hosts, "")}, " "), "notareal") {
		t.Fatal("a secret leaked into the stack's values")
	}
}

func TestLoadDefaultsAndFirstWins(t *testing.T) {
	s, err := Load(write(t, "PUID=1\nPGID=2\nSTACK_TZ=UTC\nDOMAIN=example.org\nDOMAIN=other.org\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Domain != "example.org" || s.AppData != "/srv/appdata" || s.DataRoot != "/data" {
		t.Fatalf("%+v", s)
	}
}

func TestLoadRefusesValuesThatCouldBreakAFile(t *testing.T) {
	base := "PUID=1\nPGID=2\nSTACK_TZ=UTC\nDOMAIN=example.org\n"
	for name, extra := range map[string]string{
		"relative appdata":  "APPDATA=srv/appdata\n",
		"appdata with $":    "APPDATA=/srv/${X}\n",
		"appdata root":      "APPDATA=/\n",
		"appdata with dots": "APPDATA=/srv/../etc\n",
		"bad domain":        "DOMAIN=exa mple.org\n",
		"domain with brace": "DOMAIN={$X}\n",
		"puid not a number": "PUID=media\n",
		"tz with quote":     "STACK_TZ=UTC\"\n",
		"bad host":          "EMBY_HOST=emby..example.org\n",
	} {
		body := extra + base // the bad line comes first, so it wins
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("a missing .env passed")
	}
}
