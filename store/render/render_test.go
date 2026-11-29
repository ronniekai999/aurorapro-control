package render

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func speedtest(t *testing.T) catalog.App {
	a, ok := catalog.Get("speedtest-tracker")
	if !ok {
		t.Fatal("no speedtest-tracker")
	}
	return a
}

func TestSpeedtestTrackerFiles(t *testing.T) {
	a := speedtest(t)
	golden(t, "speedtest-tracker.compose.yaml", Compose(a, a.Defaults(), st, false))
	golden(t, "speedtest-tracker.first.compose.yaml", ComposeParts(a, a.Defaults(), st, Parts{First: true}))
	golden(t, "speedtest-tracker.tile.compose.yaml", Compose(a, a.Defaults(), st, true))
	golden(t, "speedtest-tracker.caddy", Caddy(a, a.Defaults()))
}

// The app's generated key and its first admin's password reach its
// container through LinuxServer's FILE__ variables: a path in its settings,
// and the file mounted read-only from the app's own secrets folder. The
// password's only for its first start (Parts.First). Only the tile's key is
// a variable compose fills in from the .env (for the widget's label).
func TestSecretsReachTheContainerAsFilesNeverValues(t *testing.T) {
	a := speedtest(t)
	first := ComposeParts(a, a.Defaults(), st, Parts{First: true})
	for _, want := range []string{`FILE__APP_KEY: "/run/store-secrets/app_key"`, `FILE__ADMIN_PASSWORD: "/run/store-secrets/admin_password"`,
		"      - type: bind\n        source: \"/opt/mediastack/apps/speedtest-tracker/secrets/app_key\"\n        target: \"/run/store-secrets/app_key\"\n        read_only: true\n        bind:\n          create_host_path: false\n",
		"      - type: bind\n        source: \"/opt/mediastack/apps/speedtest-tracker/secrets/admin_password\"\n        target: \"/run/store-secrets/admin_password\"\n        read_only: true\n        bind:\n          create_host_path: false\n"} {
		if !strings.Contains(first, want) {
			t.Errorf("the first start's compose lacks %s", want)
		}
	}
	later := ComposeParts(a, a.Defaults(), st, Parts{Tile: true})
	if strings.Contains(later, "admin_password") || strings.Contains(later, "ADMIN_PASSWORD") || !strings.Contains(later, `FILE__APP_KEY: "/run/store-secrets/app_key"`) {
		t.Errorf("after its first start:\n%s", later)
	}
	for _, c := range []string{first, later} {
		if n := strings.Count(c, "${"); n != strings.Count(c, "${STORE_TILE_KEY}") {
			t.Errorf("a variable other than the tile's key:\n%s", c)
		}
		if strings.Contains(c, "APP_KEY: ") && !strings.Contains(c, "FILE__APP_KEY: ") {
			t.Errorf("APP_KEY as a value:\n%s", c)
		}
	}
	if b := Compose(bazarr(t), bazarr(t).Defaults(), st, true); strings.Contains(b, "FILE__") || strings.Contains(b, "store-secrets") {
		t.Errorf("Bazarr has secret files:\n%s", b)
	}
}

func TestTheAddressGoesToItsVariable(t *testing.T) {
	a := speedtest(t)
	c := Compose(a, catalog.Settings{Subdomain: "speed", Group: "Run the server"}, st, false)
	if !strings.Contains(c, `APP_URL: "https://speed.aurorapro.app"`) {
		t.Fatalf("compose:\n%s", c)
	}
}

// Decision 3 (Nov 29): one test a day at 4:30 AM Indianapolis time, written
// for the zone the app reads its cron in.
func TestTheScheduleRunsAtFourThirtyInIndianapolis(t *testing.T) {
	a := speedtest(t)
	for name, c := range map[string]struct{ stackTZ, tz, zone string }{
		// The stack's own zone, or one whose clock is the same all year:
		// the cron as it is, the stack's zone for both.
		"the stack's default": {"America/Indiana/Indianapolis", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"New York":            {"America/New_York", "America/New_York", "America/New_York"},
		"Detroit":             {"America/Detroit", "America/Detroit", "America/Detroit"},
		// Another clock: the schedule's zone for both, so 4:30 is
		// Indianapolis's.
		"Chicago":         {"America/Chicago", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"UTC":             {"UTC", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"EST, no summer":  {"EST", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"Panama":          {"America/Panama", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"Toronto":         {"America/Toronto", "America/Toronto", "America/Toronto"},
		"London":          {"Europe/London", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
		"not a zone name": {"Nowhere/Special", "America/Indiana/Indianapolis", "America/Indiana/Indianapolis"},
	} {
		t.Run(name, func(t *testing.T) {
			s := st
			s.TZ = c.stackTZ
			tz, zone := ScheduleZone(a, s)
			if tz != c.tz || zone != c.zone {
				t.Fatalf("TZ %s, schedule zone %s; want %s, %s", tz, zone, c.tz, c.zone)
			}
			comp := Compose(a, a.Defaults(), s, false)
			for _, want := range []string{`TZ: "` + c.tz + `"`, `DISPLAY_TIMEZONE: "` + c.zone + `"`, `SPEEDTEST_SCHEDULE: "30 4 * * *"`} {
				if !strings.Contains(comp, want) {
					t.Errorf("compose lacks %s", want)
				}
			}
			// Whatever was chosen, 4:30 in the schedule's zone is 4:30 in
			// Indianapolis, every day of the year.
			loc, _ := time.LoadLocation(zone)
			indy, _ := time.LoadLocation("America/Indiana/Indianapolis")
			for d := 0; d < 366; d++ {
				day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d)
				at := time.Date(day.Year(), day.Month(), day.Day(), 4, 30, 0, 0, loc)
				if h, m, _ := at.In(indy).Clock(); h != 4 || m != 30 {
					t.Fatalf("on %s, 4:30 there is %02d:%02d in Indianapolis", day.Format("2 Jan"), h, m)
				}
			}
		})
	}
	// An app without a schedule keeps the stack's zone, whatever it is.
	s := st
	s.TZ = "Europe/London"
	if tz, zone := ScheduleZone(bazarr(t), s); tz != "Europe/London" || zone != "Europe/London" {
		t.Fatalf("bazarr: %s %s", tz, zone)
	}
}

func TestSameClock(t *testing.T) {
	for _, c := range []struct {
		x, y string
		same bool
	}{
		{"America/Indiana/Indianapolis", "America/Indiana/Indianapolis", true},
		{"America/Indiana/Indianapolis", "America/New_York", true},
		{"America/Indiana/Indianapolis", "US/Eastern", true},
		{"America/Indiana/Indianapolis", "America/Chicago", false},
		{"America/Indiana/Indianapolis", "EST", false},
		{"America/Indiana/Indianapolis", "UTC", false},
		{"America/Indiana/Indianapolis", "America/Havana", false}, // the same offsets, other days
		{"America/Indiana/Indianapolis", "", false},
		{"America/Indiana/Indianapolis", "Local", false},
		{"", "", false},
	} {
		if got := SameClock(c.x, c.y); got != c.same {
			t.Errorf("SameClock(%q, %q) = %v", c.x, c.y, got)
		}
	}
}
