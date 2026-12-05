package system

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheRegistryIsAskedThroughTheDaemonsSocketWithoutAPull(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	var paths []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/distribution/lscr.io/linuxserver/sonarr:latest/json":
			w.Write([]byte(`{"Descriptor":{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"` + digest + `","size":1},"Platforms":[]}`))
		case "/distribution/caddy:2/json":
			w.Write([]byte(`{"Descriptor":{"digest":"not a digest"}}`))
		default:
			http.Error(w, "no such image", 404)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()
	r := Registry{Socket: sock}
	ctx := context.Background()
	got, err := r.Digest(ctx, "lscr.io/linuxserver/sonarr:latest")
	if err != nil || got != digest {
		t.Fatalf("Digest: %q %v", got, err)
	}
	if _, err := r.Digest(ctx, "example.com/gone:latest"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a 404: %v", err)
	}
	if _, err := r.Digest(ctx, "caddy:2"); err == nil {
		t.Error("an answer without a digest is refused")
	}
	if _, err := r.Digest(ctx, "x/../../containers/json?a=1"); err == nil {
		t.Error("only an image reference is asked for")
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "GET /distribution/") {
			t.Errorf("it asked the daemon for %s", p)
		}
	}
}
