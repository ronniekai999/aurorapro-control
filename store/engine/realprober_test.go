package engine_test

// The real-Docker tests (realupdate_test.go) ask the apps with the engine's
// own prober, system.HTTP (its HealthAt and PlexVersion, as an update's
// probes run on the server): system imports the engine, so only this test
// package of its own can hand it over. Its install checks answer as passed:
// no real-Docker test installs an app (an app's key, its address through
// Caddy).

import (
	"context"

	"github.com/ronniekai999/aurorapro-control/store/engine"
	"github.com/ronniekai999/aurorapro-control/store/system"
)

type realHTTP struct{ system.HTTP }

func (realHTTP) Key(context.Context, int, string, string) error      { return nil }
func (realHTTP) Address(context.Context, string, string, bool) error { return nil }

// Both of an update's probes are system.HTTP's own.
var (
	_ engine.AddrProber    = realHTTP{}
	_ engine.VersionProber = realHTTP{}
)

func init() { engine.SetRealProber(realHTTP{}) }
