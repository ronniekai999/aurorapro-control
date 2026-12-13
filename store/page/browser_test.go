package page

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// TestARealBrowsersFormsAreTaken sends the page's own forms from headless
// Chrome, so the Origin the page checks is the one a browser sends under the
// page's headers and <meta>, not one a test wrote. The other tests set Origin
// themselves, which is how the 2.2 deploy shipped "Referrer-Policy:
// no-referrer": under it a browser sends "Origin: null" with a form POST,
// even to the page itself, and the page refused every form.
//
// No form may carry rel="noreferrer" either: Safari then sends "Origin:
// null" too, but Chrome (and so this test) sends the page's Origin all the
// same, so only TestThePagesLetTheirFormsCarryTheirOrigin's look at each
// form guards against it.
//
// It also checks that the page's script, on the op's page each run ends on,
// polled the op's status (/apps/<app>/ops/<op>/status) and got a 200 at
// least once: a draft's install too, whose app the page finds by its op
// until its record is written. A draft's Discard ends on its page, which
// says it was discarded, and polls nothing.
//
// It runs when STORE_PAGE_CHROME names a browser (CI installs Chromium for
// it), or /usr/bin/google-chrome exists; it fails if STORE_PAGE_CHROME names
// one that isn't there. The page is served over TLS on a port of
// 127.0.0.1, which Chrome reaches as https://store.aurorapro.test,
// through a stand-in for Caddy that sets Remote-User, and adds to each HTML
// page one script of its own, served by the page's origin as the page's
// policy allows, which presses the page's form button once it has loaded.
// Nothing here is in the page's binary.
func TestARealBrowsersFormsAreTaken(t *testing.T) {
	chrome := os.Getenv("STORE_PAGE_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
		if _, err := os.Stat(chrome); err != nil {
			t.Skip("no Chrome here: set STORE_PAGE_CHROME to a browser to run this")
		}
	} else if _, err := exec.LookPath(chrome); err != nil {
		t.Fatalf("STORE_PAGE_CHROME=%s: %v", chrome, err)
	}

	installedHere := func() *fakeEngine {
		eng := installed("subs", "Download", true)
		eng.opID = opRemove
		eng.ops = map[string]api.OpStatus{opRemove: fakeOp(opRemove, "remove", "running", "Container stopped")}
		return eng
	}
	notInstalled := func() *fakeEngine {
		eng := catalogEngine()
		eng.opID = opInstall
		eng.ops = map[string]api.OpStatus{opInstall: fakeOp(opInstall, "install", "running", "Image pulled")}
		return eng
	}
	draftInstalling := func() *fakeEngine {
		eng := draftsEngine(lidarrDraft())
		eng.opID = opDraftInstall
		st := fakeOp(opDraftInstall, "install", "running", "Image pulled")
		st.Draft, st.Choices = draftLidarr, catalog.Choices{LibraryWrite: true, StackNetwork: true}
		eng.ops = map[string]api.OpStatus{opDraftInstall: st}
		return eng
	}
	for _, c := range []struct {
		name  string
		eng   *fakeEngine
		start string   // the page the browser opens
		posts []string // the forms it sends, in turn: "<path> <status>"
		asked []string // what they ask the engine, in turn
		polls string   // the op's status the page's script polls ("": none)
		ends  string   // what the page it ends on shows, when it polls nothing
	}{
		// The settings form, then the review's Install, then the op's page
		// (which has no form).
		{"settings, review, install", notInstalled(), "/apps/bazarr",
			[]string{"/apps/bazarr/review 200", "/apps/bazarr/install 303"}, []string{"Review", "Install"},
			"/apps/bazarr/ops/" + opInstall + "/status", ""},
		{"check for updates", &fakeEngine{}, "/updates#press=check",
			[]string{"/updates/check 303"}, []string{"CheckUpdates"}, "", "Check for updates to see"},
		{"check cooldown returns to the tab without reposting", &fakeEngine{
			stepErr: &api.Error{Status: http.StatusTooManyRequests, RetryAfter: time.Second},
		}, "/updates#press=check", []string{"/updates/check 429"}, []string{"CheckUpdates"}, "", `data-busy="Starting check…">Check now</button>`},
		{"check going live after a rate limit returns to the tab", &fakeEngine{
			stepErr:     &api.Error{Status: http.StatusTooManyRequests, RetryAfter: time.Second},
			updateReads: []engine.Updates{{}, {Checking: true}, {}, {}},
		}, "/updates#press=check", []string{"/updates/check 429"}, []string{"CheckUpdates"}, "", `data-busy="Starting check…">Check now</button>`},
		{"an individual update", func() *fakeEngine {
			eng := &fakeEngine{opID: opUpdateBazarr, updates: engine.Updates{Entries: []engine.EntryState{bazarrUpdate}}}
			eng.ops = map[string]api.OpStatus{opUpdateBazarr: entryOp(opUpdateBazarr, "update", "bazarr", "running", "copied its databases")}
			return eng
		}(), "/updates#press=apply",
			[]string{"/updates/apply 303"}, []string{"ApplyUpdate"}, "/apps/bazarr/ops/" + opUpdateBazarr + "/status", ""},
		{"update all", &fakeEngine{updateID: testUpdateRun, updates: engine.Updates{
			Entries: []engine.EntryState{bazarrUpdate},
			Runs:    []engine.Run{{ID: testUpdateRun, State: engine.RunDone, Started: noon}},
		}}, "/updates#press=apply-all",
			[]string{"/updates/apply-all 303"}, []string{"ApplyAll"}, "", "Update all finished"},
		// A running run's page reloads when an entry moves on (its op
		// starts), while the run itself still runs.
		{"update all's run page follows its entries", func() *fakeEngine {
			waiting := engine.Run{ID: testUpdateRun, State: engine.RunRunning, Started: noon, Entries: []engine.RunOutcome{{Entry: "bazarr"}}}
			started := waiting
			started.Entries = []engine.RunOutcome{{Entry: "bazarr", Op: opUpdateBazarr}}
			return &fakeEngine{runReads: []engine.Run{waiting, started}, updates: engine.Updates{Runs: []engine.Run{started}}}
		}(), "/updates/runs/" + testUpdateRun, nil, nil, "", "In progress"},
		// The undo's confirm, then the undo's page.
		{"the undo's confirm", installedHere(), "/apps/bazarr/undo",
			[]string{"/apps/bazarr/remove 303"}, []string{"Remove"},
			"/apps/bazarr/ops/" + opRemove + "/status", ""},
		// Speedtest Tracker: the review's Install form with its first
		// admin's password, typed twice.
		{"settings, review, install with a password", func() *fakeEngine {
			eng := speedtestEngine()
			eng.review = speedtestReview(true)
			eng.opID = stInstall
			eng.ops = map[string]api.OpStatus{stInstall: fakeOp(stInstall, "install", "running", "Image pulled")}
			return eng
		}(), "/apps/speedtest-tracker",
			[]string{"/apps/speedtest-tracker/review 200", "/apps/speedtest-tracker/install 303"}, []string{"Review", "Install"},
			"/apps/speedtest-tracker/ops/" + stInstall + "/status", ""},
		// A draft's settings form, with its two choices turned on: the
		// review by its draft id, then its Install, by its draft id with
		// the two choices as reviewed, then the op's page.
		{"a draft's settings, review and install", draftInstalling(), "/drafts/" + draftLidarr,
			[]string{"/drafts/" + draftLidarr + "/review 200", "/drafts/" + draftLidarr + "/install 303"}, []string{"ReviewDraft", "InstallDraft"},
			"/apps/lidarr/ops/" + opDraftInstall + "/status", ""},
		// A draft's Discard, which lands on its page, saying so.
		{"a draft's discard", draftsEngine(lidarrDraft()), "/drafts/" + draftLidarr + "#press=discard",
			[]string{"/drafts/" + draftLidarr + "/discard 303"}, []string{"Discard"}, "", "This draft was discarded"},
		// Its Tile key, on its page.
		{"the tile key", func() *fakeEngine {
			eng := speedtestInstalled(false)
			eng.opID = stTileKey
			eng.ops = map[string]api.OpStatus{stTileKey: fakeOp(stTileKey, "tilekey", "running", "The key opens Speedtest Tracker's API: /api/v1/results")}
			return eng
		}(), "/apps/speedtest-tracker",
			[]string{"/apps/speedtest-tracker/tilekey 303"}, []string{"SaveTileKey"},
			"/apps/speedtest-tracker/ops/" + stTileKey + "/status", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := serveForBrowser(t, c.eng)
			dom := b.open(t, chrome, c.start)

			b.mu.Lock()
			defer b.mu.Unlock()
			var got []string
			for _, p := range b.posts {
				got = append(got, fmt.Sprintf("%s %d", p.path, p.code))
				if len(p.origin) != 1 || p.origin[0] != b.origin {
					t.Errorf("%s: the browser sent Origin %q; the page takes only %q", p.path, p.origin, b.origin)
				}
			}
			if strings.Join(got, ", ") != strings.Join(c.posts, ", ") {
				t.Errorf("the forms sent: %q, want %q", got, c.posts)
			}
			for _, l := range b.logs {
				if strings.Contains(l, "refused") {
					t.Errorf("the page logged %q", l)
				}
			}
			var asked []string
			for _, s := range c.eng.sentNow() {
				asked = append(asked, s.Method)
				if s.User != allowed {
					t.Errorf("%s passed the name %q, want %q", s.Method, s.User, allowed)
				}
				// What the browser typed reached the engine, and only there.
				if (s.Method == "Install" && c.eng.review != nil && c.eng.review.FirstAdmin != nil && s.Password != browserSecret) ||
					(s.Method == "SaveTileKey" && s.Key != browserSecret) {
					t.Errorf("%s: what the browser typed didn't reach the engine", s.Method)
				}
			}
			for _, l := range b.logs {
				if strings.Contains(l, browserSecret) {
					t.Error("the page logged what the browser typed")
				}
			}
			if strings.Contains(dom, browserSecret) {
				t.Error("the page the browser ended on shows what it typed")
			}
			if strings.Join(asked, ", ") != strings.Join(c.asked, ", ") {
				t.Errorf("the engine was asked: %q, want %q", asked, c.asked)
			}
			if strings.Contains(dom, "didn't come from the Store") || strings.Contains(dom, "out of date") {
				t.Errorf("the browser ended on a refusal")
			}
			// What a draft's review and install were sent: the switches the
			// browser ticked, as the browser sent them, and the review's hash.
			for _, s := range c.eng.sentNow() {
				if (s.Method == "ReviewDraft" || s.Method == "InstallDraft") && (s.Draft != draftLidarr || s.Choices != (catalog.Choices{LibraryWrite: true, StackNetwork: true}) || s.Settings.Kuma || s.App != "") {
					t.Errorf("the draft's %s was sent %+v", s.Method, s)
				}
				if s.Method == "InstallDraft" && s.Hash != fakeHash {
					t.Errorf("the draft's install was sent hash %q", s.Hash)
				}
				if s.Method == "Discard" && s.Draft != draftLidarr {
					t.Errorf("the discard named %q", s.Draft)
				}
			}
			if c.polls == "" {
				if !strings.Contains(dom, c.ends) {
					t.Errorf("the run didn't end on a page showing %q", c.ends)
				}
				return
			}
			// The op's page each run ends on is live: its script polled the
			// op's status, and got it.
			ok := 0
			var polled []string
			for _, g := range b.statusGets {
				polled = append(polled, fmt.Sprintf("%s %d", g.path, g.code))
				if g.path == c.polls && g.code == 200 {
					ok++
				}
			}
			if ok == 0 {
				t.Errorf("no status poll of %s got a 200; the polls: %q", c.polls, polled)
			}
		})
	}
}

type browserPost struct {
	path   string
	origin []string
	code   int
}

type browserServer struct {
	url, origin string
	port        int // where https://store.aurorapro.test is served (Chrome maps it here)
	mu          sync.Mutex
	posts       []browserPost
	statusGets  []browserPost // the live steps' polls of an op's status
	logs        []string
}

var statusPathRE = regexp.MustCompile(`^/apps/[^/]+/ops/[^/]+/status$`)

// pressScript presses the page's form button once the page has loaded:
// Install's, the undo's or the Tile key's when the page has one, else the
// settings form's (the review page has both Install and "Review again"),
// unless the page shows a review already (one that didn't pass, which has
// no Install). A page opened with #press=discard has a draft's Discard
// pressed instead. It first types browserSecret in the form's password
// fields (the first admin's password, twice, or the tile key), and ticks a
// draft's two choices, as a person would.
const pressScript = `window.addEventListener("load", function () {
  var choice = location.hash.slice(7);
  var update = location.pathname === "/updates" && ["check", "apply", "apply-all"].indexOf(choice) !== -1;
  if (update) {
    // A Location without a fragment inherits the original fragment.
    if (sessionStorage.getItem("pressed-update")) return;
    sessionStorage.setItem("pressed-update", "yes");
  }
  var keys = update ? [choice] : choice === "discard" ? ["discard"] : ["install", "remove", "tilekey", "review"];
  for (var i = 0; i < keys.length; i++) {
    var f = document.querySelector('form[method="post"][action$="/' + keys[i] + '"]');
    if (!f) continue;
    if (keys[i] === "review" && document.querySelector("[data-review]")) return;
    ["library_write", "stack_network"].forEach(function (n) {
      var c = f.querySelector('input[type="checkbox"][name="' + n + '"]');
      if (c && !c.disabled) c.checked = true;
    });
    f.querySelectorAll('input[type="password"]').forEach(function (p) { p.value = "` + browserSecret + `"; });
    var details = f.closest("details");
    if (details) details.open = true;
    f.querySelector('button[type="submit"]').click();
    return;
  }
});`

// browserSecret is what the browser types in a password field: a first
// admin's password and a tile key both. Obviously fake.
const browserSecret = "fake-browser-secret-0123456789"

func serveForBrowser(t *testing.T, eng Engine) *browserServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	b := &browserServer{port: port}
	p := &Page{
		Settings: Settings{Domain: "aurorapro.test", Dashboard: "dash.aurorapro.test", Allow: []string{allowed}, TokenKey: testKey},
		Engine:   eng,
		Log: func(f string, a ...any) {
			b.mu.Lock()
			b.logs = append(b.logs, fmt.Sprintf(f, a...))
			b.mu.Unlock()
		},
	}
	b.origin = p.Settings.Origin()
	b.url = b.origin
	h, err := p.Handler()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/test-browser/press.js" {
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, pressScript)
			return
		}
		// Caddy's part: Remote-* comes from Tinyauth only.
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "remote-") {
				r.Header.Del(k)
			}
		}
		r.Header.Set("Remote-User", allowed)
		origin := r.Header.Values("Origin")

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if r.Method == http.MethodPost {
			b.mu.Lock()
			b.posts = append(b.posts, browserPost{path: r.URL.Path, origin: origin, code: rec.Code})
			b.mu.Unlock()
		}
		if r.Method == http.MethodGet && statusPathRE.MatchString(r.URL.Path) {
			b.mu.Lock()
			b.statusGets = append(b.statusGets, browserPost{path: r.URL.Path, code: rec.Code})
			b.mu.Unlock()
		}
		body := rec.Body.Bytes()
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			body = bytes.Replace(body, []byte("</body>"), []byte(`<script src="/test-browser/press.js"></script></body>`), 1)
		}
		for k, v := range rec.Header() {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		w.WriteHeader(rec.Code)
		w.Write(body)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return b
}

// open has Chrome load path and follow what the page's script presses, then
// returns the DOM it ended on.
func (b *browserServer) open(t *testing.T, chrome, path string) string {
	t.Helper()
	host := strings.TrimPrefix(b.origin, "https://")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--no-first-run", "--no-default-browser-check", "--user-data-dir="+t.TempDir(),
		"--no-proxy-server", fmt.Sprintf("--host-resolver-rules=MAP %s:443 127.0.0.1:%d", host, b.port), "--ignore-certificate-errors",
		"--virtual-time-budget=10000", "--dump-dom", b.url+path)
	// Chrome's helpers can keep its output open after it exits: stop
	// waiting for them 10 s on.
	cmd.WaitDelay = 10 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("chrome: %v\n%s", err, stderr.String())
	}
	return string(out)
}

// layoutScript measures the page once it and its fonts have loaded, and
// writes what it found into the top page, for --dump-dom: the width it was
// laid out at, and its problems. The page must not scroll sideways; no
// element in a card or notice may run past its box (its content wider, or
// taller, than its box, or the element outside its card); and no two cards
// may overlap. Form fields, code blocks (which scroll on their own), chips
// cut with "…" and text for screen readers only (.sr-only, cut to a pixel on
// purpose) are left out.
const layoutScript = `window.addEventListener("load", function () {
  var bulk = document.querySelector("details.update-confirm:not(.update-confirm-single)");
  if (bulk) bulk.open = true;
  document.fonts.ready.then(function () {
    var problems = [];
    var root = document.documentElement;
    if (root.scrollWidth > root.clientWidth + 1) problems.push("the page scrolls sideways: " + root.scrollWidth + " > " + root.clientWidth);
    function name(el) { return el.tagName.toLowerCase() + "." + (typeof el.className === "string" ? el.className : "") + " " + JSON.stringify((el.textContent || "").trim().slice(0, 40)); }
    var dates = document.querySelectorAll(".update-dates");
    if (location.pathname === "/updates" && root.clientWidth > 740) {
      if (dates.length < 2) problems.push("missing mixed update rows");
      dates.forEach(function (el) {
        [el, el.previousElementSibling].forEach(function (cell, i) {
          var first = i ? dates[0].previousElementSibling : dates[0];
          if (Math.abs(cell.getBoundingClientRect().left - first.getBoundingClientRect().left) > 1)
            problems.push("misaligned update column: " + name(cell));
        });
      });
    }
    var cards = Array.prototype.slice.call(document.querySelectorAll(".card, .notice"));
    cards.forEach(function (card) {
      var cr = card.getBoundingClientRect();
      if (cr.width === 0) return;
      card.querySelectorAll("*").forEach(function (el) {
        if (el.closest("pre, svg, select, .sr-only") || /^(INPUT|SELECT|TEXTAREA|OPTION)$/.test(el.tagName)) return;
        var cs = getComputedStyle(el);
        var r = el.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) return;
        if (r.right > cr.right + 1 || r.left < cr.left - 1) problems.push(name(el) + " runs outside its card");
        if (cs.textOverflow !== "ellipsis" && cs.overflowX !== "auto" && cs.overflowX !== "scroll" && el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 1)
          problems.push(name(el) + " is wider inside than its box: " + el.scrollWidth + " > " + el.clientWidth);
        if (cs.overflowY === "visible" && el.clientHeight > 0 && el.scrollHeight > el.clientHeight + 1)
          problems.push(name(el) + " is taller inside than its box: " + el.scrollHeight + " > " + el.clientHeight);
      });
    });
    for (var i = 0; i < cards.length; i++) for (var j = i + 1; j < cards.length; j++) {
      var a = cards[i].getBoundingClientRect(), b = cards[j].getBoundingClientRect();
      if (a.width === 0 || b.width === 0 || cards[i].contains(cards[j]) || cards[j].contains(cards[i])) continue;
      if (a.left < b.right - 1 && b.left < a.right - 1 && a.top < b.bottom - 1 && b.top < a.bottom - 1) problems.push("two cards overlap: " + name(cards[i]) + " and " + name(cards[j]));
    }
    var top = window.parent !== window ? window.parent.document : document;
    var out = top.createElement("pre");
    out.textContent = "LAYOUT" + JSON.stringify({width: root.clientWidth, problems: problems}) + "LAYOUT";
    top.body.appendChild(out);
  });
});`

var layoutResultRE = regexp.MustCompile(`LAYOUT(\{.*?\})LAYOUT`)

// TestADraftsTextStaysInItsBoxes draws the catalog, a draft's page and its
// review (a desktop's, with its shared memory and port), an installed
// draft's page, its install's op page and its undo,
// the Installed and Activity tabs, a discarded draft's page, the notice of
// another draft's install running, and the pages when the engine won't list
// the drafts, in Chrome,
// at a desktop's width and two phones', with the longest App ID a draft may
// have and a proposer's words at their longest and oddest, and checks with
// layoutScript that nothing runs past its box: no line of it is drawn over
// another. Headless Chrome lays a window out no
// narrower than 500 px, so each page is drawn in a frame of the width
// (served here without the page's no-framing headers, which this test alone
// drops), and the width it was laid out at is checked. It runs where
// TestARealBrowsersFormsAreTaken does.
func TestADraftsTextStaysInItsBoxes(t *testing.T) {
	chrome := os.Getenv("STORE_PAGE_CHROME")
	if chrome == "" {
		chrome = "/usr/bin/google-chrome"
		if _, err := os.Stat(chrome); err != nil {
			t.Skip("no Chrome here: set STORE_PAGE_CHROME to a browser to run this")
		}
	} else if _, err := exec.LookPath(chrome); err != nil {
		t.Fatalf("STORE_PAGE_CHROME=%s: %v", chrome, err)
	}
	const long = "abcdefghijklmnopqrstuvwxyzabcde" // 31: the longest App ID
	if len(long) != 31 || !catalog.ValidID(long) {
		t.Fatal("the test's App ID isn't a draft's longest")
	}
	odd := lidarrDraft()
	odd.ID, odd.App, odd.Draft.Image = "20261128T113000123456789-"+long+"-2", long, long
	odd.Draft.Summary = strings.Repeat("W", 150) + " مرحبا بالعالم ﷽﷽ ẍ̈"
	odd.Draft.Category = strings.Repeat("Category", 10)
	odd.Draft.Version = strings.Repeat("9", 64)
	for i := 0; i < 20; i++ {
		odd.Draft.LeftOut = append(odd.Draft.LeftOut, strings.Repeat("y", 120))
	}
	// A desktop (BOINC's pair), with shared memory in MB: the review's
	// rows for both, and, installed, a desktop's panel.
	odd.Draft.Desktop, odd.Draft.Port, odd.Draft.ShmMiB = true, 8080, 1536
	// Another App ID as long, installed from its draft, with both choices
	// on, and one discarded.
	const long2, long3 = "zyxwvutsrqponmlkjihgfedcbazyxwv", "discardedabcdefghijklmnopqrstuv"
	inst := odd
	inst.ID, inst.App, inst.Draft.Image, inst.State = "20261127T113000123456789-"+long2, long2, long2, engine.DraftInstalled
	gone := odd
	gone.ID, gone.App, gone.Draft.Image, gone.State = "20261127T120000123456789-"+long3, long3, long3, engine.DraftDiscarded
	opLong := "20261128T120000123456789-install-" + long2
	both := catalog.Choices{LibraryWrite: true, StackNetwork: true}
	newEngine := func() *fakeEngine {
		eng := draftsEngine(freshRSSDraft(), lidarrDraft(), odd, inst, gone)
		rv := passingDraftReview(eng.drafts, odd.ID, both, catalog.Settings{Subdomain: long, Group: "Find and add"})
		eng.review = &rv
		eng.recs = []api.InstalledApp{{Record: engine.Record{App: long2, Settings: catalog.Settings{Subdomain: long2, Group: "Find and add"},
			Image: "lscr.io/linuxserver/" + long2 + ":latest", Installed: noon, Op: opLong, Draft: inst.ID, HostPort: catalog.DraftPortMin, Choices: both},
			Address: "https://" + long2 + ".aurorapro.test", AppData: "/srv/appdata/" + long2}}
		st := fakeOp(opLong, "install", "done", "Image pulled: lscr.io/linuxserver/"+long2+":latest", "Started: "+long2)
		st.Draft, st.Choices, st.Settings = inst.ID, both, eng.recs[0].Settings
		eng.ops = map[string]api.OpStatus{opLong: st}
		eng.activity = []engine.Op{st.Op, {ID: "20261128T110000123456789-remove-" + long3, Kind: "remove", App: long3, Draft: gone.ID, State: "done",
			Started: noon.Add(-time.Hour), Ended: noon.Add(-time.Hour + 8*time.Second), By: engine.Who{Via: "page"}}}
		draftUpdate := bazarrUpdate
		draftUpdate.Name = strings.Repeat("w", len(long2))
		eng.updates = engine.Updates{Checked: noon, Entries: []engine.EntryState{draftUpdate, {Name: "sonarr", Group: engine.GroupMedia, State: engine.StateCurrent}},
			Runs: []engine.Run{{ID: testUpdateRun, State: engine.RunStopped, Started: noon,
				Entries: []engine.RunOutcome{{Entry: long2, Outcome: engine.OutcomeSkipped, Reason: "its images changed since the list was shown"}}}}}
		return eng
	}
	// Under /busy, an install of a draft as long runs, so its notice shows
	// (with the App ID: no catalog name); under /nodrafts, the engine
	// won't list the drafts.
	busy := newEngine()
	busy.activity = append([]engine.Op{{ID: "20261128T121500123456789-install-" + long3, Kind: "install", App: long3, Draft: gone.ID,
		State: "running", Started: noon}}, busy.activity...)
	noDrafts := newEngine()
	noDrafts.draftErr = &api.Error{Status: 403, Message: "only root can do that"}
	handlers := map[string]http.Handler{}
	for prefix, eng := range map[string]*fakeEngine{"": newEngine(), "/busy": busy, "/nodrafts": noDrafts} {
		p := &Page{Settings: Settings{Domain: "aurorapro.test", Allow: []string{allowed}, TokenKey: testKey}, Engine: eng}
		h, err := p.Handler()
		if err != nil {
			t.Fatal(err)
		}
		handlers[prefix] = h
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/test-layout/measure.js":
			w.Header().Set("Content-Type", "text/javascript")
			fmt.Fprint(w, layoutScript)
			return
		case "/test-layout/frame":
			// The page, in a frame of the width asked for.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><html><head><style>body{margin:0}iframe{display:block;border:0;height:12000px}</style></head><body><iframe scrolling="no" style="width:%spx" src="%s"></iframe></body></html>`,
				html.EscapeString(r.URL.Query().Get("w")), html.EscapeString(r.URL.Query().Get("src")))
			return
		}
		h := handlers[""]
		for _, prefix := range []string{"/busy", "/nodrafts"} {
			if strings.HasPrefix(r.URL.Path, prefix+"/") {
				h, r.URL.Path = handlers[prefix], strings.TrimPrefix(r.URL.Path, prefix)
			}
		}
		r.Header.Set("Remote-User", allowed)
		if strings.HasPrefix(r.URL.Path, "/post/") { // a form, as the page's own would come
			form := r.URL.Query()
			form.Set("token", Token(testKey, allowed, time.Now()))
			r.Method, r.URL.Path, r.URL.RawQuery = "POST", strings.TrimPrefix(r.URL.Path, "/post"), ""
			r.Body = io.NopCloser(strings.NewReader(form.Encode()))
			r.ContentLength = int64(len(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", "https://store.aurorapro.test")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		body := bytes.Replace(rec.Body.Bytes(), []byte("</body>"), []byte(`<script src="/test-layout/measure.js"></script></body>`), 1)
		for k, v := range rec.Header() {
			if k != "Content-Length" {
				w.Header()[k] = v
			}
		}
		// Framed by this test's own page, on the same origin: frame-ancestors
		// 'self' is what lets it (a browser that reads frame-ancestors
		// ignores X-Frame-Options, dropped here only for one that doesn't).
		w.Header().Del("X-Frame-Options")
		w.Header().Set("Content-Security-Policy", strings.Replace(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'", "frame-ancestors 'self'", 1))
		w.WriteHeader(rec.Code)
		w.Write(body)
	}))
	defer srv.Close()

	review := "/post/drafts/" + odd.ID + "/review?" + url.Values{"subdomain": {long}, "group": {"Find and add"}, "library_write": {"on"}, "stack_network": {"on"}}.Encode()
	if w := httptestGet(t, srv.URL+review); !strings.Contains(w, "1536 MB") || !strings.Contains(w, "LinuxServer also lists 8181") {
		t.Fatal("the review has no desktop rows to draw")
	}
	for path, want := range map[string]string{"/": `id="drafts"`, "/drafts/" + odd.ID: `id="proposed"`, review: `action="/drafts/` + odd.ID + `/install"`,
		"/apps/" + long2: "stack undo " + long2, "/apps/" + long2 + "/ops/" + opLong: "Open " + long2, "/apps/" + long2 + "/undo": "Take " + long2 + " out?",
		"/installed": "from a draft", "/activity": "Undo " + long3 + ", from a draft", "/drafts/" + gone.ID: "This draft was discarded",
		"/updates": "Update all (1)", "/updates/runs/" + testUpdateRun: "Update all stopped",
		"/busy/drafts/" + odd.ID: "installing " + long3, "/busy/apps/" + long2 + "/undo": "installing " + long3,
		"/nodrafts/drafts/" + odd.ID: "Drafts unreadable", "/nodrafts/": "aurora-store drafts"} {
		// The page alone, to check it's the one meant.
		if w := httptestGet(t, srv.URL+path); !strings.Contains(w, want) {
			t.Fatalf("%s: not the page meant (no %s)", path, want)
		}
		for _, width := range []int{1440, 390, 320} {
			frame := srv.URL + "/test-layout/frame?" + url.Values{"w": {fmt.Sprint(width)}, "src": {path}}.Encode()
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			cmd := exec.CommandContext(ctx, chrome, "--headless=new", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage", "--hide-scrollbars",
				"--no-first-run", "--user-data-dir="+t.TempDir(), "--force-device-scale-factor=1", "--window-size=1600,1600",
				"--virtual-time-budget=6000", "--dump-dom", frame)
			cmd.WaitDelay = 10 * time.Second
			out, err := cmd.Output()
			cancel()
			if err != nil {
				t.Fatalf("chrome: %v", err)
			}
			m := layoutResultRE.FindSubmatch(out)
			if m == nil {
				t.Fatalf("%s at %d: the layout wasn't measured", path, width)
			}
			var got struct {
				Width    int      `json:"width"`
				Problems []string `json:"problems"`
			}
			if err := json.Unmarshal([]byte(html.UnescapeString(string(m[1]))), &got); err != nil {
				t.Fatalf("%s at %d: %v", path, width, err)
			}
			if got.Width != width {
				t.Fatalf("%s: laid out at %d px, not %d", path, got.Width, width)
			}
			for _, pr := range got.Problems {
				t.Errorf("%s at %d px: %s", strings.SplitN(path, "?", 2)[0], width, pr)
			}
		}
	}
}

// httptestGet is a GET's body, read whole.
func httptestGet(t *testing.T, u string) string {
	t.Helper()
	r, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}
