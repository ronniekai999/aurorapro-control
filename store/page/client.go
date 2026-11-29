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
// list. It reads the catalog, what's installed, the dashboard groups, an
// op's status and the recent activity; it asks for a review, an install or a
// remove (undo) of a catalog app by ID with its settings, passing the
// signed-in Tinyauth name for the record. Never an image, a path or compose
// text, and never recover or abandon, which the engine answers root only.
type Engine interface {
	Catalog(ctx context.Context) ([]api.CatalogApp, error)
	Installed(ctx context.Context) ([]api.InstalledApp, error)
	Groups(ctx context.Context) ([]string, error)
	Review(ctx context.Context, app string, s catalog.Settings, user string) (engine.Review, error)
	Install(ctx context.Context, app string, s catalog.Settings, hash, user string) (op string, err error)
	Remove(ctx context.Context, app, user string) (op string, err error)
	Op(ctx context.Context, id string) (api.OpStatus, error)
	Activity(ctx context.Context) ([]engine.Op, error)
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

// Groups lists the dashboard groups an app may join.
func (c Client) Groups(ctx context.Context) ([]string, error) {
	var out api.Groups
	return out.Groups, c.get(ctx, "/v1/groups", &out)
}

// Review asks what an install of app with settings s would do.
func (c Client) Review(ctx context.Context, app string, s catalog.Settings, user string) (engine.Review, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out engine.Review
	return out, c.API.Do(ctx, "POST", "/v1/review", api.Request{App: app, Settings: &s, User: user}, &out)
}

// Install starts an install, as reviewed (hash), and returns its op's ID.
func (c Client) Install(ctx context.Context, app string, s catalog.Settings, hash, user string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var out api.Started
	return out.Op, c.API.Do(ctx, "POST", "/v1/install", api.Request{App: app, Settings: &s, Hash: hash, User: user}, &out)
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
