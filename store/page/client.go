package page

import (
	"context"
	"net/url"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/catalog"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Engine is what the page asks the Store's engine: the Store invariant's
// list. It reads the catalog, what's installed, the dashboard groups (with
// the stack's time zone), the drafts, an op's status and the recent
// activity; it asks for a review, an install or a remove (undo) of a catalog
// app by ID with its settings, and, for an app that needs it, its first
// admin's password, typed at install; it asks for a review or an install of
// a waiting draft by its draft id, with its settings and the two choices, or
// for its discard, and for the undo of an installed draft by its App ID; and
// it saves a key an app's tile needs. It reads the update list and runs,
// checks for updates, and starts updates with the entry names and image IDs
// it displayed. Those IDs let the engine reject a stale form. The page sends
// the signed-in Tinyauth name for the record, never an image, a path or
// compose text. Recover, abandon, propose and apply-settings remain root's on
// the main socket.
// The password and the tile key go to the engine only: the page never shows,
// logs or keeps them.
type Engine interface {
	Catalog(ctx context.Context) ([]api.CatalogApp, error)
	Installed(ctx context.Context) ([]api.InstalledApp, error)
	Groups(ctx context.Context) (api.Groups, error)
	Drafts(ctx context.Context) ([]engine.DraftView, error)
	Review(ctx context.Context, app string, s catalog.Settings, user string) (engine.Review, error)
	ReviewDraft(ctx context.Context, draft string, c catalog.Choices, s catalog.Settings, user string) (engine.Review, error)
	Install(ctx context.Context, app string, s catalog.Settings, hash, password, user string) (op string, err error)
	InstallDraft(ctx context.Context, draft string, c catalog.Choices, s catalog.Settings, hash, user string) (op string, err error)
	Discard(ctx context.Context, draft, user string) error
	Remove(ctx context.Context, app, user string) (op string, err error)
	SaveTileKey(ctx context.Context, app, key, user string) (op string, err error)
	Op(ctx context.Context, id string) (api.OpStatus, error)
	Activity(ctx context.Context) ([]engine.Op, error)
	Updates(ctx context.Context) (engine.Updates, error)
	CheckUpdates(ctx context.Context, user string) error
	ApplyUpdate(ctx context.Context, req api.ApplyRequest) (string, error)
	ApplyAll(ctx context.Context, req api.UpdateAllRequest) (string, error)
	UpdateRun(ctx context.Context, id string) (engine.Run, error)
}

// Client is the Engine over the engine's socket.
type Client struct {
	API *api.Client
}

const (
	// readTimeout bounds a read from the engine, so a stuck engine can't
	// hold a page request open.
	readTimeout = 15 * time.Second
	// checkTimeout bounds a review, or the review an install runs first
	// (docker compose config and caddy validate, run in Caddy).
	checkTimeout = 4 * time.Minute
)

func (c Client) get(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return c.API.Do(ctx, "GET", path, nil, out)
}

// Catalog lists the catalog's apps.
func (c Client) Catalog(ctx context.Context) ([]api.CatalogApp, error) {
	var out []api.CatalogApp
	return out, c.get(ctx, "/v1/catalog", &out)
}

// Installed lists the Store's installed apps, with where each is.
func (c Client) Installed(ctx context.Context) ([]api.InstalledApp, error) {
	var out []api.InstalledApp
	return out, c.get(ctx, "/v1/installed", &out)
}

// Groups lists the dashboard groups an app may join, with the stack's time
// zone.
func (c Client) Groups(ctx context.Context) (api.Groups, error) {
	var out api.Groups
	return out, c.get(ctx, "/v1/groups", &out)
}

// Drafts lists every draft, oldest first, with its state (the page shows
// the waiting ones).
func (c Client) Drafts(ctx context.Context) ([]engine.DraftView, error) {
	var out []engine.DraftView
	return out, c.get(ctx, "/v1/drafts", &out)
}

// Review asks what an install of app with settings s would do.
func (c Client) Review(ctx context.Context, app string, s catalog.Settings, user string) (engine.Review, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out engine.Review
	return out, c.API.Do(ctx, "POST", "/v1/review", api.Request{App: app, Settings: &s, User: user}, &out)
}

// ReviewDraft asks what an install of waiting draft draft (its draft id)
// would do, with Ronnie's choices and settings s.
func (c Client) ReviewDraft(ctx context.Context, draft string, ch catalog.Choices, s catalog.Settings, user string) (engine.Review, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out engine.Review
	return out, c.API.Do(ctx, "POST", "/v1/review", api.Request{Draft: draft, Choices: &ch, Settings: &s, User: user}, &out)
}

// Install starts an install, as reviewed (hash), with the first admin's
// password when the review asked for one ("" otherwise), and returns its
// op's ID.
func (c Client) Install(ctx context.Context, app string, s catalog.Settings, hash, password, user string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/install", api.Request{App: app, Settings: &s, Hash: hash, Password: password, User: user}, &out)
}

// InstallDraft starts the install of waiting draft draft (its draft id), as
// reviewed (hash), with Ronnie's choices and settings s, and returns its
// op's ID.
func (c Client) InstallDraft(ctx context.Context, draft string, ch catalog.Choices, s catalog.Settings, hash, user string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/install", api.Request{Draft: draft, Choices: &ch, Settings: &s, Hash: hash, User: user}, &out)
}

// Discard marks waiting draft draft (its draft id) discarded.
func (c Client) Discard(ctx context.Context, draft, user string) error {
	// checkTimeout, as an install's: the engine checks Tinyauth's settings
	// first, behind any check already running.
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return c.API.Do(ctx, "POST", "/v1/discard", api.DiscardRequest{ID: draft, User: user}, nil)
}

// SaveTileKey starts the op that saves an installed app's tile key, and
// returns its ID.
func (c Client) SaveTileKey(ctx context.Context, app, key, user string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/tilekey", api.TileKeyRequest{App: app, Key: key, User: user}, &out)
}

// Remove starts an undo of app's install and returns its op's ID.
func (c Client) Remove(ctx context.Context, app, user string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/remove", api.Request{App: app, User: user}, &out)
}

// Op reads one op, with its log.
func (c Client) Op(ctx context.Context, id string) (api.OpStatus, error) {
	var out api.OpStatus
	return out, c.get(ctx, "/v1/ops/"+url.PathEscape(id), &out)
}

// Activity lists the recent ops, newest first.
func (c Client) Activity(ctx context.Context) ([]engine.Op, error) {
	var out []engine.Op
	return out, c.get(ctx, "/v1/activity", &out)
}

// Updates reads the checked list, including check and cooldown state.
func (c Client) Updates(ctx context.Context) (engine.Updates, error) {
	var out engine.Updates
	return out, c.get(ctx, "/v1/updates", &out)
}

// CheckUpdates asks the engine to start a check in the background.
func (c Client) CheckUpdates(ctx context.Context, user string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return c.API.Do(ctx, "POST", "/v1/updates/check", api.CheckRequest{User: user}, nil)
}

// ApplyUpdate starts a single entry's update, using the displayed image IDs.
func (c Client) ApplyUpdate(ctx context.Context, req api.ApplyRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/updates/apply", req, &out)
}

// ApplyAll starts an Update all run for the displayed entries.
func (c Client) ApplyAll(ctx context.Context, req api.UpdateAllRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.RunStarted
	return out.Run, c.API.Do(ctx, "POST", "/v1/update-all", req, &out)
}

// UpdateRun reads one Update all run and its recorded outcomes.
func (c Client) UpdateRun(ctx context.Context, id string) (engine.Run, error) {
	var out engine.Run
	return out, c.get(ctx, "/v1/ops/"+url.PathEscape(id), &out)
}
