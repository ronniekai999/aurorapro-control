package catalog

import (
	"slices"
	"strings"
	"testing"
)

func TestEveryAppPassesItsCheck(t *testing.T) {
	if len(Apps) == 0 {
		t.Fatal("empty catalog")
	}
	seenID, seenPort := map[string]bool{}, map[int]bool{}
	for _, a := range Apps {
		if err := a.Check(); err != nil {
			t.Error(err)
		}
		if seenID[a.ID] || seenPort[a.HostPort] {
			t.Errorf("%s: its ID or host port is another app's", a.ID)
		}
		seenID[a.ID], seenPort[a.HostPort] = true, true
		if err := a.Defaults().Validate(); err != nil {
			t.Errorf("%s: its defaults don't validate: %v", a.ID, err)
		}
	}
}

// Ports the stack already uses on the host must never be a Store app's.
func TestNoAppTakesAStackPort(t *testing.T) {
	taken := []int{80, 443, 2376, 3000, 3010, 5055, 7878, 7879, 8080, 8096, 8484, 8989, 8990, 9696, 32400, 51820, 51821}
	for _, a := range Apps {
		for _, p := range taken {
			if a.HostPort == p {
				t.Errorf("%s uses port %d, which the stack has", a.ID, p)
			}
		}
	}
}

// madeOK is a first login's check that passes Check.
var madeOK = []string{"/usr/bin/true"}

func TestCheckRefusesBadEntries(t *testing.T) {
	good := bazarr
	cases := map[string]func(a *App){
		"id with a slash":        func(a *App) { a.ID = "../x" },
		"reserved id":            func(a *App) { a.ID = "auth" },
		"a name the server runs": func(a *App) { a.ID = "seerr" },
		"name with a quote":      func(a *App) { a.Name = `Ba"zarr` },
		"image with a space":     func(a *App) { a.Image = "lscr.io/x latest" },
		"image with $":           func(a *App) { a.Image = "lscr.io/${X}" },
		"low host port":          func(a *App) { a.HostPort = 80 },
		"unknown group":          func(a *App) { a.Group = "Tools" },
		"unknown volume kind":    func(a *App) { a.Volumes = []Volume{{Kind: "host", Target: "/x"}} },
		"relative target":        func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "data"}} },
		"root target":            func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "/"}} },
		"target twice":           func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "/d"}, {Kind: "media", Target: "/d"}} },
		"env value with $":       func(a *App) { a.Env = []EnvVar{{Name: "X", Value: "${SECRET}"}} },
		"env name lowercase":     func(a *App) { a.Env = []EnvVar{{Name: "x", Value: "1"}} },
		"env PUID twice":         func(a *App) { a.Env = []EnvVar{{Name: "PUID", Value: "0"}} },
		"health path relative":   func(a *App) { a.Health.Path = "ping" },
		"health path dots":       func(a *App) { a.Health.Path = "/a/../b" },
		"widget off-network":     func(a *App) { a.StackNetwork = false },
		"key file escapes": func(a *App) {
			a.Widget = &Widget{Type: "x", Key: &KeySource{File: "../../etc/shadow", Section: "a", Field: "b"}}
		},
		"key file absolute": func(a *App) {
			a.Widget = &Widget{Type: "x", Key: &KeySource{File: "/etc/shadow", Section: "a", Field: "b"}}
		},
		"unknown login":     func(a *App) { a.Login = "maybe" },
		"note on two lines": func(a *App) { a.Notes = []string{"a\nb"} },
		"a widget with two key sources": func(a *App) {
			a.Widget = &Widget{Type: "x", Key: bazarr.Widget.Key, Typed: &TypedKey{Where: "here", Check: "/api"}}
		},
		"a widget with no key source": func(a *App) { a.Widget = &Widget{Type: "x"} },
		"a typed key that says nothing": func(a *App) {
			a.Widget = &Widget{Type: "x", Typed: &TypedKey{Check: "/api"}}
		},
		"a typed key's check with dots": func(a *App) {
			a.Widget = &Widget{Type: "x", Typed: &TypedKey{Where: "here", Check: "/api/../x"}}
		},
		"a widget version that isn't a number": func(a *App) {
			a.Widget = &Widget{Type: "x", Version: "two", Key: bazarr.Widget.Key}
		},
		"env TZ twice":              func(a *App) { a.Env = []EnvVar{{Name: "TZ", Value: "UTC"}} },
		"the tile key's variable":   func(a *App) { a.Env = []EnvVar{{Name: TileKeyVar, Value: "x"}} },
		"an address variable twice": func(a *App) { a.Env = []EnvVar{{Name: "APP_URL", Value: "x"}}; a.AddressVar = "APP_URL" },
		"a key variable lowercase":  func(a *App) { a.KeyVar = "app_key" },
		"a schedule with a bad cron": func(a *App) {
			a.Schedule = &Schedule{Var: "S", Cron: "30 4 * *", Zone: "UTC", ZoneVar: "Z", Says: "daily"}
		},
		"a schedule with a $ in its cron": func(a *App) {
			a.Schedule = &Schedule{Var: "S", Cron: "30 4 * * $X", Zone: "UTC", ZoneVar: "Z", Says: "daily"}
		},
		"a schedule in no zone": func(a *App) {
			a.Schedule = &Schedule{Var: "S", Cron: "30 4 * * *", Zone: "Nowhere/Special", ZoneVar: "Z", Says: "daily"}
		},
		"a schedule's zone is the machine's": func(a *App) {
			a.Schedule = &Schedule{Var: "S", Cron: "30 4 * * *", Zone: "Local", ZoneVar: "Z", Says: "daily"}
		},
		"a schedule whose variables clash": func(a *App) {
			a.Schedule = &Schedule{Var: "S", Cron: "30 4 * * *", Zone: "UTC", ZoneVar: "S", Says: "daily"}
		},
		"a first login with a path that escapes": func(a *App) {
			a.FirstLogin = &FirstLogin{PasswordVar: "P", User: "admin@example.org", Database: "../db.sqlite", Made: madeOK}
		},
		"a first login with a user that has a space": func(a *App) {
			a.FirstLogin = &FirstLogin{PasswordVar: "P", User: "the admin", Database: "db.sqlite", Made: madeOK}
		},
		"a first login without a settings folder": func(a *App) {
			a.Volumes = []Volume{{Kind: "data", Target: "/data"}}
			a.FirstLogin = &FirstLogin{PasswordVar: "P", User: "admin@example.org", Database: "db.sqlite", Made: madeOK}
		},
		"a network reason without the network": func(a *App) { a.Widget = nil; a.StackNetwork = false; a.StackNetworkFor = "why" },
	}
	for name, breakIt := range cases {
		a := good
		a.Volumes = append([]Volume(nil), good.Volumes...)
		breakIt(&a)
		if err := a.Check(); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

// A generated key or a typed password reaches its container as a file,
// through LinuxServer's FILE__ variables: so a LinuxServer image only, FILE__
// names no other variable takes, and no volume over the folder they're
// mounted in.
func TestCheckKeepsTheSecretFilesWayIn(t *testing.T) {
	good := bazarr
	good.KeyVar = "APP_KEY"
	good.FirstLogin = &FirstLogin{PasswordVar: "ADMIN_PASSWORD", User: "admin@example.org", Database: "db.sqlite", Made: madeOK}
	if err := good.Check(); err != nil {
		t.Fatalf("the entry to break: %v", err)
	}
	cases := map[string]struct {
		breakIt func(a *App)
		says    string
	}{
		"a key on an image that isn't LinuxServer's":      {func(a *App) { a.FirstLogin = nil; a.LinuxServer = false }, "a LinuxServer image only"},
		"a password on an image that isn't LinuxServer's": {func(a *App) { a.KeyVar = ""; a.LinuxServer = false }, "a LinuxServer image only"},
		"the key's file variable taken":                   {func(a *App) { a.Env = append(a.Env, EnvVar{Name: "FILE__APP_KEY", Value: "/x"}) }, "env FILE__APP_KEY set twice"},
		"the password's file variable taken":              {func(a *App) { a.Env = append(a.Env, EnvVar{Name: "FILE__ADMIN_PASSWORD", Value: "/x"}) }, "env FILE__ADMIN_PASSWORD set twice"},
		"a volume over the secrets' folder":               {func(a *App) { a.Volumes = append(a.Volumes, Volume{Kind: "data", Target: "/run/store-secrets"}) }, "where the Store mounts its secret files"},
		"a volume in the secrets' folder": {func(a *App) {
			a.Volumes = append(a.Volumes, Volume{Kind: "data", Target: "/run/store-secrets/app_key"})
		}, "where the Store mounts its secret files"},
	}
	for name, c := range cases {
		a := good
		a.Volumes = append([]Volume(nil), good.Volumes...)
		a.Env = append([]EnvVar(nil), good.Env...)
		c.breakIt(&a)
		if err := a.Check(); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.says)
		}
	}
}

// A first login the app makes from its settings needs a check, run in its
// container, that it made it; a users-file login (the engine's own file)
// takes none.
func TestCheckWantsAFirstLoginsMadeCheck(t *testing.T) {
	withPassword := bazarr
	withPassword.FirstLogin = &FirstLogin{PasswordVar: "ADMIN_PASSWORD", User: "admin@example.org", Database: "db.sqlite", Made: madeOK}
	usersFile := bazarr
	usersFile.LinuxServer = false
	usersFile.FirstLogin = &FirstLogin{Users: true, User: "admin", Database: "users.yml"}
	for _, a := range []App{withPassword, usersFile} {
		if err := a.Check(); err != nil {
			t.Fatalf("the entries to break: %v", err)
		}
	}
	cases := map[string]struct {
		base App
		made []string
		says string
	}{
		"no check":                  {withPassword, nil, "needs a check the app has made it"},
		"a program by name":         {withPassword, []string{"php", "artisan"}, "a program's absolute path"},
		"a shell character":         {withPassword, []string{"/bin/sh", "-c", "true;rm"}, "isn't plain text"},
		"an empty argument":         {withPassword, []string{"/usr/bin/true", ""}, "isn't plain text"},
		"a users file with a check": {usersFile, madeOK, "takes no check"},
	}
	for name, c := range cases {
		a := c.base
		fl := *c.base.FirstLogin
		fl.Made = c.made
		a.FirstLogin = &fl
		if err := a.Check(); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.says)
		}
	}
}

func TestSettingsValidate(t *testing.T) {
	ok := []Settings{
		{Subdomain: "bazarr", Group: "Find and add"},
		{Subdomain: "subs-2", Group: "Download"},
		{Subdomain: "a", Group: "Run the server"},
	}
	for _, s := range ok {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
	bad := []Settings{
		{Subdomain: "", Group: "Download"},
		{Subdomain: "Subs", Group: "Download"},
		{Subdomain: "subs.evil", Group: "Download"},
		{Subdomain: "-subs", Group: "Download"},
		{Subdomain: "subs-", Group: "Download"},
		{Subdomain: strings.Repeat("a", 33), Group: "Download"},
		{Subdomain: "dash", Group: "Download"},
		{Subdomain: "store", Group: "Download"},
		{Subdomain: "subs", Group: ""},
		{Subdomain: "subs", Group: "Tools"},
		{Subdomain: "subs\n", Group: "Download"},
	}
	for _, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("%+v passed", s)
		}
	}
}

func TestGet(t *testing.T) {
	if _, ok := Get("bazarr"); !ok {
		t.Fatal("no bazarr")
	}
	if _, ok := Get("Bazarr"); ok {
		t.Fatal("IDs are exact")
	}
	if ids := IDs(); len(ids) != len(Apps) {
		t.Fatal(ids)
	}
}

func TestSpeedtestTrackersEntry(t *testing.T) {
	a, ok := Get("speedtest-tracker")
	if !ok {
		t.Fatal("no speedtest-tracker")
	}
	// The decisions (Nov 28 and 29): LinuxServer's image, behind Tinyauth
	// with its own login, on the stack's network only for its tile, a test
	// once a day at 4:30 AM Indianapolis time, its app key generated, its
	// first admin's password typed at install, its tile key typed too.
	switch {
	case a.Image != "lscr.io/linuxserver/speedtest-tracker:latest", a.Login != "own", !a.StackNetwork, a.StackNetworkFor == "":
		t.Errorf("image, login or network: %+v", a)
	case a.Schedule == nil || a.Schedule.Cron != "30 4 * * *" || a.Schedule.Zone != "America/Indiana/Indianapolis" || a.Schedule.ZoneVar != "DISPLAY_TIMEZONE":
		t.Errorf("schedule: %+v", a.Schedule)
	case a.KeyVar != "APP_KEY", a.AddressVar != "APP_URL":
		t.Errorf("key or address: %q %q", a.KeyVar, a.AddressVar)
	case a.FirstLogin == nil || a.FirstLogin.PasswordVar != "ADMIN_PASSWORD" || a.FirstLogin.User != "admin@example.com":
		t.Errorf("first login: %+v", a.FirstLogin)
	// Its admin is made once Laravel has no migration still to run: with
	// --pending=1 (a bare --pending exits 0 either way), in the container's
	// environment (with-contenv), as its user abc, never root.
	case !slices.Equal(a.FirstLogin.Made, []string{"/usr/bin/with-contenv", "s6-setuidgid", "abc", "php", "/app/www/artisan", "migrate:status", "--pending=1", "--no-ansi"}):
		t.Errorf("first login's check: %q", a.FirstLogin.Made)
	case a.Widget == nil || a.Widget.Type != "speedtest" || a.Widget.Version != "2" || a.Widget.Typed == nil || a.Widget.Key != nil:
		t.Errorf("widget: %+v", a.Widget)
	case !a.Health.Public || a.Health.Path != "/api/healthcheck":
		t.Errorf("health: %+v", a.Health)
	}
	env := map[string]string{}
	for _, e := range a.Env {
		env[e.Name] = e.Value
	}
	// The nearest server (no SPEEDTEST_SERVERS), results kept forever, the
	// first admin's name and login as decided; no secret is a literal.
	if _, ok := env["SPEEDTEST_SERVERS"]; ok || env["PRUNE_RESULTS_OLDER_THAN"] != "0" || env["DB_CONNECTION"] != "sqlite" ||
		env["ADMIN_NAME"] != "Admin" || env["ADMIN_EMAIL"] != a.FirstLogin.User {
		t.Errorf("env: %v", env)
	}
	for _, secret := range []string{"APP_KEY", "ADMIN_PASSWORD", TileKeyVar} {
		if _, ok := env[secret]; ok {
			t.Errorf("%s is a literal", secret)
		}
	}
}

func TestValidTileKey(t *testing.T) {
	for _, k := range []string{"1|abcdefghijklmnopqrstuvwxyz0123456789ABCD", strings.Repeat("a", 16), "tok_abc.DEF~ghi+/=xyz-1234"} {
		if !ValidTileKey(k) {
			t.Errorf("%q refused", k)
		}
	}
	for _, k := range []string{"", "short", strings.Repeat("a", 257), "has space in it 1234", "has$dollar0123456789", "quote\"0123456789abc", "line\nbreak0123456789", "hash#0123456789abcdef", "back\\slash0123456789"} {
		if ValidTileKey(k) {
			t.Errorf("%q taken", k)
		}
	}
}

func TestCheckAdminPassword(t *testing.T) {
	for _, p := range []string{strings.Repeat("a", 12), strings.Repeat("ü", 12), strings.Repeat("x", 128), `has "quotes" and $dollar \back`, "'starts with a quote", "ends with a quote'", " spaces at both ends "} {
		if err := CheckAdminPassword(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for p, says := range map[string]string{
		strings.Repeat("a", 11):       "at least 12",
		strings.Repeat("x", 129):      "at most 128",
		"tab\there-and-long":          "control",
		"line\nbreak-and-long":        "control",
		"nul\x00byte-and-long":        "control",
		"del\x7fchar-and-long":        "control",
		"\"wrapped in quotes\"":       "same quote mark",
		"'wrapped in quotes'":         "same quote mark",
		"not\xffutf8-and-long-enough": "UTF-8",
	} {
		err := CheckAdminPassword(p)
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: %v", p, err)
		}
		if err != nil && strings.Contains(err.Error(), p) {
			t.Errorf("%q: the refusal quotes it", p)
		}
	}
}
