package catalog

// dozzle: every container's logs, live, in the browser (Store step 3.2).
//
// It never gets the Docker socket. It reads Docker through
// dozzle-socket-proxy, the proxy the stack runs for it alone (step 3.2a), at
// 10.42.44.2 on mediastack_dozzleproxy (internal, 10.42.44.0/29), which
// answers only Dozzle's address there, 10.42.44.3, and only reads: the
// container list, each container's settings (their environments included),
// logs and stats, Docker's events, version and info. Docker can't scope that
// to some containers, so Dozzle reads them all (Ronnie, Nov 29), and its
// review says so first. With no Docker socket of its own (none is mounted),
// it connects to the remote host alone (DOZZLE_REMOTE_HOST).
//
// What it can do is set in its environment, which Dozzle reads over its own
// settings file (/data/dozzle.yml, which its setup wizard and settings page
// write): actions (start, stop, restart, remove, update) and the shell off,
// no auth provider (Tinyauth is its door), no analytics, no MCP endpoint,
// no registry checks for newer images (they'd need image inspect, which its
// proxy refuses), no scheduled updates or cleanups (both off, set rather
// than left to its defaults), and no setup wizard on first start. Its proxy
// refuses anything but reading anyway.
//
// /healthcheck answers without a login, for Uptime Kuma: 200 and no body
// whenever Dozzle has a Docker host set (DOZZLE_REMOTE_HOST), whether or not
// it reaches it: Dozzle pings only a local socket, and it has none. So it
// says Dozzle is up, not that its proxy answers it; the review checks the
// proxy is there and running, and nothing in the install can see Dozzle
// reach it (its pages, which list the containers, need a login). The route
// lets exactly that path through, as sent (render.Caddy), since Dozzle
// answers any other path with its page.
var dozzle = App{
	ID:      "dozzle",
	Name:    "Dozzle",
	Summary: "Every container's logs, live in your browser: follow, search and filter them. It reads them and changes nothing.",
	Icon:    "dozzle.png",
	Image:   "amir20/dozzle:latest",

	Port:     8080,
	HostPort: 9988,
	Group:    "Run the server",

	Volumes: []Volume{
		{Kind: "appdata", Target: "/data"}, // its own settings: alerts, saved views
	},
	Env: []EnvVar{
		{Name: "DOZZLE_REMOTE_HOST", Value: "tcp://10.42.44.2:2375"},
		{Name: "DOZZLE_ENABLE_ACTIONS", Value: "false"},
		{Name: "DOZZLE_ENABLE_SHELL", Value: "false"},
		{Name: "DOZZLE_AUTH_PROVIDER", Value: "none"},
		{Name: "DOZZLE_NO_ANALYTICS", Value: "true"},
		{Name: "DOZZLE_ENABLE_MCP", Value: "false"},
		{Name: "DOZZLE_IMAGE_CHECK_MODE", Value: "off"},
		{Name: "DOZZLE_DISABLE_SETUP_WIZARD", Value: "true"},
		{Name: "DOZZLE_AUTO_UPDATE", Value: "off"},
		{Name: "DOZZLE_AUTO_CLEANUP", Value: "off"},
	},
	ProxyNet: &ProxyNet{
		Network:      "mediastack_dozzleproxy",
		Subnet:       "10.42.44.0/29",
		Address:      "10.42.44.3",
		Proxy:        "dozzle-socket-proxy",
		ProxyAddress: "10.42.44.2",
		Deploy:       "the stack's step 3.2a (Dozzle's Docker proxy)",
	},

	Health: Health{Path: "/healthcheck", Public: true},
	Login:  "none",

	Notes: []string{
		"It reads Docker through its own proxy, dozzle-socket-proxy, which the stack runs for it alone (step 3.2a): deploy that first, or the review says so.",
		"Start, stop, restart and the shell are off, and stay off: they're set in its environment, which its own settings can't change, and its proxy refuses anything but reading.",
		"Its tile on the dashboard is a link: Homepage has no Dozzle widget.",
	},
	Risks: []string{
		"Dozzle can read every container's logs and settings, their environment variables (API keys) included, and can change nothing: its proxy answers it reads only.",
		"It has no login of its own: from outside the server, Tinyauth is the only thing in front of it, and anyone past Tinyauth sees all of that.",
		"It can reach the internet (it checks for its own new releases). Anyone past its door can make it send logs out: link it to Dozzle Cloud (every container's logs go there), add a webhook destination (matching log lines go to any address), or add an agent (it connects out to that address). Don't, unless you mean to.",
	},
}
