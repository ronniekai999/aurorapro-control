package catalog

// bazarr: subtitles for Sonarr and Radarr. It starts with no login of its
// own, so Tinyauth in front is the only door; /api/system/ping answers
// without a login (Bazarr 1.5.2 and later), which is what Uptime Kuma checks.
// It keeps its API key in config/config.yaml under auth.apikey.
var bazarr = App{
	ID:      "bazarr",
	Name:    "Bazarr",
	Summary: "Finds and downloads subtitles for Sonarr and Radarr, matched to what's already in your library.",
	Icon:    "bazarr.png",
	Image:   "lscr.io/linuxserver/bazarr:latest",

	Port:     6767,
	HostPort: 6767,
	Group:    "Find and add",

	StackNetwork: true,
	LinuxServer:  true,
	Volumes: []Volume{
		{Kind: "appdata", Target: "/config"},
		{Kind: "data", Target: "/data"}, // the same /data paths Sonarr and Radarr use
	},

	Health: Health{Path: "/api/system/ping", Public: true},
	Widget: &Widget{Type: "bazarr", Key: &KeySource{File: "config/config.yaml", Section: "auth", Field: "apikey"}},
	Login:  "none",

	Notes: []string{
		"In Bazarr's settings, Sonarr is at sonarr, port 8989, base URL /sonarr, and Radarr at radarr, port 7878, base URL /radarr, each with its API key.",
		"The AuroraPro HUD theme isn't made for Bazarr yet, so it keeps its own look.",
	},
	Risks: []string{
		"Bazarr has no login of its own: from outside the server, Tinyauth is the only thing in front of it.",
		"It can read and write everything under /data, as Sonarr and Radarr can.",
	},
}
