package catalog

import (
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

func TestCheckRefusesBadEntries(t *testing.T) {
	good := bazarr
	cases := map[string]func(a *App){
		"id with a slash":      func(a *App) { a.ID = "../x" },
		"reserved id":          func(a *App) { a.ID = "auth" },
		"name with a quote":    func(a *App) { a.Name = `Ba"zarr` },
		"image with a space":   func(a *App) { a.Image = "lscr.io/x latest" },
		"image with $":         func(a *App) { a.Image = "lscr.io/${X}" },
		"low host port":        func(a *App) { a.HostPort = 80 },
		"unknown group":        func(a *App) { a.Group = "Tools" },
		"unknown volume kind":  func(a *App) { a.Volumes = []Volume{{Kind: "host", Target: "/x"}} },
		"relative target":      func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "data"}} },
		"root target":          func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "/"}} },
		"target twice":         func(a *App) { a.Volumes = []Volume{{Kind: "data", Target: "/d"}, {Kind: "media", Target: "/d"}} },
		"env value with $":     func(a *App) { a.Env = []EnvVar{{Name: "X", Value: "${SECRET}"}} },
		"env name lowercase":   func(a *App) { a.Env = []EnvVar{{Name: "x", Value: "1"}} },
		"env PUID twice":       func(a *App) { a.Env = []EnvVar{{Name: "PUID", Value: "0"}} },
		"health path relative": func(a *App) { a.Health.Path = "ping" },
		"health path dots":     func(a *App) { a.Health.Path = "/a/../b" },
		"widget off-network":   func(a *App) { a.StackNetwork = false },
		"key file escapes": func(a *App) {
			a.Widget = &Widget{Type: "x", Key: &KeySource{File: "../../etc/shadow", Section: "a", Field: "b"}}
		},
		"key file absolute": func(a *App) {
			a.Widget = &Widget{Type: "x", Key: &KeySource{File: "/etc/shadow", Section: "a", Field: "b"}}
		},
		"unknown login":     func(a *App) { a.Login = "maybe" },
		"note on two lines": func(a *App) { a.Notes = []string{"a\nb"} },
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
