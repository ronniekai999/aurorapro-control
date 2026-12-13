// Package manifest identifies a local image's runnable content on the Store host.
package manifest

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"time"
)

var digest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Local reads an immutable image ID, never a movable tag. An empty result
// means no proof of equality. Never use a shared Docker socket by default:
// a scratch-daemon test must only talk to its own daemon.
func Local(ctx context.Context, socket, id string) string {
	if socket == "" || !digest.MatchString(id) {
		return ""
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://docker/images/"+id+"/json?manifests=true", nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	return selectManifest(resp.Body, id, runtime.GOOS, runtime.GOARCH)
}

func selectManifest(r io.Reader, id, os, arch string) string {
	var image struct {
		ID        string `json:"Id"`
		Manifests []struct {
			ID, Kind  string
			Available bool
			ImageData *struct {
				Platform struct{ OS, Architecture, Variant string }
			}
		}
	}
	const limit = 4 << 20
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &image) != nil || image.ID != id {
		return ""
	}
	// Multiple local platforms or variants can be selected differently by
	// Compose and Docker. Only a single, unambiguous native build is evidence.
	var found string
	for _, m := range image.Manifests {
		if !m.Available || m.Kind != "image" {
			continue
		}
		if found != "" || m.ImageData == nil || !digest.MatchString(m.ID) {
			return ""
		}
		p := m.ImageData.Platform
		if p.OS != os || p.Architecture != arch || p.Variant != "" && !(arch == "arm64" && p.Variant == "v8") {
			return ""
		}
		found = m.ID
	}
	return found
}
