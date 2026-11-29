package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Speedtest Tracker (step 3.1): a key the engine generates once, a first
// admin's password typed at install, and a tile key typed on the Store page,
// saved by an op of its own. None of the three is ever in a review, a log
// line, the journal's record (op.json) or its log (op.log).

const fakePassword = `fake pass "word" $HOME \ end` // obviously fake, and every character compose's reader treats specially

func speedtestDefaults() catalog.Settings {
	a, _ := catalog.Get("speedtest-tracker")
	return a.Defaults()
}

// fixedRand is a key source that gives the same bytes every time.
type fixedRand byte

func (f fixedRand) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = byte(f)
	}
	return len(b), nil
}

// noRand fails a test that reads it: no key may be generated.
type noRand struct{ t *testing.T }

func (n noRand) Read([]byte) (int, error) {
	n.t.Error("a key was generated")
	return 0, errors.New("no key may be generated here")
}

// fixedKey is fixedRand(0x11)'s key.
var fixedKey = "base64:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))

func (w *world) speedtestReview() Review {
	w.t.Helper()
	r, err := w.e.Review(context.Background(), "speedtest-tracker", speedtestDefaults())
	if err != nil || !r.OK {
		w.t.Fatalf("review: %v %+v", err, r.Checks)
	}
	return r
}

func (w *world) installSpeedtest(password string) (Op, error) {
	w.t.Helper()
	r := w.speedtestReview()
	return w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, password, Root, nil)
}

// secretsLeft fails the test if any of the secrets is anywhere but the app's
// .env and the journal's file backups: the engine's log lines, the journal's
// records and logs, the review.
func (w *world) secretsLeft(review any, secrets ...string) {
	w.t.Helper()
	var places []string
	places = append(places, strings.Join(w.logs, "\n"))
	if review != nil {
		b, _ := json.Marshal(review)
		places = append(places, string(b))
	}
	_ = filepath.Walk(w.e.journalDir(), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && !strings.Contains(p, string(filepath.Separator)+"backup"+string(filepath.Separator)) {
			b, _ := os.ReadFile(p)
			places = append(places, p+": "+string(b))
		}
		return nil
	})
	for _, secret := range secrets {
		for _, p := range places {
			if strings.Contains(p, secret) {
				w.t.Errorf("a secret is in %.80q", p)
			}
		}
	}
}

func TestSpeedtestsReviewAsksForTheFirstAdminsPasswordOnANewFolder(t *testing.T) {
	w := newWorld(t)
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || r.FirstAdmin.User != "admin@example.com" || r.AppDataKept {
		t.Fatalf("first admin: %+v, kept %v", r.FirstAdmin, r.AppDataKept)
	}
	var env FileChange
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, "/.env") {
			env = f
		}
	}
	// The .env, by name only: its key generated, the password typed at
	// install, neither shown.
	for _, want := range []string{"APP_KEY: Speedtest Tracker's key, generated at its first install and never changed after; not shown.",
		"ADMIN_PASSWORD: the first admin's password (admin@example.com), typed at install, not shown.",
		"STORE_TILE_KEY: the tile's key, added later, when you save its Tile key on its Store page; not shown."} {
		if !strings.Contains(env.Note, want) {
			t.Errorf(".env's note lacks %q:\n%s", want, env.Note)
		}
	}
	if env.Action != "new" || len(env.Lines) != 0 {
		t.Errorf(".env: %+v", env)
	}
	// Its network: only for the tile, as its review says.
	said := false
	for _, risk := range r.Risks {
		said = said || strings.Contains(risk, "only so the dashboard (Homepage) can reach its tile's numbers by its name")
	}
	if !said {
		t.Errorf("the review doesn't say why it joins the stack's network: %q", r.Risks)
	}
	// The compose check had a placeholder for every variable the file names.
	if !w.run.saw("compose -f") {
		t.Error("no compose check")
	}
}

func TestSpeedtestsInstallWritesItsKeyAndPasswordIntoItsEnvOnly(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	r := w.speedtestReview()
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	env := w.path("apps/speedtest-tracker/.env")
	b, err := os.ReadFile(env)
	must(t, err)
	want := "# Speedtest Tracker's secrets, written by the Store. Kept when it's removed.\n" +
		"APP_KEY=" + fixedKey + "\n" +
		`ADMIN_PASSWORD="fake pass \"word\" \$HOME \\ end"` + "\n"
	if string(b) != want {
		t.Fatalf(".env:\n%s\nwant:\n%s", b, want)
	}
	if fi, _ := os.Stat(env); fi.Mode().Perm() != 0o600 {
		t.Errorf(".env is %v", fi.Mode().Perm())
	}
	if key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(fixedKey, "base64:")); len(key) != 32 {
		t.Errorf("the key is %d bytes", len(key))
	}
	if op.Admin != "typed" {
		t.Errorf("the op says the admin was %q", op.Admin)
	}
	saw := false
	for _, s := range op.Steps {
		saw = saw || s.Name == "Wrote apps/speedtest-tracker/.env: APP_KEY generated, ADMIN_PASSWORD as typed (not shown)"
	}
	if !saw {
		t.Errorf("steps: %+v", op.Steps)
	}
	// The tile waits for its key: no widget labels yet, no warning.
	compose, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml"))
	if strings.Contains(string(compose), "homepage.widget") || len(op.Warnings) != 0 {
		t.Errorf("the tile is on without a key, or warned: %v", op.Warnings)
	}
	w.secretsLeft(r, fixedKey, strings.TrimPrefix(fixedKey, "base64:"), fakePassword, "fake pass")
}

// The key is the first install's for ever: an undo keeps the .env, and an
// install on the kept folder (its database there) neither makes a new key
// nor asks for a password.
func TestSpeedtestsKeyAndPasswordAreKeptOverAnUndoAndReinstall(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	if op, err := w.installSpeedtest(fakePassword); err != nil {
		t.Fatalf("install: %v %+v", err, op)
	}
	before, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env"))
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env")); !bytes.Equal(after, before) {
		t.Fatal("the undo changed the .env")
	}
	w.e.Rand = noRand{t}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || r.FirstAdmin.Ask || !r.AppDataKept {
		t.Fatalf("the reinstall's review: %+v kept %v", r.FirstAdmin, r.AppDataKept)
	}
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, "/.env") && (f.Action != "keep" || !strings.Contains(f.Note, "APP_KEY: Speedtest Tracker's key, kept as it is") ||
			!strings.Contains(f.Note, "ADMIN_PASSWORD: kept from before")) {
			t.Errorf(".env: %+v", f)
		}
	}
	// A password now is refused: the account is there.
	if _, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil); err == nil || !strings.Contains(err.Error(), "takes no password") {
		t.Fatalf("a password on a kept folder: %v", err)
	}
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err != nil || op.State != "done" || op.Admin != "kept" {
		t.Fatalf("reinstall: %v %+v", err, op)
	}
	if after, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env")); !bytes.Equal(after, before) {
		t.Fatalf("the reinstall changed the .env:\n%s", after)
	}
}

// A kept .env without a key (written before the app had one) gets one, and
// keeps everything else.
func TestAKeptEnvWithoutAKeyGetsOne(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	must(t, os.MkdirAll(w.path("apps/speedtest-tracker"), 0o755))
	must(t, os.WriteFile(w.path("apps/speedtest-tracker/.env"), []byte("# old\nSTORE_TILE_KEY="+fakeTileKey+"\n"), 0o600))
	if op, err := w.installSpeedtest(fakePassword); err != nil {
		t.Fatalf("install: %v %+v", err, op)
	}
	b, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env"))
	if !strings.HasPrefix(string(b), "# old\nSTORE_TILE_KEY="+fakeTileKey+"\nAPP_KEY="+fixedKey+"\nADMIN_PASSWORD=") {
		t.Fatalf(".env:\n%s", b)
	}
}

func TestSpeedtestsPasswordIsCheckedBeforeAnythingIsJournaled(t *testing.T) {
	w := newWorld(t)
	for name, c := range map[string]struct{ password, says string }{
		"none":      {"", "needs the first admin's password"},
		"too short": {"fake-short", "at least 12"},
		"a tab":     {"fake\tpassword-long", "control characters"},
		"quoted":    {`"fake password"`, "same quote mark"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := w.installSpeedtest(c.password)
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("%v", err)
			}
			if c.password != "" && strings.Contains(err.Error(), c.password) {
				t.Error("the refusal quotes the password")
			}
			if ops, _ := w.e.ops(); len(ops) != 0 || w.exists(w.path("apps")) {
				t.Errorf("something was journaled or written: %d ops", len(ops))
			}
		})
	}
	// Bazarr takes no password at all.
	r, _ := w.e.Review(context.Background(), "bazarr", defaults())
	if r.FirstAdmin != nil {
		t.Errorf("Bazarr's review asks about an admin: %+v", r.FirstAdmin)
	}
	if _, err := w.e.InstallWithPassword(context.Background(), "bazarr", defaults(), r.Hash, fakePassword, Root, nil); err == nil || !strings.Contains(err.Error(), "takes no password") {
		t.Fatalf("Bazarr with a password: %v", err)
	}
}

// A first install that failed before the app made its database leaves its
// settings folder (the Store never deletes one) but no account: the next
// review asks for the password again. The failed install's .env is put back
// (removed), its key with it.
func TestAFirstInstallThatFailedBeforeTheDatabaseAsksForThePasswordAgain(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	w.run.fail["pull"] = errors.New("registry down")
	w.run.failOnce["pull"] = true
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w.exists(w.path("apps/speedtest-tracker/.env")) || !w.exists(filepath.Join(w.appdata, "speedtest-tracker")) {
		t.Fatalf("after the put-back: %v", w.tree())
	}
	r := w.speedtestReview()
	if !r.AppDataKept || r.FirstAdmin == nil || !r.FirstAdmin.Ask {
		t.Fatalf("the next review: kept %v, %+v", r.AppDataKept, r.FirstAdmin)
	}
	// And one that failed after it: the account is there, so no password.
	w2 := newWorld(t)
	w2.e.Rand = fixedRand(0x22)
	w2.probe.addrErr = errors.New("no certificate yet")
	if op, err := w2.installSpeedtest(fakePassword); err == nil || op.State != "rolled_back" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if r := w2.speedtestReview(); r.FirstAdmin == nil || r.FirstAdmin.Ask {
		t.Fatalf("after a failure past the first start: %+v", r.FirstAdmin)
	}
	w2.secretsLeft(nil, fakePassword, "fake pass", strings.TrimPrefix("base64:"+base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32)), "base64:"))
}

// A database that's empty, or isn't a plain file, doesn't count: the app
// hasn't made its account in it.
func TestOnlyARealDatabaseKeepsThePasswordOut(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	db := filepath.Join(dir, "database.sqlite")
	for name, make := range map[string]func(){
		"empty":     func() { must(t, os.WriteFile(db, nil, 0o644)) },
		"a folder":  func() { must(t, os.Mkdir(db, 0o755)) },
		"a link":    func() { must(t, os.WriteFile(db+".real", []byte("x"), 0o644)); must(t, os.Symlink(db+".real", db)) },
		"not there": func() {},
	} {
		os.RemoveAll(db)
		make()
		if r := w.speedtestReview(); !r.FirstAdmin.Ask {
			t.Errorf("%s: no password asked", name)
		}
	}
	os.RemoveAll(db)
	must(t, os.WriteFile(db, []byte("SQLite format 3\x00"), 0o644))
	if r := w.speedtestReview(); r.FirstAdmin.Ask {
		t.Error("a database: the password asked again")
	}
}

// envQuote's form, as compose reads it back.
func TestEnvQuote(t *testing.T) {
	for in, want := range map[string]string{
		"plain-password":     `"plain-password"`,
		`with "quotes"`:      `"with \"quotes\""`,
		`a $VAR and ${X}`:    `"a \$VAR and \${X}"`,
		`back\slash\`:        `"back\\slash\\"`,
		`it's # not a note`:  `"it's # not a note"`,
		`\$\"`:               `"\\\$\\\""`,
		" spaces both ends ": `" spaces both ends "`,
	} {
		if got := envQuote(in); got != want {
			t.Errorf("envQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// With STORE_COMPOSE naming Docker (with the compose plugin), the real
// compose reads each password back from the .env exactly, as the
// container's ADMIN_PASSWORD. "docker compose config" needs no daemon.
func TestComposeReadsTheTypedPasswordBackExactly(t *testing.T) {
	docker := os.Getenv("STORE_COMPOSE")
	if docker == "" {
		t.Skip("set STORE_COMPOSE to the docker binary to read the .env with the real compose")
	}
	passwords := []string{fakePassword, `a\b"c$d $$ ${X} \\ end\`, `it's 'q' \'x\' #hash # sp`, `\$\"\n\0\t end`, " lead and trail ", "$", "üñí€ 中文 fake", `'abc'x`, `\`, `x\`, `$$$${A:-b}`}
	dir := t.TempDir()
	var env, compose strings.Builder
	compose.WriteString("name: t\nservices:\n  a:\n    image: \"example.org/fake\"\n    environment:\n")
	for i, p := range passwords {
		env.WriteString("P" + string(rune('A'+i)) + "=" + envQuote(p) + "\n")
		compose.WriteString("      P" + string(rune('A'+i)) + ": \"${P" + string(rune('A'+i)) + "}\"\n")
	}
	must(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(env.String()), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(compose.String()), 0o600))
	cmd := exec.Command(docker, "compose", "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json")
	cmd.Stderr = nil
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker compose config: %v", err)
	}
	var got struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	must(t, json.Unmarshal(out, &got))
	for i, p := range passwords {
		// compose config prints a $ as $$, so its output reads as a compose
		// file again; the container gets one.
		v := strings.ReplaceAll(got.Services["a"].Environment["P"+string(rune('A'+i))], "$$", "$")
		if v != p {
			t.Errorf("%q came back as %q", p, v)
		}
	}
}

// ---- the tile key -------------------------------------------------------------

func (w *world) installedSpeedtest() {
	w.t.Helper()
	w.e.Rand = fixedRand(0x11)
	if op, err := w.installSpeedtest(fakePassword); err != nil || op.State != "done" {
		w.t.Fatalf("install: %v %+v", err, op)
	}
}

func (w *world) record(id string) Record {
	w.t.Helper()
	var r Record
	b, err := os.ReadFile(w.path("apps/" + id + "/store.json"))
	must(w.t, err)
	must(w.t, json.Unmarshal(b, &r))
	return r
}

func TestSavingTheTileKey(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	ups := w.run.upCount
	by := Who{Via: "page", UID: 990, Name: "tester"}
	var started string
	op, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, by, func(id string) { started = id })
	if err != nil || op.State != "done" || op.Kind != "tilekey" || started != op.ID || op.By != by {
		t.Fatalf("save: %v %+v", err, op)
	}
	if !strings.HasSuffix(op.ID, "-tilekey-speedtest-tracker") {
		t.Errorf("op ID %s", op.ID)
	}
	env, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env"))
	if !strings.Contains(string(env), "\nSTORE_TILE_KEY="+fakeTileKey+"\n") || !strings.Contains(string(env), "APP_KEY="+fixedKey+"\n") {
		t.Fatalf(".env:\n%s", env)
	}
	compose, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml"))
	for _, want := range []string{`homepage.widget.type: "speedtest"`, `homepage.widget.version: "2"`, `homepage.widget.key: "${STORE_TILE_KEY}"`, `homepage.widget.url: "http://speedtest-tracker:80"`} {
		if !strings.Contains(string(compose), want) {
			t.Errorf("compose lacks %s", want)
		}
	}
	if !w.record("speedtest-tracker").Tile || w.run.upCount != ups+1 || w.probe.keyCalls != 2 {
		t.Errorf("tile %v, ups %d, key checks %d", w.record("speedtest-tracker").Tile, w.run.upCount-ups, w.probe.keyCalls)
	}
	var names []string
	for _, s := range op.Steps {
		names = append(names, s.Name)
	}
	if strings.Join(names, "\n") != strings.Join([]string{
		"The key opens Speedtest Tracker's API: /api/v1/results",
		"Saved the tile key in apps/speedtest-tracker/.env (not shown)",
		"Wrote apps/speedtest-tracker/compose.yaml with the tile's widget",
		"Restarted container speedtest-tracker with the tile's key",
		"Health check passed: 127.0.0.1:8765/api/healthcheck",
		"Tile numbers on: Run the server / Speedtest Tracker (the key opens /api/v1/results)",
	}, "\n") {
		t.Errorf("steps:\n%s", strings.Join(names, "\n"))
	}
	// Another key later: the .env changes, the compose file doesn't.
	other := "8|fakefakefakefakefakefakefakefakefake0002"
	w.probe.keyOK = other
	if op, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", other, by, nil); err != nil || op.State != "done" || len(op.Steps) != 5 {
		t.Fatalf("a second key: %v %+v", err, op)
	}
	env, _ = os.ReadFile(w.path("apps/speedtest-tracker/.env"))
	if strings.Count(string(env), "STORE_TILE_KEY=") != 1 || !strings.Contains(string(env), "STORE_TILE_KEY="+other) {
		t.Fatalf(".env:\n%s", env)
	}
	w.secretsLeft(nil, fakeTileKey, other, fakePassword, strings.TrimPrefix(fixedKey, "base64:"))
}

// A key the app refuses changes nothing: the op checks it first.
func TestATileKeyTheAppRefusesChangesNothing(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	before := w.snapshot()
	ups := w.run.upCount
	op, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", "9|fakefakefakefakefakefakefakefakefakewrong", Root, nil)
	if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "refused the key (401)") {
		t.Fatalf("%v %+v", err, op)
	}
	if w.snapshot() != before || w.run.upCount != ups || w.probe.keyCalls != 1 {
		t.Fatalf("something changed: ups %d, key checks %d", w.run.upCount-ups, w.probe.keyCalls)
	}
	w.secretsLeft(nil, "9|fakefakefakefakefakefakefakefakefakewrong")
}

// A failure after the files changed puts them back and brings the
// container up again with them.
func TestATileKeyFailureAfterTheRestartPutsItAllBack(t *testing.T) {
	for name, breakIt := range map[string]func(w *world){
		"the restart fails": func(w *world) { w.run.fail["up -d"] = errors.New("no space left"); w.run.failOnce["up -d"] = true },
		"no health after":   func(w *world) { w.probe.healthErr = errors.New("connection refused") },
		"the key fails after": func(w *world) {
			w.probe.onKey = func(n int, _ string) error {
				if n == 1 {
					return nil
				}
				return &KeyRefused{Status: 403}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.installedSpeedtest()
			before := w.snapshot()
			ups := w.run.upCount
			breakIt(w)
			op, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, Root, nil)
			if err == nil || op.State != "rolled_back" {
				t.Fatalf("%v %+v", err, op)
			}
			if got := w.snapshot(); got != before {
				t.Fatalf("not put back:\n%s\nwant:\n%s", got, before)
			}
			if last := op.Undo[0]; last.Kind != "compose_up" || !last.Done {
				t.Errorf("the container wasn't brought up again last: %+v", op.Undo)
			}
			if w.run.upCount < ups+1 {
				t.Errorf("no up after the put-back")
			}
		})
	}
}

func TestATileKeyIsRefusedWhereItCantGo(t *testing.T) {
	w := newWorld(t)
	for name, c := range map[string]struct{ app, key, says string }{
		"not installed":        {"speedtest-tracker", fakeTileKey, "isn't installed"},
		"Bazarr reads its own": {"bazarr", fakeTileKey, "takes no typed key"},
		"not in the catalog":   {"nope", fakeTileKey, "isn't in the Store's catalog"},
		"a key with a space":   {"speedtest-tracker", "fake key with a space", "16 to 256"},
		"a short key":          {"speedtest-tracker", "short", "16 to 256"},
	} {
		if _, err := w.e.SaveTileKey(context.Background(), c.app, c.key, Root, nil); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: the refusal quotes the key", name)
		}
	}
	if ops, _ := w.e.ops(); len(ops) != 0 {
		t.Errorf("%d ops journaled", len(ops))
	}
	if _, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, Who{Via: "page", UID: 990}, nil); err == nil {
		t.Error("a page op without a name")
	}
	w.e.mu.Lock()
	_, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, Root, nil)
	w.e.mu.Unlock()
	if !errors.Is(err, ErrBusy) {
		t.Errorf("one at a time: %v", err)
	}
}

// A crash during the op is put back at the engine's next start, like an
// install's.
func TestRecoverAfterACrashDuringTheTileKey(t *testing.T) {
	for _, at := range []string{"Saved the tile key", "Wrote apps/speedtest-tracker/compose.yaml", "Restarted container", "Tile numbers on"} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			w.installedSpeedtest()
			before := w.snapshot()
			w.e.crash = func(step string) bool { return strings.HasPrefix(step, at) }
			if _, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, Root, nil); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			w.e.crash = nil
			if errs := w.e.Recover(context.Background()); len(errs) != 0 {
				t.Fatalf("recover: %v", errs)
			}
			if got := w.snapshot(); got != before {
				t.Fatalf("not put back:\n%s\nwant:\n%s", got, before)
			}
		})
	}
}

// An install on a .env that kept a tile key turns the tile on at once, if
// the key still opens the app's API; if not, it warns and leaves the tile
// off.
func TestAReinstallUsesTheKeptTileKey(t *testing.T) {
	w := newWorld(t)
	w.installedSpeedtest()
	if _, err := w.e.SaveTileKey(context.Background(), "speedtest-tracker", fakeTileKey, Root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	r := w.speedtestReview()
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, "/.env") && !strings.Contains(f.Note, "STORE_TILE_KEY: the tile's key, kept from before") {
			t.Errorf(".env's note: %s", f.Note)
		}
	}
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err != nil || op.State != "done" || !w.record("speedtest-tracker").Tile || len(op.Warnings) != 0 {
		t.Fatalf("reinstall: %v %+v", err, op)
	}
	if compose, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml")); !strings.Contains(string(compose), "homepage.widget.key") {
		t.Fatal("no widget after a reinstall with a kept key")
	}
	// The key was revoked in the app since: a warning, and no tile.
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	w.probe.keyOK = "another-key-entirely-0123456789"
	r = w.speedtestReview()
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err != nil || op.State != "done" || w.record("speedtest-tracker").Tile || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "save a new one on its Store page") {
		t.Fatalf("a revoked key: %v %+v", err, op)
	}
	w.secretsLeft(nil, fakeTileKey)
}

// snapshot is every file under the stack and app data, with its content and
// mode, for "nothing changed".
func (w *world) snapshot() string {
	var b strings.Builder
	for _, base := range []string{w.stack, w.appdata} {
		_ = filepath.Walk(base, func(p string, fi os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(w.root, p)
			b.WriteString(rel + " " + fi.Mode().String())
			if fi.Mode().IsRegular() {
				c, _ := os.ReadFile(p)
				b.WriteString(" " + string(c))
			}
			b.WriteString("\n")
			return nil
		})
	}
	return b.String()
}
