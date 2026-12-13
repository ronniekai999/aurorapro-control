package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/internal/manifest"
)

// DockerSocket is the Docker daemon's own socket, which only root opens.
const DockerSocket = "/var/run/docker.sock"

// Registry asks the Docker daemon for the digest an image reference names in
// its registry now, without pulling: GET /distribution/{ref}/json over the
// daemon's socket (container updates, rule 1), never buildx or docker
// manifest, which the server's CLI may lack. For a multi-platform image the
// digest is its manifest list's (its index's).
type Registry struct {
	Socket string // "" for DockerSocket
}

var (
	registryRefRE = regexp.MustCompile(`^[a-z0-9][A-Za-z0-9._/:-]{0,254}$`)
	sha256RE      = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// LocalManifest compares by immutable local content on the same daemon as Digest.
func (r Registry) LocalManifest(ctx context.Context, id string) string {
	sock := r.Socket
	if sock == "" {
		sock = DockerSocket
	}
	return manifest.Local(ctx, sock, id)
}

// Digest is the registry's digest for ref.
func (r Registry) Digest(ctx context.Context, ref string) (string, error) {
	if !registryRefRE.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") {
		return "", errors.New("not an image reference")
	}
	sock := r.Socket
	if sock == "" {
		sock = DockerSocket
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}
	defer tr.CloseIdleConnections()
	c := &http.Client{Timeout: time.Minute, Transport: tr}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/distribution/"+ref+"/json", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", errors.New("the Docker daemon didn't answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the Docker daemon answered %d", resp.StatusCode)
	}
	var body struct {
		Descriptor struct {
			Digest string `json:"digest"`
		} `json:"Descriptor"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", errors.New("the Docker daemon's answer couldn't be read")
	}
	if !sha256RE.MatchString(body.Descriptor.Digest) {
		return "", errors.New("the Docker daemon's answer had no digest")
	}
	return body.Descriptor.Digest, nil
}
