package engine

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/render"
	"github.com/ronniekai999/aurorapro-control/store/stack"
)

// Install installs app id with settings s, as reviewed: hash must be the
// review's, so nothing changed on the server since it was shown. by is who
// asked, recorded with the op (an op is refused with a Who that's wrong). It returns
// the op's ID once the op is journaled; the op itself runs to the end (or is
// put back) whatever happens to ctx's caller, as long as ctx itself lives,
// so pass the engine's own lifetime, not a request's.
func (e *Engine) Install(ctx context.Context, id string, s catalog.Settings, hash string, by Who, started func(opID string)) (Op, error) {
	return e.InstallWithPassword(ctx, id, s, hash, "", by, started)
}

// InstallWithPassword is Install for an app whose first admin account is
// made from its settings (catalog FirstLogin): when the review asks for its
// password (FirstAdmin.Ask), password is it, typed at install, and must pass
// its login's catalog CheckPassword; otherwise it must be "". The engine
// writes it into the app's secrets folder (0600), or, for a users-file login,
// its bcrypt hash into the app's login file (0600), only: never into a log
// line, the journal's record or an error.
func (e *Engine) InstallWithPassword(ctx context.Context, id string, s catalog.Settings, hash, password string, by Who, started func(opID string)) (Op, error) {
	if err := by.Check(); err != nil {
		return Op{}, err
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		return Op{}, err
	}

	r, err := e.review(ctx, id, s)
	if err != nil {
		return Op{}, err
	}
	if err := checksPass(r); err != nil {
		return Op{}, err
	}
	if hash != r.Hash {
		return Op{}, errors.New("the server changed since this review was made; review it again")
	}
	a, _ := e.app(id)
	ask := r.FirstAdmin != nil && r.FirstAdmin.Ask
	switch {
	case ask && password == "":
		return Op{}, errors.New("this install needs the first admin's password, typed at install (the Store page asks for it)")
	case ask:
		if err := a.FirstLogin.CheckPassword(password); err != nil {
			return Op{}, err // its words never quote it
		}
	case password != "":
		return Op{}, errors.New("this install takes no password: its admin account is there already")
	}
	st, err := e.stack()
	if err != nil {
		return Op{}, err
	}
	if e.stopping() {
		return Op{}, errNotNow
	}
	op, err := e.newOp("install", id, s, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	if r.FirstAdmin != nil {
		// For the done screen: whether this install made the admin's
		// password (never the password itself). Saved with its first step.
		op.Admin = "kept"
		// What made a database already there, as its review said: what the
		// done screen may say about the admin in it.
		op.AdminMadeBy = r.FirstAdmin.MadeBy
		if ask {
			op.Admin = "typed"
			// Asked again over a database already there: if it holds its
			// admin, the app keeps that account and its password (the done screen
			// says so).
			op.AdminAgain = r.FirstAdmin.Again
		}
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ install %s at %s (%s)", a.Name, r.Address, by.from())
	if err := e.install(ctx, op, a, s, st, ask, password); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err // the test seam's dead process: nothing more runs
		}
		return *op, e.rollback(ctx, op, err)
	}
	e.logf(op.ID, "done: %s is running at %s", a.Name, r.Address)
	return *op, e.finish(op)
}

// makeDraftData makes a draft's settings folder (the media user's, 0755)
// when it isn't there, then records that this install made it. One that is
// there must still be one a draft install of this App ID made (the review's
// check, again: it may have turned up since the review).
func (e *Engine) makeDraftData(op *Op, a catalog.App, st stack.Stack, uid, gid int) error {
	data := render.AppDataDir(a, st)
	if _, err := os.Lstat(data); err == nil {
		return e.checkDraftFolder(a, st)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
		return fmt.Errorf("making %s: %v", data, err)
	}
	if err := os.Mkdir(data, 0o755); err != nil {
		return fmt.Errorf("making %s: %v", data, err)
	}
	op.MadeAppData = true
	if err := e.save(op); err != nil {
		return err
	}
	if err := e.Chown(data, uid, gid); err != nil {
		return fmt.Errorf("handing %s to the media user: %v", data, err)
	}
	return e.step(op, "Made "+data)
}

// imageDigestRE is a pulled image's digest as the op records it.
var imageDigestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// recordImage records in the op the digest of the image just pulled for a
// draft (from its repository digest under LinuxServer's name) and its
// org.opencontainers.image.version label. Either one that can't be read, or
// fails its rule, is recorded as absent, with a warning: never a failed
// install.
func (e *Engine) recordImage(ctx context.Context, op *Op, a catalog.App) {
	out, err := e.Run.Run(ctx, "docker", "image", "inspect", "--format", `{{json .RepoDigests}}{{"\n"}}{{json .Config.Labels}}`, a.Image)
	var digests []string
	var labels map[string]string
	if err == nil {
		dec := json.NewDecoder(strings.NewReader(out))
		if dec.Decode(&digests) != nil || dec.Decode(&labels) != nil {
			digests, labels = nil, nil
		}
	}
	repo, _, _ := strings.Cut(a.Image, ":")
	for _, d := range digests {
		if name, digest, ok := strings.Cut(d, "@"); ok && name == repo && imageDigestRE.MatchString(digest) {
			op.ImageDigest = digest
			break
		}
	}
	if v := labels["org.opencontainers.image.version"]; catalog.ValidDraftVersion(v) {
		op.ImageVersion = v
	}
	if op.ImageDigest == "" {
		op.Warnings = append(op.Warnings, "The pulled image's digest couldn't be read, so it isn't recorded.")
	}
	if op.ImageVersion == "" {
		op.Warnings = append(op.Warnings, "The pulled image has no version label the Store takes, so none is recorded.")
	}
}

func (e *Engine) install(ctx context.Context, op *Op, a catalog.App, s catalog.Settings, st stack.Stack, ask bool, password string) error {
	uid, _ := strconv.Atoi(st.PUID)
	gid, _ := strconv.Atoi(st.PGID)

	// 1. Its settings folder: made if missing, never removed (an earlier
	// install's settings are used as they are).
	// An app with a users-file login runs as root, and its folder holds its
	// login: the folder stays root's alone (0700).
	data := render.AppDataDir(a, st)
	users := a.FirstLogin != nil && a.FirstLogin.Users
	if op.Draft != "" {
		// A draft's: its review let it be there only as a folder a draft
		// install of this App ID made (checkDraftFolder), so it's made with a
		// Mkdir that refuses one that turned up since, and only once it's made
		// does the journal say so (MadeAppData). A crash in between leaves a
		// folder the journal doesn't vouch for, which the next review
		// refuses: the safe side.
		if err := e.makeDraftData(op, a, st, uid, gid); err != nil {
			return err
		}
	} else if _, err := os.Stat(data); os.IsNotExist(err) {
		if users {
			if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
				return fmt.Errorf("making %s: %v", data, err)
			}
			if err := os.Mkdir(data, 0o700); err != nil {
				return fmt.Errorf("making %s: %v", data, err)
			}
			if err := os.Chmod(data, 0o700); err != nil {
				return fmt.Errorf("making %s: %v", data, err)
			}
		} else {
			if err := os.MkdirAll(data, 0o755); err != nil {
				return fmt.Errorf("making %s: %v", data, err)
			}
			if err := e.Chown(data, uid, gid); err != nil {
				return fmt.Errorf("handing %s to the media user: %v", data, err)
			}
		}
		if err := e.step(op, "Made "+data); err != nil {
			return err
		}
	}
	// Its login file, with the password typed at install: before its first
	// start, which reads it.
	if users && ask {
		if err := e.writeLogin(op, a, st, password); err != nil {
			return err
		}
	}

	// 2. Its folder in the stack (and apps/ itself, the first time).
	if _, err := os.Stat(e.appsDir()); os.IsNotExist(err) {
		if err := os.Mkdir(e.appsDir(), 0o755); err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "remove_dir", Path: e.appsDir()}); err != nil {
			return err
		}
	}
	if _, err := os.Stat(e.appDir(a.ID)); os.IsNotExist(err) {
		if err := os.Mkdir(e.appDir(a.ID), 0o755); err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "remove_dir", Path: e.appDir(a.ID)}); err != nil {
			return err
		}
	}

	// 3. Its .env (0600: the tile's key, later). An earlier install's is
	// kept.
	if _, err := os.Stat(e.envPath(a.ID)); os.IsNotExist(err) {
		if err := e.push(op, Undo{Kind: "remove_file", Path: e.envPath(a.ID)}); err != nil {
			return err
		}
		head := "# " + a.Name + "'s secrets, written by the Store. Kept when it's removed.\n"
		if err := writeAtomic(e.envPath(a.ID), []byte(head), 0o600); err != nil {
			return err
		}
	}
	// Its secret files: its key (generated when there's none) and the first
	// admin's password (when the review asked for it).
	if err := e.writeSecrets(op, a, st, ask, password); err != nil {
		return err
	}

	// 4. The compose file and the Store's record.
	if err := e.writeNew(op, e.composePath(a.ID), []byte(render.ComposeParts(a, s, st, render.Parts{First: ask})), 0o644); err != nil {
		return err
	}
	rec := Record{App: a.ID, Settings: s, Image: a.Image, Installed: e.Now().UTC(), Op: op.ID,
		Draft: op.Draft, HostPort: op.HostPort, Choices: op.Choices}
	if err := e.writeRecord(op, rec, true); err != nil {
		return err
	}
	if err := e.step(op, "Wrote apps/"+a.ID+"/compose.yaml"); err != nil {
		return err
	}

	// 5. Pull and start. The container is removed again if anything after
	// this fails.
	// A stop cuts the pull short: nothing but files has changed yet, and
	// the op puts them back.
	e.logf(op.ID, "→ pulling %s", a.Image)
	pctx, cancelPull := e.untilStopping(ctx)
	out, err := e.compose(pctx, a.ID, "pull", "--quiet")
	cancelPull()
	if err != nil {
		if e.stopping() {
			return fmt.Errorf("pulling %s: cut short, since the Store engine is stopping", a.Image)
		}
		return fmt.Errorf("pulling %s: %s", a.Image, lastLine(out, err))
	}
	if op.Draft != "" {
		// What :latest was when it was installed (D8), for the record.
		e.recordImage(ctx, op, a)
	}
	if err := e.step(op, "Image ready: "+a.Image); err != nil {
		return err
	}
	if err := e.push(op, Undo{Kind: "compose_down", App: a.ID}); err != nil {
		return err
	}
	if out, err := e.compose(ctx, a.ID, "up", "-d"); err != nil {
		return fmt.Errorf("starting %s: %s", a.ID, lastLine(out, err))
	}
	if err := e.step(op, "Started container "+a.ID); err != nil {
		return err
	}

	// 6. It answers on its own port.
	e.logWait(op, a, "a first start can take several minutes; ")
	if err := e.waitAnswers(ctx, a); err != nil {
		return fmt.Errorf("%s didn't answer its health check: %v", a.Name, err)
	}
	if err := e.step(op, fmt.Sprintf("Health check passed: 127.0.0.1:%d%s", a.HostPort, a.Health.Path)); err != nil {
		return err
	}
	// It answers, but that alone doesn't show its first admin is made:
	// LinuxServer's start-up step starts the web server even when a
	// migration failed. Its database must be there and the app's own check
	// (FirstLogin.Made) must say so, or the install is put back here, before
	// anything starts it without the password (which would make the admin
	// with the app's default one), and the next review asks for the password
	// again. Recorded, so a later review knows the database holds the admin.
	if ask && !users {
		if !e.hasDatabase(a, st) {
			return e.noDatabase(a, st)
		}
		e.logf(op.ID, "→ asking %s, in its container, whether its first admin is made", a.Name)
		if err := e.adminMade(ctx, a); err != nil {
			err = fmt.Errorf("%s answers, but it doesn't say its first admin is made, so this install doesn't go on and the next one asks for the password again: %v", a.Name, err)
			if op.AdminMadeBy == MadeByNone && !op.AdminAgain {
				// Its first start made the database, which stays (the Store
				// never deletes app data), and its key with it (remove_key
				// keeps a new one): the admin, if its migration ran, has this
				// password. One already there may hold an admin of its own:
				// no word on whose.
				stays := "Its database stays in its settings folder"
				if a.KeyVar != "" {
					stays += ", with its key"
				}
				err = fmt.Errorf("%v. %s: if %s made its first admin in it, that's %s with the password typed for this install, and it keeps that account", err, stays, a.Name, a.FirstLogin.User)
			}
			return err
		}
		op.AdminMade = true
		if err := e.save(op); err != nil {
			return err
		}
		if err := e.step(op, "Its first admin is made (checked in its container)"); err != nil {
			return err
		}
	}

	// 7. Its route. Caddy keeps its old config if the new one is refused.
	if err := e.push(op, Undo{Kind: "caddy_reload"}); err != nil {
		return err
	}
	if err := e.writeNew(op, e.routePath(a.ID), []byte(render.Caddy(a, s)), 0o644); err != nil {
		return err
	}
	if err := e.reloadCaddy(ctx); err != nil {
		return err
	}
	if err := e.step(op, "Caddy route added: caddy-apps/"+a.ID+".caddy"); err != nil {
		return err
	}

	// 8. The address works from outside, behind Tinyauth.
	host := render.Host(s, st)
	e.logf(op.ID, "→ checking https://%s (Caddy gets its certificate on the first visit)", host)
	if err := e.wait(ctx, e.AddressTimeout, func(c context.Context) error {
		return e.Probe.Address(c, host, a.Health.Path, a.Health.Public)
	}); err != nil {
		if errors.Is(err, errStopping) {
			return fmt.Errorf("https://%s: %v", host, err)
		}
		return fmt.Errorf("https://%s didn't answer behind Tinyauth in %s: %v", host, e.AddressTimeout, err)
	}
	if err := e.step(op, "https://"+host+" answers, behind Tinyauth"); err != nil {
		return err
	}

	// 9. The tile's numbers. A key the app hasn't written (or that doesn't
	// look like one) changes nothing and leaves the tile without numbers,
	// with a warning. Once the key is in, the restart with the widget is
	// proven like every other step, or the whole install is put back.
	// Its first start made its database, with its first admin: the
	// password's file is mounted no longer (below, or with the tile's
	// restart).
	if ask && !e.hasDatabase(a, st) {
		// (A users-file login's file is the engine's own, written above; an
		// app that makes its admin was checked after its health check.)
		return e.noDatabase(a, st)
	}
	if w := a.Widget; w != nil {
		var key string
		var err error
		if w.Typed != nil {
			// A key typed on the Store page: none yet, or one an earlier
			// install's .env kept, which must still open the app's API.
			key, err = e.keptTileKey(ctx, a)
			if errors.Is(err, errNoTileKey) {
				e.logf(op.ID, "→ the tile waits for its key, typed on %s's Store page", a.Name)
			}
		} else {
			key, err = e.readTileKey(ctx, a, st)
		}
		switch {
		case err == nil:
			return e.tileOn(ctx, op, a, s, st, rec, key, ask && !users) // its restart leaves the password's file out too
		case errors.Is(err, errStopping):
			// A stop ends the key's wait too: the op is put back, not
			// finished without its tile.
			return fmt.Errorf("%s's tile key: %w", a.Name, err)
		case !errors.Is(err, errNoTileKey):
			op.Warnings = append(op.Warnings, "Tile numbers: "+err.Error())
			e.logf(op.ID, "! tile numbers: %v", err)
		}
	}
	if ask && !users {
		return e.firstOver(ctx, op, a, s, st)
	}
	return nil
}

// madeTimeout is how long the app's check that its first admin is made gets
// (Engine.MadeTimeout, New's default).
const madeTimeout = 2 * time.Minute

// adminMade runs the app's FirstLogin.Made in its container (named for the
// app): nil only when it exits 0 within MadeTimeout (a check still running
// then is cut short, and fails). Its output is the app's own words about its
// migrations, nothing secret; only its last line is kept, in the error.
func (e *Engine) adminMade(ctx context.Context, a catalog.App) error {
	c, cancel := context.WithTimeout(ctx, e.MadeTimeout)
	defer cancel()
	out, err := e.Run.Run(c, "docker", append([]string{"exec", a.ID}, a.FirstLogin.Made...)...)
	if err != nil {
		if ctx.Err() == nil && errors.Is(c.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("its check (%s) didn't answer in %s", strings.Join(a.FirstLogin.Made, " "), e.MadeTimeout)
		}
		return fmt.Errorf("its check (%s) said: %s", strings.Join(a.FirstLogin.Made, " "), lastLine(out, err))
	}
	return nil
}

// noDatabase is the error for a first start that answered without making
// the database its first admin goes in.
func (e *Engine) noDatabase(a catalog.App, st stack.Stack) error {
	return fmt.Errorf("%s answers, but its database (%s) isn't there, or is still empty, so its first admin may not have been made", a.Name, filepath.Join(render.AppDataDir(a, st), a.FirstLogin.Database))
}

// firstOver starts the app again without its first admin's password (the
// file and its FILE__ variable), once it has said its first admin is made
// (FirstLogin.Made): from then on its container has no copy of it. The file
// stays in the app's secrets folder.
func (e *Engine) firstOver(ctx context.Context, op *Op, a catalog.App, s catalog.Settings, st stack.Stack) error {
	if err := writeAtomic(e.composePath(a.ID), []byte(render.ComposeParts(a, s, st, render.Parts{})), 0o644); err != nil {
		return err
	}
	if out, err := e.compose(ctx, a.ID, "up", "-d"); err != nil {
		return fmt.Errorf("starting %s again without its first admin's password: %s", a.ID, lastLine(out, err))
	}
	e.logWait(op, a, "its new container's start can take several minutes; ")
	if err := e.waitAnswers(ctx, a); err != nil {
		return fmt.Errorf("%s didn't answer after it started again without its first admin's password: %v", a.Name, err)
	}
	return e.step(op, "Started container "+a.ID+" again without its first admin's password (it said its admin is made)")
}

// writeSecrets writes the app's secret files, in its secrets folder
// (apps/<id>/secrets/, root's 0700; each file 0600, one value, no line
// break, which LinuxServer's FILE__ reading would keep): its key (catalog
// KeyVar), generated when there's none and never changed after, and its
// first admin's password when ask (an earlier one backed up first). Neither
// value goes anywhere else: the step names the files only. A new key's undo
// keeps it once the app has made its database with it (remove_key).
func (e *Engine) writeSecrets(op *Op, a catalog.App, st stack.Stack, ask bool, password string) error {
	ask = ask && a.FirstLogin != nil && !a.FirstLogin.Users // a users-file login has no password file
	if a.KeyVar == "" && !ask {
		return nil
	}
	dir := render.SecretsFolder(a, st)
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "remove_dir", Path: dir}); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	var says []string
	if a.KeyVar != "" {
		file := filepath.Join(dir, render.KeyFile)
		if _, err := os.Lstat(file); os.IsNotExist(err) {
			key, err := e.newAppKey()
			if err != nil {
				return fmt.Errorf("generating %s's key: %v", a.Name, err)
			}
			if err := e.push(op, Undo{Kind: "remove_key", Path: file, App: a.ID}); err != nil {
				return err
			}
			if err := writeAtomic(file, []byte(key), 0o600); err != nil {
				return err
			}
			says = append(says, render.KeyFile+" generated")
		} else if err != nil {
			return err
		}
	}
	if a.FirstLogin != nil && ask {
		if err := e.writeNew(op, filepath.Join(dir, render.PasswordFile), []byte(password), 0o600); err != nil {
			return err
		}
		says = append(says, render.PasswordFile+" as typed")
	}
	if len(says) == 0 {
		return nil
	}
	return e.step(op, "Wrote apps/"+a.ID+"/secrets/: "+strings.Join(says, ", ")+" (not shown)")
}

// newAppKey is a key in Laravel's APP_KEY form: "base64:" and 32 random
// bytes, base64-encoded.
func (e *Engine) newAppKey() (string, error) {
	r := e.Rand
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, 32)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return "base64:" + base64.StdEncoding.EncodeToString(b), nil
}

// errNoTileKey: the app's .env holds no tile key yet.
var errNoTileKey = errors.New("no tile key yet")

// keptTileKey is the tile key an earlier install's .env kept, for an app
// whose key is typed on the Store page, once it opens the app's API.
func (e *Engine) keptTileKey(ctx context.Context, a catalog.App) (string, error) {
	key, ok, err := envValue(e.envPath(a.ID), render.TileKeyVar)
	if err != nil {
		return "", err
	}
	if !ok || key == "" {
		return "", errNoTileKey
	}
	if !catalog.ValidTileKey(key) {
		return "", fmt.Errorf("the tile key kept in apps/%s/.env doesn't look like one; save a new one on its Store page", a.ID)
	}
	if err := e.waitKey(ctx, a, key); err != nil {
		if errors.Is(err, errStopping) {
			return "", err
		}
		return "", fmt.Errorf("the tile key kept from before didn't open %s's API (%v); save a new one on its Store page", a.Name, err)
	}
	return key, nil
}

// waitKey waits (KeyTimeout) for key to open the app's API at its typed
// key's check path; a key the app refuses ends the wait at once.
func (e *Engine) waitKey(ctx context.Context, a catalog.App, key string) error {
	var refused error
	err := e.wait(ctx, e.KeyTimeout, func(c context.Context) error {
		if refused != nil {
			return nil
		}
		err := e.Probe.Key(c, a.HostPort, a.Widget.Typed.Check, key)
		var kr *KeyRefused
		if errors.As(err, &kr) {
			refused = err
			return nil
		}
		return err
	})
	if refused != nil {
		return refused
	}
	return err
}

// envValue reads one variable's value from an app's .env (the engine's own
// file), as setEnv writes it: the first KEY= line, unquoted values only.
func envValue(file, key string) (string, bool, error) {
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return v, true, nil
		}
	}
	return "", false, nil
}

// readTileKey waits for the app to write its API key into its settings.
func (e *Engine) readTileKey(ctx context.Context, a catalog.App, st stack.Stack) (string, error) {
	k := a.Widget.Key
	base := render.AppDataDir(a, st)
	file := filepath.Join(base, k.File)
	var key string
	err := e.wait(ctx, e.KeyTimeout, func(context.Context) error {
		var err error
		key, err = readYAMLKey(base, k.File, k.Section, k.Field)
		return err
	})
	if err != nil {
		if errors.Is(err, errStopping) {
			return "", err
		}
		return "", fmt.Errorf("couldn't read the API key from %s: %v", file, err)
	}
	if !keyRE.MatchString(key) {
		return "", fmt.Errorf("the key in %s doesn't look like an API key", file)
	}
	return key, nil
}

// tileOn puts the key in the app's .env and restarts it with the widget
// labels. Its file changes are journaled first; a failure (or a crash)
// returns an error that puts the whole install back.
func (e *Engine) tileOn(ctx context.Context, op *Op, a catalog.App, s catalog.Settings, st stack.Stack, rec Record, key string, first bool) error {
	envBefore, err := e.backup(op, e.envPath(a.ID))
	if err != nil {
		return err
	}
	// A failure from here puts the whole install back: the container and
	// the compose file go anyway. Only the .env needs its own undo, for an
	// earlier install's .env that's kept (a new one is removed anyway).
	if err := e.push(op, Undo{Kind: "restore_file", Path: e.envPath(a.ID), Backup: envBefore}); err != nil {
		return err
	}
	if err := setEnv(e.envPath(a.ID), render.TileKeyVar, key); err != nil {
		return err
	}
	if err := writeAtomic(e.composePath(a.ID), []byte(render.Compose(a, s, st, true)), 0o644); err != nil {
		return err
	}
	if out, err := e.compose(ctx, a.ID, "up", "-d"); err != nil {
		return fmt.Errorf("restarting %s with the tile's widget: %s", a.ID, lastLine(out, err))
	}
	e.logWait(op, a, "its new container's start can take several minutes; ")
	if err := e.waitAnswers(ctx, a); err != nil {
		return fmt.Errorf("%s didn't answer after the restart with the tile's widget: %v", a.Name, err)
	}
	rec.Tile = true
	if err := e.writeRecord(op, rec, false); err != nil {
		return err
	}
	if first {
		if err := e.step(op, "Started container "+a.ID+" again without its first admin's password (it said its admin is made)"); err != nil {
			return err
		}
	}
	return e.step(op, "Tile numbers on: "+s.Group+" / "+a.Name)
}

var keyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)

// openNoLinks opens base/rel for reading one folder at a time with openat
// and O_NOFOLLOW, so no part of the path can be swapped for a link between
// a check and the open: a link anywhere fails it.
func openNoLinks(base, rel string) (*os.File, error) {
	const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open(base, dirFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", base, err)
	}
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			syscall.Close(fd)
			return nil, fmt.Errorf("%s: a path part %q isn't allowed", rel, part)
		}
		flags := dirFlags
		if i == len(parts)-1 {
			flags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
		}
		next, err := syscall.Openat(fd, part, flags, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(base, filepath.Join(parts[:i+1]...)), err)
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), filepath.Join(base, rel)), nil
}

// writeNew writes a file that the op owns: removed on rollback when it was
// new, put back from a copy when it was there before.
func (e *Engine) writeNew(op *Op, path string, b []byte, mode os.FileMode) error {
	if _, err := os.Lstat(path); err == nil {
		bk, err := e.backup(op, path)
		if err != nil {
			return err
		}
		if err := e.push(op, Undo{Kind: "restore_file", Path: path, Backup: bk}); err != nil {
			return err
		}
	} else if os.IsNotExist(err) {
		if err := e.push(op, Undo{Kind: "remove_file", Path: path}); err != nil {
			return err
		}
	} else {
		return err
	}
	return writeAtomic(path, b, mode)
}

func (e *Engine) writeRecord(op *Op, r Record, journaled bool) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if journaled {
		return e.writeNew(op, e.recordPath(r.App), b, 0o644)
	}
	return writeAtomic(e.recordPath(r.App), b, 0o644)
}

// reloadCaddy has the running Caddy read its config again. Caddy keeps the
// config it has when the new one is refused, so a refusal changes nothing.
func (e *Engine) reloadCaddy(ctx context.Context) error {
	out, err := e.Run.Run(ctx, "docker", "exec", "caddy", "caddy", "reload",
		"--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile")
	if err != nil {
		return fmt.Errorf("Caddy refused the config (it keeps the one it had): %s", lastLine(out, err))
	}
	return nil
}

// setEnv sets KEY=value in a 0600 env file, keeping its other lines.
func setEnv(file, key, value string) error {
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var out []string
	set := false
	for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if strings.HasPrefix(l, key+"=") {
			if !set {
				out = append(out, key+"="+value)
				set = true
			}
			continue
		}
		if l != "" || len(out) > 0 {
			out = append(out, l)
		}
	}
	if !set {
		out = append(out, key+"="+value)
	}
	return writeAtomic(file, []byte(strings.Join(out, "\n")+"\n"), 0o600)
}

// readYAMLKey reads section.field from the top level of a YAML file the app
// wrote under base, the way Bazarr writes it ("auth:" then an indented
// "apikey: value"). It is not a YAML parser: it reads plain scalar values
// only. The app controls the folder, and the engine is root, so no part of
// the path may be a link, the file must be a regular file, and only its
// first 1 MB is read; a FIFO can't make it wait (O_NONBLOCK).
func readYAMLKey(base, rel, section, field string) (string, error) {
	f, err := openNoLinks(base, rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cur := filepath.Join(base, rel)
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a regular file", cur)
	}
	b, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return "", err
	}
	in := false
	child := -1 // the indent of the section's own keys
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimRight(raw, " \r\t")
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			in = strings.TrimSpace(line) == section+":"
			child = -1
			continue
		}
		if !in {
			continue
		}
		if child < 0 {
			child = indent
		}
		if indent != child {
			continue // deeper: a key of something inside the section
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || k != field {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		if v == "" {
			return "", fmt.Errorf("%s.%s is empty", section, field)
		}
		return v, nil
	}
	return "", fmt.Errorf("no %s.%s yet", section, field)
}
