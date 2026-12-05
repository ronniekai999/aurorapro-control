package catalog

// speedtestTracker: Ookla speed tests on a schedule, with their history
// (alexjustesen/speedtest-tracker, LinuxServer's image). It has its own
// login on top of Tinyauth: its first admin is made from ADMIN_NAME,
// ADMIN_EMAIL and ADMIN_PASSWORD when it first makes its database (the users
// table's migration; later starts ignore them), so the password is typed at
// install rather than left at its default ("password"). LinuxServer's
// start-up step runs the migrations but carries on past one that fails and
// starts the web server, so after its first start answers, the engine asks
// Laravel whether any migration is still to run (FirstLogin.Made):
// `migrate:status --pending=1` exits 1 while one is pending, or when there's
// no migrations table yet, and 0 once every one has run (Laravel 13; a bare
// --pending would exit 0 either way). It runs through LinuxServer's
// with-contenv, for the container's environment (the start-up step's,
// APP_KEY included), as the app's user (abc), so artisan writes nothing in
// its folders as root. Its APP_KEY and that password reach it through
// LinuxServer's FILE__ variables (render.KeyFile and render.PasswordFile,
// the password's for its first start only), so its container's settings name
// files, never values. Its database is SQLite, at /config/database.sqlite.
// /api/healthcheck answers without a login. It reads SPEEDTEST_SCHEDULE in
// the zone DISPLAY_TIMEZONE names (CheckForScheduledSpeedtests), and keeps
// results forever with PRUNE_RESULTS_OLDER_THAN=0. Its API takes a token
// made in its own pages (/admin/api-tokens), with the "Read Results" ability
// for /api/v1/results; Homepage's speedtest widget, version 2, reads
// /api/v1/results/latest.
var speedtestTracker = App{
	ID:      "speedtest-tracker",
	Name:    "Speedtest Tracker",
	Summary: "Runs an internet speed test once a day and keeps every result, with charts of how the line does over time.",
	Icon:    "speedtest-tracker.png",
	Image:   "lscr.io/linuxserver/speedtest-tracker:latest",

	Port:     80,
	HostPort: 8765,
	Group:    "Run the server",

	StackNetwork:    true,
	StackNetworkFor: "only so the dashboard (Homepage) can reach its tile's numbers by its name; it needs none of the stack's apps",
	LinuxServer:     true,
	Volumes: []Volume{
		{Kind: "appdata", Target: "/config"}, // its settings and its SQLite database
	},
	Env: []EnvVar{
		{Name: "DB_CONNECTION", Value: "sqlite"},
		{Name: "PRUNE_RESULTS_OLDER_THAN", Value: "0"}, // keep every result
		{Name: "ADMIN_NAME", Value: "Admin"},
		{Name: "ADMIN_EMAIL", Value: "admin@example.com"},
	},
	AddressVar: "APP_URL",
	Schedule: &Schedule{
		Var:     "SPEEDTEST_SCHEDULE",
		Cron:    "30 4 * * *",
		Zone:    "America/Indiana/Indianapolis",
		ZoneVar: "DISPLAY_TIMEZONE",
		Says:    "once a day at 4:30 AM, Indianapolis time",
	},
	KeyVar: "APP_KEY",
	FirstLogin: &FirstLogin{
		PasswordVar: "ADMIN_PASSWORD",
		User:        "admin@example.com",
		Database:    "database.sqlite",
		Made:        []string{"/usr/bin/with-contenv", "s6-setuidgid", "abc", "php", "/app/www/artisan", "migrate:status", "--pending=1", "--no-ansi"},
	},

	Health: Health{Path: "/api/healthcheck", Public: true},
	Widget: &Widget{Type: "speedtest", Version: "2", Typed: &TypedKey{
		Where: "In Speedtest Tracker, make an API token (its API Tokens page, at /admin/api-tokens) with the Read Results ability.",
		Check: "/api/v1/results",
	}},
	Login: "own",

	Notes: []string{
		"It tests once a day at 4:30 AM, Indianapolis time, against the nearest Ookla server, and keeps every result.",
		"Its own login is admin@example.com with the password you type at install, unless the database in its settings folder already holds an admin, which it keeps; you can change both in Speedtest Tracker.",
		"Its tile shows numbers once you make an API token in it (API Tokens, with Read Results) and save it on this page as the Tile key.",
		"The AuroraPro HUD theme isn't made for Speedtest Tracker yet, so it keeps its own look.",
	},
	Risks: []string{
		"Each test can move up to about 20 GB on a 10 Gbps line, once a day; the line's traffic cap, if it has one, isn't known.",
		"It answers /api/speedtest/latest (the latest result) without its login, to anything on the stack's network; from outside, Tinyauth is in front of it.",
		"Its port, 127.0.0.1:8765, takes any program on the server without Tinyauth (its own login still applies), as every Store app's port does.",
	},
}
