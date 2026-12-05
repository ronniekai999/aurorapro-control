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
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// Speedtest Tracker (step 3.1): a key the engine generates once and a first
// admin's password typed at install, each in a file of the app's secrets
// folder that its container reads through LinuxServer's FILE__ variables
// (the password's for its first start only); and a tile key typed on the
// Store page, saved by an op of its own into its .env. None of the three is
// ever in a review, a log line, the journal's record (op.json) or its log
// (op.log), or the compose file (so the container's settings).

const fakePassword = `fake pass "word" $HOME \ end` // obviously fake, with characters a .env or a shell would treat specially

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
// secrets folder, its .env and the journal's file backups: the engine's log
// lines, the journal's records and logs, the review, the compose file.
func (w *world) secretsLeft(review any, secrets ...string) {
	w.t.Helper()
	var places []string
	places = append(places, strings.Join(w.logs, "\n"))
	if b, err := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml")); err == nil {
		places = append(places, string(b))
	}
	places = append(places, w.composesUp...)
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

func (w *world) secret(name string) string {
	w.t.Helper()
	b, err := os.ReadFile(w.path("apps/speedtest-tracker/secrets/" + name))
	if err != nil {
		return ""
	}
	return string(b)
}

func fileChange(r Review, suffix string) (FileChange, bool) {
	for _, f := range r.Files {
		if strings.HasSuffix(f.Path, suffix) {
			return f, true
		}
	}
	return FileChange{}, false
}

func TestSpeedtestsReviewAsksForTheFirstAdminsPasswordOnANewFolder(t *testing.T) {
	w := newWorld(t)
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || r.FirstAdmin.User != "admin@example.com" || r.AppDataKept || r.FirstAdmin.MadeBy != MadeByNone {
		t.Fatalf("first admin: %+v, kept %v", r.FirstAdmin, r.AppDataKept)
	}
	// Its secret files, by name: its key generated, the password typed at
	// install, neither shown; the tile's key in its .env, later.
	for suffix, want := range map[string]string{
		"/secrets/app_key":        "APP_KEY: Speedtest Tracker's key, generated at its first install and never changed after; not shown. Root's alone (0600, in a 0700 folder), mounted read-only into its container, whose FILE__APP_KEY names it.",
		"/secrets/admin_password": "ADMIN_PASSWORD: the first admin's password (admin@example.com), typed at install, not shown. Root's alone (0600), mounted into its container (FILE__ADMIN_PASSWORD) for its first start only",
		"/.env":                   "STORE_TILE_KEY: the tile's key, added later, when you save its Tile key on its Store page; not shown.",
	} {
		f, ok := fileChange(r, suffix)
		if !ok || f.Action != "new" || len(f.Lines) != 0 || !strings.Contains(f.Note, want) {
			t.Errorf("%s: %+v", suffix, f)
		}
	}
	// The compose file as it ends up: no password's file; its note says the
	// first start has it.
	compose, _ := fileChange(r, "/compose.yaml")
	if all := strings.Join(compose.Lines, "\n"); strings.Contains(all, "ADMIN_PASSWORD") || !strings.Contains(all, `FILE__APP_KEY: "/run/store-secrets/app_key"`) ||
		!strings.Contains(compose.Note, "Its first start also has FILE__ADMIN_PASSWORD") {
		t.Errorf("compose: %s\n%s", compose.Note, all)
	}
	// Its network: only for the tile, as its review says.
	said := false
	for _, risk := range r.Risks {
		said = said || strings.Contains(risk, "only so the dashboard (Homepage) can reach its tile's numbers by its name")
	}
	if !said {
		t.Errorf("the review doesn't say why it joins the stack's network: %q", r.Risks)
	}
}

func TestSpeedtestsInstallWritesItsKeyAndPasswordIntoItsSecretsFolderOnly(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	r := w.speedtestReview()
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	// One value a file, no line break (LinuxServer's FILE__ keeps one).
	if w.secret("app_key") != fixedKey || w.secret("admin_password") != fakePassword {
		t.Fatal("the secret files don't hold the key and the password as they are")
	}
	for name, mode := range map[string]os.FileMode{"secrets": 0o700, "secrets/app_key": 0o600, "secrets/admin_password": 0o600, ".env": 0o600} {
		if fi, err := os.Stat(w.path("apps/speedtest-tracker/" + name)); err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v", name, err)
		}
	}
	if env, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env")); string(env) != "# Speedtest Tracker's secrets, written by the Store. Kept when it's removed.\n" {
		t.Errorf(".env:\n%s", env)
	}
	if op.Admin != "typed" {
		t.Errorf("the op says the admin was %q", op.Admin)
	}
	var names []string
	for _, s := range op.Steps {
		names = append(names, s.Name)
	}
	all := strings.Join(names, "\n")
	if !strings.Contains(all, "Wrote apps/speedtest-tracker/secrets/: app_key generated, admin_password as typed (not shown)") ||
		!strings.HasSuffix(all, "Started container speedtest-tracker again without its first admin's password (it said its admin is made)") {
		t.Errorf("steps:\n%s", all)
	}
	// Its first start had the password's file; the container it runs now
	// doesn't: the compose file names neither its value nor its file.
	if len(w.composesUp) != 2 || !strings.Contains(w.composesUp[0], `FILE__ADMIN_PASSWORD: "/run/store-secrets/admin_password"`) ||
		!strings.Contains(w.composesUp[0], "/apps/speedtest-tracker/secrets/admin_password\"\n        target: \"/run/store-secrets/admin_password\"\n        read_only: true\n        bind:\n          create_host_path: false") {
		t.Fatalf("the first start's compose file:\n%v", w.composesUp)
	}
	final, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml"))
	if strings.Contains(string(final), "admin_password") || strings.Contains(string(final), "ADMIN_PASSWORD") || !strings.Contains(string(final), `FILE__APP_KEY: "/run/store-secrets/app_key"`) {
		t.Errorf("the compose file it runs on:\n%s", final)
	}
	// The tile waits for its key: no widget labels yet, no warning.
	if strings.Contains(string(final), "homepage.widget") || len(op.Warnings) != 0 {
		t.Errorf("the tile is on without a key, or warned: %v", op.Warnings)
	}
	w.secretsLeft(r, fixedKey, strings.TrimPrefix(fixedKey, "base64:"), fakePassword, "fake pass")
}

// The key is the first install's for ever: an undo keeps the secrets folder
// and the .env, and an install on the kept folder (its database there)
// neither makes a new key nor asks for a password.
func TestSpeedtestsKeyAndPasswordAreKeptOverAnUndoAndReinstall(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	if op, err := w.installSpeedtest(fakePassword); err != nil {
		t.Fatalf("install: %v %+v", err, op)
	}
	before := w.secretsSnapshot()
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	if w.secretsSnapshot() != before {
		t.Fatal("the undo changed the secrets folder or the .env")
	}
	w.e.Rand = noRand{t}
	r := w.speedtestReview()
	// Its first install made the database, so the login is the Store's.
	if r.FirstAdmin == nil || r.FirstAdmin.Ask || !r.AppDataKept || r.FirstAdmin.MadeBy != MadeByLast {
		t.Fatalf("the reinstall's review: %+v kept %v", r.FirstAdmin, r.AppDataKept)
	}
	if f, _ := fileChange(r, "/secrets/app_key"); f.Action != "keep" || !strings.Contains(f.Note, "kept as it is") {
		t.Errorf("app_key: %+v", f)
	}
	if f, _ := fileChange(r, "/secrets/admin_password"); f.Action != "keep" || !strings.Contains(f.Note, "not mounted") {
		t.Errorf("admin_password: %+v", f)
	}
	compose, _ := fileChange(r, "/compose.yaml")
	if strings.Contains(compose.Note, "first start") {
		t.Errorf("a kept folder's first start: %s", compose.Note)
	}
	// A password now is refused: the account is there.
	if _, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil); err == nil || !strings.Contains(err.Error(), "takes no password") {
		t.Fatalf("a password on a kept folder: %v", err)
	}
	ups := len(w.composesUp)
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err != nil || op.State != "done" || op.Admin != "kept" || op.AdminMadeBy != MadeByLast || w.e.AdminOther("speedtest-tracker") {
		t.Fatalf("reinstall: %v %+v", err, op)
	}
	if w.secretsSnapshot() != before {
		t.Fatal("the reinstall changed the secrets folder or the .env")
	}
	if len(w.composesUp) != ups+1 || strings.Contains(w.composesUp[ups], "admin_password") {
		t.Errorf("a kept folder's start mounted the password's file, or started twice: %d", len(w.composesUp)-ups)
	}
}

// A kept .env without a key (written before the app had one) gets a key
// file, and keeps everything else.
func TestAKeptEnvWithoutAKeyGetsOne(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	must(t, os.MkdirAll(w.path("apps/speedtest-tracker"), 0o755))
	must(t, os.WriteFile(w.path("apps/speedtest-tracker/.env"), []byte("# old\nSTORE_TILE_KEY="+fakeTileKey+"\n"), 0o600))
	if op, err := w.installSpeedtest(fakePassword); err != nil {
		t.Fatalf("install: %v %+v", err, op)
	}
	if b, _ := os.ReadFile(w.path("apps/speedtest-tracker/.env")); string(b) != "# old\nSTORE_TILE_KEY="+fakeTileKey+"\n" || w.secret("app_key") != fixedKey {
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
// review asks for the password again, and its key, which nothing used, is
// put back with the rest. One that failed after its first start keeps the
// key the database was made with (L2), and the next install uses it.
func TestAFailedFirstInstallKeepsTheKeyOnlyOnceTheDatabaseIsMade(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	w.run.fail["pull"] = errors.New("registry down")
	w.run.failOnce["pull"] = true
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || op.DatabaseLeft || !strings.HasSuffix(err.Error(), "(everything was put back)") {
		t.Fatalf("install: %v %+v", err, op)
	}
	if w.exists(w.path("apps/speedtest-tracker")) || !w.exists(filepath.Join(w.appdata, "speedtest-tracker")) {
		t.Fatalf("after the put-back: %v", w.tree())
	}
	r := w.speedtestReview()
	if !r.AppDataKept || r.FirstAdmin == nil || !r.FirstAdmin.Ask {
		t.Fatalf("the next review: kept %v, %+v", r.AppDataKept, r.FirstAdmin)
	}

	w2 := newWorld(t)
	w2.e.Rand = fixedRand(0x22)
	w2.probe.addrErr = errors.New("no certificate yet")
	// Put back after its app said its admin is made: the database stays, with
	// that admin, which has this install's password.
	if op, err := w2.installSpeedtest(fakePassword); err == nil || op.State != "rolled_back" || !op.AdminMade || !op.DatabaseLeft {
		t.Fatalf("install: %v %+v", err, op)
	}
	key := "base64:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	if w2.secret("app_key") != key || w2.exists(w2.path("apps/speedtest-tracker/secrets/admin_password")) ||
		w2.exists(w2.path("apps/speedtest-tracker/.env")) || w2.exists(w2.path("apps/speedtest-tracker/compose.yaml")) {
		t.Fatalf("after a failure past the first start: %v", w2.tree())
	}
	saw := false
	for _, l := range w2.logs {
		saw = saw || strings.Contains(l, "✓ kept "+w2.path("apps/speedtest-tracker/secrets/app_key")+": speedtest-tracker made its database with it")
	}
	if !saw {
		t.Errorf("the put-back doesn't say it kept the key: %q", w2.logs)
	}
	// Its secrets folder (holding the kept key) and app folder stay, and the
	// log says so: never that they were removed.
	for _, d := range []string{"apps/speedtest-tracker/secrets", "apps/speedtest-tracker"} {
		kept, removed := false, false
		for _, l := range w2.logs {
			kept = kept || strings.Contains(l, "✓ kept "+w2.path(d)+": it isn't empty")
			removed = removed || strings.HasSuffix(l, "✓ remove dir "+w2.path(d))
		}
		if !kept || removed {
			t.Errorf("%s: logged as kept %v, as removed %v: %q", d, kept, removed, w2.logs)
		}
	}
	r = w2.speedtestReview()
	if r.FirstAdmin == nil || r.FirstAdmin.Ask || r.FirstAdmin.MadeBy != MadeByLast {
		t.Fatalf("after a failure past the first start: %+v", r.FirstAdmin)
	}
	w2.probe.addrErr = nil
	w2.e.Rand = noRand{t}
	if op, err := w2.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil); err != nil || op.State != "done" || w2.secret("app_key") != key {
		t.Fatalf("the next install: %v %+v", err, op)
	}
	w2.secretsLeft(nil, fakePassword, "fake pass", strings.TrimPrefix(key, "base64:"))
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
	// A real database alone isn't enough either: no install the journal
	// records made its admin in it, so the password is asked again and the
	// review says why. (One an install made keeps it out: the undo and
	// reinstall tests.)
	os.RemoveAll(db)
	must(t, os.WriteFile(db, []byte("SQLite format 3\x00"), 0o644))
	r := w.speedtestReview()
	if !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Errorf("a database no install made: %+v", r.FirstAdmin)
	}
	said := false
	for _, n := range r.Notes {
		said = said || strings.Contains(n, "records don't show its admin was made in")
	}
	if !said {
		t.Errorf("the review doesn't say why it asks again: %q", r.Notes)
	}
}

// A first start stopped before it answers can leave a database without its
// admin (stopped before the migration that makes it). The next review asks
// for the password again: started without it, the app would make its admin
// with its default password. One whose app said its admin is made, after it
// answered, has it, and the next review doesn't ask (the failed first
// install test above).
func TestAFirstStartThatNeverAnsweredIsAskedAgain(t *testing.T) {
	w := newWorld(t)
	w.probe.healthErr = errors.New("still migrating")
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || op.AdminMade {
		t.Fatalf("install: %v %+v", err, op)
	}
	if _, err := os.Lstat(filepath.Join(w.appdata, "speedtest-tracker", "database.sqlite")); err != nil {
		t.Fatalf("the test needs the first start's database left behind: %v", err)
	}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("the next review must ask for the password again: %+v", r.FirstAdmin)
	}
	w.probe.healthErr = nil
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" || op.Admin != "typed" || !op.AdminMade {
		t.Fatalf("the next install: %v %+v", err, op)
	}
	w.secretsLeft(nil, fakePassword, "fake pass")
}

// An app whose first start doesn't make its database isn't left running on
// a password it would read later: the install fails and is put back.
func TestAnInstallWhoseFirstStartMadeNoDatabaseIsPutBack(t *testing.T) {
	w := newWorld(t)
	w.run.onUp = func() {} // starts, answers, makes nothing
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || !strings.Contains(op.Error, "its database") || op.AdminMade || op.DatabaseLeft {
		t.Fatalf("%v %+v", err, op)
	}
}

// speedtestMadeCheck is the command the engine runs in Speedtest Tracker's
// container to learn that its first admin is made.
const speedtestMadeCheck = "docker exec speedtest-tracker /usr/bin/with-contenv s6-setuidgid abc php /app/www/artisan migrate:status --pending=1 --no-ansi"

// madeChecks says where the runner saw the first-admin check, and where it
// saw starts ("up -d"), by their place among its commands.
func (w *world) madeChecks() (checks, starts []int) {
	w.run.mu.Lock()
	defer w.run.mu.Unlock()
	for i, c := range w.run.calls {
		switch {
		case c == speedtestMadeCheck:
			checks = append(checks, i)
		case strings.HasSuffix(c, " up -d"):
			starts = append(starts, i)
		}
	}
	return checks, starts
}

// The first admin is made only once the app says so: checked once, in its
// container, after its first start (with the password) answers and before
// the start without the password; the install records it (AdminMade). A
// reinstall that finds the admin there gave no password, so checks nothing.
func TestTheFirstAdminIsCheckedInItsContainerBeforeThePasswordGoes(t *testing.T) {
	w := newWorld(t)
	answered := -1 // how many commands had run when the first start first answered
	w.probe.onHealth = func(int) error {
		if answered < 0 {
			w.run.mu.Lock()
			answered = len(w.run.calls)
			w.run.mu.Unlock()
		}
		return nil
	}
	op, err := w.installSpeedtest(fakePassword)
	if err != nil || op.State != "done" || !op.AdminMade {
		t.Fatalf("install: %v %+v", err, op)
	}
	checks, starts := w.madeChecks()
	if len(checks) != 1 || len(starts) != 2 || !(starts[0] < answered && answered <= checks[0] && checks[0] < starts[1]) {
		t.Fatalf("the check must run once, after the first start answers and before the start without the password: checks at %v, starts at %v, answered after %d commands", checks, starts, answered)
	}
	// And before its route goes live: the address only answers for an app
	// that said its admin is made.
	route := -1
	w.run.mu.Lock()
	for i, c := range w.run.calls {
		if route < 0 && strings.Contains(c, "caddy reload") {
			route = i
		}
	}
	w.run.mu.Unlock()
	if route < 0 || route < checks[0] {
		t.Fatalf("the route went live (command %d) before the check (command %d)", route, checks[0])
	}
	stepped := false
	for _, st := range op.Steps {
		stepped = stepped || st.Name == "Its first admin is made (checked in its container)"
	}
	if !stepped {
		t.Errorf("no step says the admin is made: %+v", op.Steps)
	}
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	r := w.speedtestReview()
	if op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil); err != nil || op.Admin != "kept" {
		t.Fatalf("reinstall: %v %+v", err, op)
	}
	if checks, _ := w.madeChecks(); len(checks) != 1 {
		t.Errorf("a reinstall that kept the admin checked again: %v", checks)
	}
}

// A first start that answers while the app doesn't say its admin is made (a
// migration failed, and LinuxServer's start-up step started the web server
// anyway) is put back before anything starts it without the password, which
// would make the admin with the app's default one. The next review asks for
// the password again, and an install whose check passes is done.
func TestAFirstStartWhoseAppDoesntSayItsAdminIsMadeIsPutBack(t *testing.T) {
	w := newWorld(t)
	w.run.fail = map[string]error{"migrate:status": errors.New("exit status 1")}
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || op.AdminMade || !strings.Contains(op.Error, "doesn't say its first admin is made") {
		t.Fatalf("install: %v %+v", err, op)
	}
	if checks, starts := w.madeChecks(); len(checks) != 1 || len(starts) != 1 {
		t.Fatalf("checked %d times, started %d times: once each, never without the password", len(checks), len(starts))
	}
	if _, err := os.Lstat(filepath.Join(w.appdata, "speedtest-tracker", "database.sqlite")); err != nil {
		t.Fatalf("the test needs the first start's database left behind: %v", err)
	}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByLast || !op.DatabaseLeft {
		t.Fatalf("the next review must ask for the password again: %+v", r.FirstAdmin)
	}
	// Asked again, over the database already there: the check still decides,
	// once, and a failing one puts this install back after its one start too.
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err == nil || op.State != "rolled_back" || op.AdminMade || !op.AdminAgain || !strings.Contains(op.Error, "doesn't say its first admin is made") ||
		strings.Contains(op.Error, "password typed") {
		t.Fatalf("an install asked again whose check fails (its error can't say which password an admin there has): %v %+v", err, op)
	}
	if checks, starts := w.madeChecks(); len(checks) != 2 || len(starts) != 2 {
		t.Fatalf("checked %d times, started %d times over both installs: once each per install", len(checks), len(starts))
	}
	// That install ran over the first one's database: a Store install's.
	if r = w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByStore || !op.DatabaseLeft || op.AdminMadeBy != MadeByLast {
		t.Fatalf("the review after it must still ask again: %+v", r.FirstAdmin)
	}
	delete(w.run.fail, "migrate:status")
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" || op.Admin != "typed" || !op.AdminMade || !op.AdminAgain || op.AdminMadeBy != MadeByStore || op.DatabaseLeft {
		t.Fatalf("the next install: %v %+v", err, op)
	}
	if checks, _ := w.madeChecks(); len(checks) != 3 {
		t.Fatalf("the install asked again that passed checked %d times in all, want once more", len(checks))
	}
	w.secretsLeft(nil, fakePassword, "fake pass")
}

// A first start that answers with its database still empty is put back
// there and then, before its check and before anything starts it without
// the password, even when the database fills in later (by the address
// check, here): the database was checked again only after the route and the
// address, and the check skipped, so the app was started without the
// password and the install finished with no word from it.
func TestAFirstStartThatAnswersWithAnEmptyDatabaseIsPutBackAtOnce(t *testing.T) {
	w := newWorld(t)
	db := filepath.Join(w.appdata, "speedtest-tracker", "database.sqlite")
	w.run.onUp = func() {
		_ = os.MkdirAll(filepath.Dir(db), 0o755)
		_ = os.WriteFile(db, nil, 0o644) // LinuxServer's start-up step touches it empty
	}
	w.probe.onAddress = func() { _ = os.WriteFile(db, []byte("SQLite format 3\x00 (late)"), 0o644) }
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || op.AdminMade || !strings.Contains(op.Error, "its database") || op.DatabaseLeft {
		t.Fatalf("install: %v %+v", err, op)
	}
	if checks, starts := w.madeChecks(); len(checks) != 0 || len(starts) != 1 || len(w.probe.addrHosts) != 0 {
		t.Fatalf("checks %v, starts %v, address checks %v: it must stop after the one start, before the route", checks, starts, w.probe.addrHosts)
	}
}

// An install the 3.3 engine recorded with "admin_made" (set on its health
// check alone) doesn't vouch for its database, put back or finished: the
// next review asks for the password again.
func TestAnAdminMadeFromThe33EngineDoesntVouch(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("SQLite format 3\x00"), 0o644))
	op := filepath.Join(w.e.journalDir(), "20261129T220000000000000-install-speedtest-tracker")
	must(t, os.MkdirAll(op, 0o700))
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte(`{"id":"20261129T220000000000000-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"rolled_back","admin":"typed","admin_made":true,"steps":[],"undo":[]}`), 0o600))
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("a put-back install with the 3.3 engine's admin_made: %+v", r.FirstAdmin)
	}
	done := filepath.Join(w.e.journalDir(), "20261129T230000000000000-install-speedtest-tracker")
	must(t, os.MkdirAll(done, 0o700))
	must(t, os.WriteFile(filepath.Join(done, "op.json"), []byte(`{"id":"20261129T230000000000000-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","admin_made":true,"steps":[],"undo":[]}`), 0o600))
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("a finished install with the 3.3 engine's admin_made: %+v", r.FirstAdmin)
	}
}

// An install that asked again over a database already there says so on its
// op (AdminAgain, for the done screen); one over a new folder doesn't.
func TestAnInstallThatAskedAgainSaysSo(t *testing.T) {
	w := newWorld(t)
	w.run.fail = map[string]error{"migrate:status": errors.New("exit status 1")}
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.AdminAgain {
		t.Fatalf("a first install over a new folder: %v %+v", err, op)
	}
	delete(w.run.fail, "migrate:status")
	op, err = w.installSpeedtest(fakePassword)
	if err != nil || op.State != "done" || op.Admin != "typed" || !op.AdminAgain {
		t.Fatalf("the install asked again: %v %+v", err, op)
	}
}

// A crash after the first start answers but before the app's check is put
// back by the restarted engine, and the next review asks for the password
// again; one after the app's word was saved (but before its step) is put
// back too, and that op still vouches: the next review asks for none.
func TestACrashAroundTheFirstAdminsCheck(t *testing.T) {
	for at, ask := range map[string]bool{
		"Health check passed":     true,
		"Its first admin is made": false,
	} {
		t.Run(at, func(t *testing.T) {
			w := newWorld(t)
			w.e.crash = func(step string) bool { return strings.HasPrefix(step, at) }
			if _, err := w.installSpeedtest(fakePassword); !errors.Is(err, errCrash) {
				t.Fatalf("no crash: %v", err)
			}
			w.e.crash = nil
			if errs := w.e.Recover(context.Background()); len(errs) != 0 {
				t.Fatal(errs)
			}
			if w.exists(w.path("apps/speedtest-tracker/compose.yaml")) || w.exists(w.path("caddy-apps/speedtest-tracker.caddy")) {
				t.Fatalf("not put back: %v", w.tree())
			}
			if _, starts := w.madeChecks(); len(starts) != 1 {
				t.Fatalf("started %d times: never without the password", len(starts))
			}
			// The restarted engine's put-back left its database, made at
			// its first start, so the review knows what made it.
			r := w.speedtestReview()
			if r.FirstAdmin == nil || r.FirstAdmin.Ask != ask || r.FirstAdmin.Again != ask || r.FirstAdmin.MadeBy != MadeByLast {
				t.Fatalf("the next review: %+v, want asked %v", r.FirstAdmin, ask)
			}
			if ops, err := w.e.ops(); err != nil || len(ops) != 1 || !ops[0].DatabaseLeft {
				t.Fatalf("the put-back didn't record its database left: %v %+v", err, ops)
			}
		})
	}
}

// A first install whose app doesn't say its first admin is made leaves the
// database its first start made (the Store never deletes app data), and the
// key it made with it: its error, its log and its op say so, and that an
// admin in it has the password typed for it (its users migration runs
// first). The next review asks again and says the same of that install.
// (The S3.4 review's low 2.)
func TestAFailedCheckSaysItsDatabaseStaysWithThePasswordTypedThen(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	w.run.fail = map[string]error{"migrate:status": errors.New("exit status 1")}
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || op.AdminMade || op.AdminAgain || !op.DatabaseLeft || op.AdminMadeBy != MadeByNone ||
		!strings.HasSuffix(err.Error(), "(everything was put back but what its log says is kept)") {
		t.Fatalf("install: %v %+v", err, op)
	}
	for _, want := range []string{"doesn't say its first admin is made", "Its database stays in its settings folder, with its key",
		"if Speedtest Tracker made its first admin in it, that's admin@example.com with the password typed for this install, and it keeps that account"} {
		if !strings.Contains(op.Error, want) {
			t.Errorf("its error doesn't say %q: %s", want, op.Error)
		}
	}
	db := filepath.Join(w.appdata, "speedtest-tracker", "database.sqlite")
	if !w.exists(db) || w.secret("app_key") != fixedKey || w.exists(w.path("apps/speedtest-tracker/secrets/admin_password")) {
		t.Fatalf("after the put-back: %v", w.tree())
	}
	if !contains(w.logs, "✓ kept "+db+": this install's first start made it, with the password typed for it (the Store never deletes app data)") {
		t.Errorf("the put-back doesn't say it kept the database: %q", w.logs)
	}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByLast {
		t.Fatalf("the next review: %+v", r.FirstAdmin)
	}
	said := false
	for _, n := range r.Notes {
		said = said || strings.Contains(n, "the first start of the last install that asked for its first admin's password made") &&
			strings.Contains(n, "that's admin@example.com with the password typed for that install: it keeps that account and doesn't use this one")
	}
	if !said {
		t.Errorf("the review doesn't say whose password an admin there has: %q", r.Notes)
	}
	w.secretsLeft(r, fakePassword, "fake pass", strings.TrimPrefix(fixedKey, "base64:"))
}

// A put-back install that typed the password says nothing of a database when
// its first start never began, even over one already there (a failed pull):
// the database is as it was.
func TestADatabaseAnInstallNeverStartedOverIsntLeftByIt(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("SQLite format 3\x00 (from elsewhere)"), 0o644))
	w.run.fail["pull"] = errors.New("registry down")
	op, err := w.installSpeedtest(fakePassword)
	if err == nil || op.State != "rolled_back" || !op.AdminAgain || op.DatabaseLeft {
		t.Fatalf("install: %v %+v", err, op)
	}
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || r.FirstAdmin.MadeBy != MadeByUnknown {
		t.Fatalf("the next review: %+v", r.FirstAdmin)
	}
}

// A database the Store didn't make (a folder from elsewhere) is asked again
// over; once that install passes, later reviews vouch for its admin, but no
// review, reinstall or Installed list names its login: its admin may be one
// of its own. Its put-back logs it as there before. (The S3.4 review's low 1.)
func TestADatabaseFromElsewhereIsNeverGivenTheStoresLogin(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	db := filepath.Join(dir, "database.sqlite")
	must(t, os.WriteFile(db, []byte("SQLite format 3\x00 (from elsewhere)"), 0o644))
	if w.e.AdminOther("bazarr") || w.e.AdminOther("dozzle") || w.e.AdminOther("nope") {
		t.Error("an app with no first admin of its own, or a users file, may have another")
	}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByUnknown {
		t.Fatalf("a database from elsewhere: %+v", r.FirstAdmin)
	}
	// Its check failing first: the put-back says the database was there.
	w.run.fail = map[string]error{"migrate:status": errors.New("exit status 1")}
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err == nil || !op.DatabaseLeft || !op.AdminAgain || op.AdminMadeBy != MadeByUnknown || strings.Contains(op.Error, "password typed") {
		t.Fatalf("an install over it whose check fails: %v %+v", err, op)
	}
	if !contains(w.logs, "✓ kept "+db+": it was there before this install, whose first start may have run over it with the password typed for it (the Store never deletes app data)") {
		t.Errorf("the put-back: %q", w.logs)
	}
	if r = w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || r.FirstAdmin.MadeBy != MadeByUnknown {
		t.Fatalf("after it: %+v", r.FirstAdmin)
	}
	delete(w.run.fail, "migrate:status")
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" || !op.AdminMade || !op.AdminAgain || op.AdminMadeBy != MadeByUnknown || !w.e.AdminOther("speedtest-tracker") {
		t.Fatalf("an install over it that passes: %v %+v", err, op)
	}
	if _, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil {
		t.Fatal(err)
	}
	// Vouched for, but its login unnamed: on the review, the reinstall's op
	// (for its done screen) and the Installed list.
	r = w.speedtestReview()
	if r.FirstAdmin == nil || r.FirstAdmin.Ask || r.FirstAdmin.MadeBy != MadeByUnknown {
		t.Fatalf("the review after it: %+v", r.FirstAdmin)
	}
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, "", Root, nil)
	if err != nil || op.Admin != "kept" || op.AdminMadeBy != MadeByUnknown || !w.e.AdminOther("speedtest-tracker") {
		t.Fatalf("the reinstall: %v %+v", err, op)
	}
	w.secretsLeft(r, fakePassword, "fake pass")
}

// An installed app whose admin the journal doesn't vouch for (an install
// from before 3.4, or a journal that can't be read) may have another admin
// than its catalog login, as far as the Store can say.
func TestAnUnvouchedAdminMayBeAnother(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("SQLite format 3\x00"), 0o644))
	op := filepath.Join(w.e.journalDir(), "20261129T164547740081060-install-speedtest-tracker")
	must(t, os.MkdirAll(op, 0o700))
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte(`{"id":"20261129T164547740081060-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","steps":[],"undo":[]}`), 0o600))
	if !w.e.AdminOther("speedtest-tracker") {
		t.Error("an install from before 3.4 vouches for its login")
	}
	// 3.4's engine confirmed its admin but recorded no admin_made_by: it
	// can't be told from an install over a database already there.
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte(`{"id":"20261129T164547740081060-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","admin_confirmed":true,"steps":[],"undo":[]}`), 0o600))
	if !w.e.AdminOther("speedtest-tracker") {
		t.Error("a 3.4-style confirmed install names its login")
	}
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte(`{"id":"20261129T164547740081060-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","admin_confirmed":true,"admin_made_by":"none","steps":[],"undo":[]}`), 0o600))
	if w.e.AdminOther("speedtest-tracker") {
		t.Error("a confirmed install that made its database doesn't name its login")
	}
	// The stack's settings unread: it can't tell, so it may be another.
	stackDir := w.e.StackDir
	w.e.StackDir = filepath.Join(w.root, "no-stack-here")
	if !w.e.AdminOther("speedtest-tracker") {
		t.Error("an engine that can't read the stack names its login")
	}
	w.e.StackDir = stackDir
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte("{not json"), 0o600))
	if !w.e.AdminOther("speedtest-tracker") {
		t.Error("an unreadable journal vouches for its login")
	}
}

// An op from an engine before this one (3.3's: no admin_again, and no
// admin_made_by) that this engine puts back is never taken for one whose
// first start made the database there: its put-back claims nothing of the
// database, the next review credits no install with it, and the install
// asked again over it records "unknown", so its done screen keeps the
// warning about the app's default password. A 3.4-style confirmed install,
// which recorded no admin_made_by either, names no login. (#38's review,
// low 1, as the reviewer set it up.)
func TestAnOlderEnginesOpIsNeverTakenForOneThatMadeTheDatabase(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	db := filepath.Join(dir, "database.sqlite")
	must(t, os.WriteFile(db, []byte("SQLite format 3\x00 (there before)"), 0o644))
	const id = "20261129T220000000000000-install-speedtest-tracker"
	opDir := filepath.Join(w.e.journalDir(), id)
	must(t, os.MkdirAll(opDir, 0o700))
	must(t, os.WriteFile(filepath.Join(opDir, "op.json"), []byte(`{"id":"`+id+`","kind":"install","app":"speedtest-tracker","state":"running","admin":"typed","steps":[],"undo":[{"kind":"compose_down","app":"speedtest-tracker"}]}`), 0o600))
	if errs := w.e.Recover(context.Background()); len(errs) != 0 {
		t.Fatal(errs)
	}
	op, ok, err := w.e.OpByID(id)
	if err != nil || !ok || op.State != "rolled_back" || op.DatabaseLeft {
		t.Fatalf("the older op put back: %v %+v", err, op)
	}
	for _, l := range w.logs {
		if strings.Contains(l, db) {
			t.Errorf("the put-back says something of a database it can't tell about: %q", l)
		}
	}
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByUnknown {
		t.Fatalf("the next review: %+v", r.FirstAdmin)
	}
	for _, n := range r.Notes {
		if strings.Contains(n, "the last install") || strings.Contains(n, "an earlier install") {
			t.Errorf("the review credits an install with the database: %q", n)
		}
	}
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" || !op.AdminAgain || op.AdminMadeBy != MadeByUnknown {
		t.Fatalf("the install asked again over it: %v %+v", err, op)
	}

	// 3.4's confirmed install, which recorded no admin_made_by.
	w = newWorld(t)
	must(t, os.MkdirAll(filepath.Join(w.appdata, "speedtest-tracker"), 0o755))
	must(t, os.WriteFile(filepath.Join(w.appdata, "speedtest-tracker", "database.sqlite"), []byte("SQLite format 3\x00"), 0o644))
	opDir = filepath.Join(w.e.journalDir(), id)
	must(t, os.MkdirAll(opDir, 0o700))
	must(t, os.WriteFile(filepath.Join(opDir, "op.json"), []byte(`{"id":"`+id+`","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","admin_confirmed":true,"steps":[],"undo":[]}`), 0o600))
	if r := w.speedtestReview(); r.FirstAdmin == nil || r.FirstAdmin.Ask || r.FirstAdmin.MadeBy != MadeByUnknown || !w.e.AdminOther("speedtest-tracker") {
		t.Fatalf("a 3.4-style confirmed install: %+v", r.FirstAdmin)
	}
}

// An install asked again over a Store install's database and put back
// before its first start leaves that database as its review found it: the
// next review still says a Store install made it (MadeByStore), rather than
// forgetting it. (#38's review, low 2.)
func TestAnInstallThatNeverStartedKeepsWhatMadeTheDatabase(t *testing.T) {
	w := newWorld(t)
	w.run.fail = map[string]error{"migrate:status": errors.New("exit status 1")}
	if op, err := w.installSpeedtest(fakePassword); err == nil || !op.DatabaseLeft || op.AdminMadeBy != MadeByNone {
		t.Fatalf("the first install: %v %+v", err, op)
	}
	delete(w.run.fail, "migrate:status")
	r := w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByLast {
		t.Fatalf("the review after it: %+v", r.FirstAdmin)
	}
	w.run.fail["pull"] = errors.New("registry down")
	w.run.failOnce["pull"] = true
	op, err := w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err == nil || op.State != "rolled_back" || op.DatabaseLeft || op.AdminMadeBy != MadeByLast {
		t.Fatalf("the install asked again that never started: %v %+v", err, op)
	}
	r = w.speedtestReview()
	if r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again || r.FirstAdmin.MadeBy != MadeByStore {
		t.Fatalf("the review after the one that never started: %+v", r.FirstAdmin)
	}
	op, err = w.e.InstallWithPassword(context.Background(), "speedtest-tracker", speedtestDefaults(), r.Hash, fakePassword, Root, nil)
	if err != nil || op.State != "done" || op.AdminMadeBy != MadeByStore || w.e.AdminOther("speedtest-tracker") {
		t.Fatalf("the install after it: %v %+v", err, op)
	}
}

// The app's check is bounded by MadeTimeout (two minutes by default): one
// that doesn't end is cut short there, and fails, and the install is put
// back before anything starts the app without the password. (The S3.4
// review's low 3: the fake runner used to ignore its context.)
func TestTheFirstAdminsCheckIsCutShortAtMadeTimeout(t *testing.T) {
	if d := New("", "", nil, nil).MadeTimeout; d != 2*time.Minute {
		t.Fatalf("the check's bound is %s, not two minutes", d)
	}
	w := newWorld(t)
	w.e.MadeTimeout = 50 * time.Millisecond
	w.run.hang = "migrate:status"
	began := time.Now()
	op, err := w.installSpeedtest(fakePassword)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the install took %s: the check wasn't cut short at its bound", took)
	}
	if err == nil || op.State != "rolled_back" || op.AdminMade || !strings.Contains(op.Error, "didn't answer in 50ms") {
		t.Fatalf("install: %v %+v", err, op)
	}
	w.run.mu.Lock()
	hung := w.run.hungErr
	w.run.mu.Unlock()
	if !errors.Is(hung, context.DeadlineExceeded) {
		t.Fatalf("the check's context ended with %v, not its deadline", hung)
	}
	if checks, starts := w.madeChecks(); len(checks) != 1 || len(starts) != 1 {
		t.Fatalf("checked %d times, started %d times: once each, never without the password", len(checks), len(starts))
	}
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("the next review must ask for the password again: %+v", r.FirstAdmin)
	}
}

// The 3.3 engine's "admin_made" stays in an op a later engine writes again
// (a recover's put-back, an abandon), as it was, so its history isn't
// rewritten; it still vouches for nothing. (The S3.4 review's low 6.)
func TestThe33EnginesAdminMadeIsKeptWhenItsOpIsWrittenAgain(t *testing.T) {
	const id = "20261129T220000000000000-install-speedtest-tracker"
	for name, act := range map[string]func(w *world) error{
		"recover": func(w *world) error { return errors.Join(w.e.Recover(context.Background())...) },
		"abandon": func(w *world) error { return w.e.Abandon(id, "looked at it") },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			dir := filepath.Join(w.appdata, "speedtest-tracker")
			must(t, os.MkdirAll(dir, 0o755))
			must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("SQLite format 3\x00"), 0o644))
			opDir := filepath.Join(w.e.journalDir(), id)
			must(t, os.MkdirAll(opDir, 0o700))
			must(t, os.WriteFile(filepath.Join(opDir, "op.json"), []byte(`{"id":"`+id+`","kind":"install","app":"speedtest-tracker","state":"running","admin":"typed","admin_made":true,"steps":[],"undo":[]}`), 0o600))
			must(t, act(w))
			b, err := os.ReadFile(filepath.Join(opDir, "op.json"))
			must(t, err)
			var raw map[string]any
			must(t, json.Unmarshal(b, &raw))
			if raw["admin_made"] != true || raw["state"] == "running" {
				t.Fatalf("the op as written again:\n%s", b)
			}
			if _, ok := raw["admin_confirmed"]; ok {
				t.Fatalf("the 3.3 engine's word became the app's:\n%s", b)
			}
			if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
				t.Fatalf("it vouches: %+v", r.FirstAdmin)
			}
		})
	}
}

// Each copy an op backs up has a name of its own, so a file two steps back
// up is put back as it was before the first; and an app's .env and its
// secret files come back root's alone (0600), whatever mode they had then.
func TestAFileBackedUpTwiceInOneOpIsPutBackAsItWas(t *testing.T) {
	for _, rel := range []string{"apps/x/.env", "apps/x/secrets/admin_password", "apps/x/secrets/app_key"} {
		w := newWorld(t)
		file := w.path(rel)
		must(t, os.MkdirAll(filepath.Dir(file), 0o700))
		must(t, os.WriteFile(file, []byte("v1"), 0o600))
		op, err := w.e.newOp("install", "bazarr", defaults(), Root)
		must(t, err)
		for _, next := range []string{"v2", "v3"} {
			bk, err := w.e.backup(op, file)
			must(t, err)
			must(t, w.e.push(op, Undo{Kind: "restore_file", Path: file, Backup: bk}))
			must(t, os.WriteFile(file, []byte(next), 0o644))
			must(t, os.Chmod(file, 0o644))
		}
		if op.Undo[0].Backup == op.Undo[1].Backup {
			t.Fatalf("%s: both copies have one name: %s", rel, op.Undo[0].Backup)
		}
		_ = w.e.rollback(context.Background(), op, errors.New("a step failed"))
		b, _ := os.ReadFile(file)
		fi, err := os.Stat(file)
		must(t, err)
		if string(b) != "v1" || op.State != "rolled_back" || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: put back as %q (%s), %v", rel, b, op.State, fi.Mode())
		}
	}
}

// With STORE_COMPOSE naming Docker (with the compose plugin), the real
// compose reads the compose file as the engine writes it for a first start:
// the container's settings hold the secret files' paths (FILE__…) and their
// read-only mounts, never a value. "docker compose config" needs no daemon.
func TestComposeShowsTheSecretsFilesNeverTheirValues(t *testing.T) {
	docker := os.Getenv("STORE_COMPOSE")
	if docker == "" {
		t.Skip("set STORE_COMPOSE to the docker binary to read the compose file with the real compose")
	}
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	var first string
	w.run.onUp = func() {
		if first == "" {
			b, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml"))
			first = string(b)
		}
		_ = os.WriteFile(filepath.Join(w.appdata, "speedtest-tracker/database.sqlite"), []byte("SQLite format 3\x00"), 0o644)
	}
	if op, err := w.installSpeedtest(fakePassword); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(first), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("STORE_TILE_KEY=placeholder\n"), 0o600))
	out, err := exec.Command(docker, "compose", "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json").Output()
	if err != nil {
		t.Fatalf("docker compose config: %v", err)
	}
	var got struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
			Volumes     []struct {
				Source, Target string
				ReadOnly       bool `json:"read_only"`
				Bind           struct {
					CreateHostPath *bool `json:"create_host_path"`
				} `json:"bind"`
			} `json:"volumes"`
		} `json:"services"`
	}
	must(t, json.Unmarshal(out, &got))
	svc := got.Services["speedtest-tracker"]
	if svc.Environment["FILE__APP_KEY"] != "/run/store-secrets/app_key" || svc.Environment["FILE__ADMIN_PASSWORD"] != "/run/store-secrets/admin_password" {
		t.Errorf("environment: %v", svc.Environment)
	}
	for _, v := range []string{"APP_KEY", "ADMIN_PASSWORD"} {
		if _, ok := svc.Environment[v]; ok {
			t.Errorf("%s is in the container's settings", v)
		}
	}
	mounts := 0
	for _, v := range svc.Volumes {
		if strings.HasPrefix(v.Target, "/run/store-secrets/") {
			mounts++
			if !v.ReadOnly || v.Source != w.path("apps/speedtest-tracker/secrets/"+strings.TrimPrefix(v.Target, "/run/store-secrets/")) {
				t.Errorf("mount: %+v", v)
			}
			// A missing file must stop the container, not come back as a
			// folder Docker makes (the short form's create_host_path, which
			// compose leaves out of its view: only an explicit false shows).
			if v.Bind.CreateHostPath == nil || *v.Bind.CreateHostPath {
				t.Errorf("mount %s would make its missing file a folder: %+v", v.Target, v)
			}
		}
	}
	if mounts != 2 {
		t.Errorf("%d secret mounts", mounts)
	}
	if strings.Contains(string(out), "fake pass") || strings.Contains(string(out), strings.TrimPrefix(fixedKey, "base64:")) {
		t.Error("a secret's value is in compose's view of the file")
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
	if !strings.Contains(string(env), "\nSTORE_TILE_KEY="+fakeTileKey+"\n") || w.secret("app_key") != fixedKey {
		t.Fatalf(".env:\n%s", env)
	}
	compose, _ := os.ReadFile(w.path("apps/speedtest-tracker/compose.yaml"))
	if strings.Contains(string(compose), "admin_password") {
		t.Error("the tile key's compose file mounts the first admin's password again")
	}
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

// A first install on a new settings folder whose kept .env holds a tile key
// that still opens the app's API: the tile's restart is also the one that
// leaves the password's file out, once.
func TestAFirstStartWithAKeptTileKeyDropsThePasswordWithTheTilesRestart(t *testing.T) {
	w := newWorld(t)
	w.e.Rand = fixedRand(0x11)
	must(t, os.MkdirAll(w.path("apps/speedtest-tracker"), 0o755))
	must(t, os.WriteFile(w.path("apps/speedtest-tracker/.env"), []byte("STORE_TILE_KEY="+fakeTileKey+"\n"), 0o600))
	op, err := w.installSpeedtest(fakePassword)
	if err != nil || op.State != "done" || !op.AdminMade || !w.record("speedtest-tracker").Tile {
		t.Fatalf("install: %v %+v", err, op)
	}
	// The tile's restart is the start without the password here: the app
	// said its admin is made before it.
	if checks, starts := w.madeChecks(); len(checks) != 1 || len(starts) != 2 || !(starts[0] < checks[0] && checks[0] < starts[1]) {
		t.Fatalf("the check must run once, before the tile's restart: checks at %v, starts at %v", checks, starts)
	}
	if len(w.composesUp) != 2 || !strings.Contains(w.composesUp[0], "admin_password") || strings.Contains(w.composesUp[1], "admin_password") ||
		!strings.Contains(w.composesUp[1], "homepage.widget.key") {
		t.Fatalf("the starts:\n%v", w.composesUp)
	}
	n := len(op.Steps)
	if n < 2 || op.Steps[n-2].Name != "Started container speedtest-tracker again without its first admin's password (it said its admin is made)" ||
		!strings.HasPrefix(op.Steps[n-1].Name, "Tile numbers on:") {
		t.Fatalf("steps: %+v", op.Steps)
	}
}

// Only the newest install that typed the password decides: a settings folder
// moved away after a finished install, whose next first start then never
// answers, is asked again (the older install's admin was in the older
// database).
func TestAnOlderInstallDoesntVouchForANewDatabase(t *testing.T) {
	w := newWorld(t)
	if op, err := w.installSpeedtest(fakePassword); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if op, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil || op.State != "done" {
		t.Fatalf("undo: %v %+v", err, op)
	}
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.Rename(dir, dir+".moved"))
	w.probe.healthErr = errors.New("still migrating")
	if op, err := w.installSpeedtest(fakePassword); err == nil || op.State != "rolled_back" {
		t.Fatalf("the second install: %v %+v", err, op)
	}
	if _, err := os.Lstat(filepath.Join(dir, "database.sqlite")); err != nil {
		t.Fatalf("the test needs the new first start's database: %v", err)
	}
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("a new database the older install didn't make: %+v", r.FirstAdmin)
	}
}

// An install recorded before the app's word counted (the live server's,
// from 3.1 and 3.2) that finished with the password typed doesn't vouch for
// its database: those engines finished on its health check or its database
// being there, which an app whose migration failed can pass. The password
// is asked for again (the app keeps an admin it has, with its password). A
// journal that can't be read vouches for nothing either.
func TestAnOldStyleFinishedInstallAndAnUnreadableJournalDontVouch(t *testing.T) {
	w := newWorld(t)
	dir := filepath.Join(w.appdata, "speedtest-tracker")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "database.sqlite"), []byte("SQLite format 3\x00"), 0o644))
	op := filepath.Join(w.e.journalDir(), "20261129T164547740081060-install-speedtest-tracker")
	must(t, os.MkdirAll(op, 0o700))
	must(t, os.WriteFile(filepath.Join(op, "op.json"), []byte(`{"id":"20261129T164547740081060-install-speedtest-tracker","kind":"install","app":"speedtest-tracker","state":"done","admin":"typed","steps":[],"undo":[]}`), 0o600))
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("an old-style finished install: %+v", r.FirstAdmin)
	}
	bad := filepath.Join(w.e.journalDir(), "20261129T170000000000000-install-speedtest-tracker")
	must(t, os.MkdirAll(bad, 0o700))
	must(t, os.WriteFile(filepath.Join(bad, "op.json"), []byte("{not json"), 0o600))
	if r := w.speedtestReview(); r.FirstAdmin == nil || !r.FirstAdmin.Ask || !r.FirstAdmin.Again {
		t.Fatalf("an unreadable journal: %+v", r.FirstAdmin)
	}
}

// A reinstall that kept the admin (no password typed) and then failed
// doesn't undo the vouching of the install that typed it: the next review
// still asks nothing. Only an install that typed the password decides.
func TestAFailedKeptReinstallStillHasItsAdmin(t *testing.T) {
	w := newWorld(t)
	if op, err := w.installSpeedtest(fakePassword); err != nil || op.State != "done" {
		t.Fatalf("install: %v %+v", err, op)
	}
	if op, err := w.e.Remove(context.Background(), "speedtest-tracker", Root, nil); err != nil || op.State != "done" {
		t.Fatalf("undo: %v %+v", err, op)
	}
	w.probe.addrErr = errors.New("no certificate yet")
	if op, err := w.installSpeedtest(""); err == nil || op.State != "rolled_back" || op.Admin != "kept" {
		t.Fatalf("the kept reinstall: %v %+v", err, op)
	}
	if r := w.speedtestReview(); r.FirstAdmin == nil || r.FirstAdmin.Ask || r.FirstAdmin.Again {
		t.Fatalf("after a failed kept reinstall: %+v", r.FirstAdmin)
	}
}
