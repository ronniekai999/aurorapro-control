package page

import (
	"context"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// Engine is what the page asks the Store's engine. It is the Store
// invariant's list, read side first: the catalog and what's installed. The
// review, install and undo (2.2) and the activity (2.3) join it; never an
// image, a path or compose text, and never recover or abandon, which the
// engine answers to root only anyway.
type Engine interface {
	Catalog(ctx context.Context) ([]api.CatalogApp, error)
	Installed(ctx context.Context) ([]engine.Record, error)
}

// Client is the Engine over the engine's socket.
type Client struct {
	API *api.Client
}

// readTimeout bounds a read from the engine, so a stuck engine can't hold a
// page request open.
const readTimeout = 15 * time.Second

// Catalog lists the catalog's apps.
func (c Client) Catalog(ctx context.Context) ([]api.CatalogApp, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var out []api.CatalogApp
	return out, c.API.Do(ctx, "GET", "/v1/catalog", nil, &out)
}

// Installed lists the Store's installed apps.
func (c Client) Installed(ctx context.Context) ([]engine.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var out []engine.Record
	return out, c.API.Do(ctx, "GET", "/v1/installed", nil, &out)
}
