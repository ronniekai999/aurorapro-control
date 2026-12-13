package manifest

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const live = "sha256:4851e54a46b206517c574821bb5cc67f170d2156041e9fbc4c9193b45e84a75b"
const next = "sha256:ba5419d52b77fc3e52d78418342ed27f009d9d36dbae790d12a5dfbbde1b4ab7"
const shared = "sha256:fc9cbc100585871d18d4e451cca7021785c90a7006087427ae5ceb3e4efe6424"

func answer(id, items string) string { return fmt.Sprintf(`{"Id":%q,"Manifests":[%s]}`, id, items) }
func image(os, arch string) string {
	return fmt.Sprintf(`{"Kind":"image","Available":true,"ID":%q,"ImageData":{"Platform":{"os":%q,"architecture":%q}}}`, shared, os, arch)
}

func TestCaddyIndexesAndAmbiguity(t *testing.T) {
	m := image("linux", "amd64")
	for _, id := range []string{live, next} {
		body := answer(id, image("linux", "arm64")+","+m+`,{"Kind":"attestation","Available":true},{"Kind":"image","Available":false}`)
		if got := selectManifest(strings.NewReader(body), id, "linux", "amd64"); got != shared {
			t.Fatalf("%s got %s", id, got)
		}
	}
	for _, data := range []string{
		answer(next, m), answer(live, ""), answer(live, m+","+m),
		answer(live, image("linux", "arm64")), answer(live, image("windows", "amd64")),
		answer(live, strings.Replace(m, "true", "false", 1)),
		answer(live, strings.Replace(m, shared, "bad", 1)),
		answer(live, `{"Kind":"image","Available":true}`), answer(live, m) + "!", "{",
	} {
		if got := selectManifest(strings.NewReader(data), live, "linux", "amd64"); got != "" {
			t.Errorf("accepted %q", data)
		}
	}
}

func TestLocalDaemon(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.RequestURI != "/images/"+live+"/json?manifests=true" {
			t.Errorf("unexpected %s %s", r.Method, r.RequestURI)
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, answer(live, image(runtime.GOOS, runtime.GOARCH)))
	})}
	go srv.Serve(ln)
	defer srv.Close()
	if got := Local(context.Background(), socket, live); got != shared {
		t.Fatal(got)
	}
	if Local(context.Background(), socket, "caddy:2") != "" {
		t.Fatal("accepted a tag")
	}
}
