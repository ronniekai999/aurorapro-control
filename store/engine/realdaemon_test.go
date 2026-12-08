package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// scratchLabel is the label a scratch daemon must carry (dockerd --label, or
// "labels" in its daemon.json) before a test here makes, removes or tags
// anything on it: a socket's path alone can't say the daemon isn't one whose
// containers and images matter (CI's runner points the path at its own
// daemon, which it labels).
const scratchLabel = "aurora-store-scratch=yes"

// scratchDaemon is STORE_SCRATCH_DOCKER, once it names a socket other than
// the default one and the daemon there says it's a scratch one
// (scratchLabel); the test is skipped while it's unset.
func scratchDaemon(t *testing.T) string {
	t.Helper()
	host := os.Getenv("STORE_SCRATCH_DOCKER")
	if host == "" {
		t.Skip("set STORE_SCRATCH_DOCKER to a scratch Docker daemon's socket (unix:///...) to run this")
	}
	if !strings.HasPrefix(host, "unix:///") || host == "unix:///var/run/docker.sock" || host == "unix:///run/docker.sock" {
		t.Fatalf("STORE_SCRATCH_DOCKER=%s: a scratch daemon's own socket, never the default one", host)
	}
	out, err := realDocker{host: host}.Output(context.Background(), "docker", "info", "--format", "{{json .Labels}}")
	if err != nil {
		t.Fatalf("STORE_SCRATCH_DOCKER=%s: docker info: %v", host, err)
	}
	var labels []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &labels); err != nil || !slices.Contains(labels, scratchLabel) {
		t.Fatalf("STORE_SCRATCH_DOCKER=%s: the daemon there doesn't carry the label %s (its labels: %s), so it isn't taken for a scratch one", host, scratchLabel, strings.TrimSpace(out))
	}
	return host
}

// TestMain removes the real-Docker tests' fake app build folder once every
// test has run (here, not in realupdate_test.go, whose Test functions CI
// lists as the real-Docker tests it needs a PASS line for).
func TestMain(m *testing.M) {
	code := m.Run()
	if fakeApp.dir != "" {
		os.RemoveAll(filepath.Dir(fakeApp.dir))
	}
	os.Exit(code)
}

// realDocker runs the docker CLI as it is, for the tests on a scratch daemon.
type realDocker struct {
	host      string
	buildxDir string
}

func (r realDocker) cmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	if name == "docker" {
		args = append([]string{"--host", r.host}, args...)
	}
	c := exec.CommandContext(ctx, name, args...)
	// Select the scratch daemon and let each fixture's own files choose its
	// Compose project, profiles and environment. Keep DOCKER_CONFIG for plugins.
	c.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "COMPOSE_") || strings.HasPrefix(kv, "DOCKER_CONTEXT=") ||
			strings.HasPrefix(kv, "DOCKER_HOST=") || strings.HasPrefix(kv, "BUILDX_") || strings.HasPrefix(kv, "BUILDKIT_")
	})
	c.Env = append(c.Env, "DOCKER_HOST="+r.host)
	if r.buildxDir != "" {
		c.Env = append(c.Env, "BUILDX_CONFIG="+r.buildxDir)
	}
	return c
}

// Use the Docker driver's built-in builder on this daemon. Explicit selection
// and a private Buildx directory also exclude configured or selected builders.
func (r realDocker) buildCmd(ctx context.Context, args ...string) *exec.Cmd {
	return r.cmd(ctx, "docker", append([]string{"buildx", "--builder", "default", "build"}, args...)...)
}

func (r realDocker) build(t *testing.T, args ...string) {
	t.Helper()
	if r.buildxDir == "" {
		t.Fatal("scratch image builds require private Buildx state")
	}
	if out, err := r.buildCmd(context.Background(), args...).CombinedOutput(); err != nil {
		t.Fatalf("scratch image build: %v\n%s", err, out)
	}
}

func TestScratchBuildsSelectTheScratchDaemonsBuilder(t *testing.T) {
	for _, key := range []string{"BUILDX_BUILDER", "BUILDX_CONFIG", "BUILDX_METADATA_WARNINGS", "BUILDKIT_HOST", "DOCKER_CONTEXT", "DOCKER_HOST"} {
		t.Setenv(key, "foreign-setting")
	}
	r := realDocker{host: "unix:///scratch.sock", buildxDir: t.TempDir()}
	for _, args := range [][]string{{"-t", "localhost/test:v1", "."}, {"--platform", "linux/amd64,linux/arm64", "--push", "."}} {
		cmd := r.buildCmd(context.Background(), args...)
		want := append([]string{"--host", r.host, "buildx", "--builder", "default", "build"}, args...)
		if !slices.Equal(cmd.Args[1:], want) || !slices.Contains(cmd.Env, "BUILDX_CONFIG="+r.buildxDir) {
			t.Fatalf("scratch build command: %v", cmd.Args)
		}
		for _, kv := range cmd.Env {
			if strings.HasSuffix(kv, "=foreign-setting") {
				t.Errorf("scratch build inherited %s", strings.SplitN(kv, "=", 2)[0])
			}
		}
	}
}

func TestScratchDockerSelectsItsOwnDaemonAndComposeFiles(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///other.sock")
	t.Setenv("DOCKER_CONTEXT", "other")
	t.Setenv("DOCKER_CONFIG", "/scratch/plugins")
	t.Setenv("COMPOSE_PROJECT_NAME", "other-project")
	t.Setenv("COMPOSE_PROFILES", "other-profile")
	d := realDocker{host: "unix:///scratch.sock"}
	env := d.cmd(context.Background(), "docker", "compose", "config").Env
	if !slices.Contains(env, "DOCKER_HOST="+d.host) || !slices.Contains(env, "DOCKER_CONFIG=/scratch/plugins") {
		t.Fatal("scratch daemon or CLI plugin configuration missing")
	}
	for _, setting := range []string{"DOCKER_HOST=unix:///other.sock", "DOCKER_CONTEXT=other", "COMPOSE_PROJECT_NAME=other-project", "COMPOSE_PROFILES=other-profile"} {
		if slices.Contains(env, setting) {
			t.Errorf("inherited %s", setting)
		}
	}
}

func (r realDocker) Run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := r.cmd(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func (r realDocker) Output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := r.cmd(ctx, name, args...).Output()
	return string(out), err
}

func (r realDocker) sh(t *testing.T, args ...string) string {
	t.Helper()
	out, err := r.Output(context.Background(), "docker", args...)
	if err != nil {
		t.Fatalf("docker %v: %v", args, err)
	}
	return strings.TrimSpace(out)
}

// Its image is preloaded on the scratch daemon. Every scenario owns its
// registry, including its port and storage, and removes it by container ID.
const scratchRegistryImage = "registry@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"

func (r realDocker) testRegistry(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("aurora-store-test-%s-registry-%d", testRun, stackSeq.Add(1))
	id := r.sh(t, "create", "--pull=never", "--name", name, "--publish", "127.0.0.1::5000", "--tmpfs", "/var/lib/registry", scratchRegistryImage)
	t.Cleanup(func() {
		if out, err := r.Run(context.Background(), "docker", "rm", "-f", "-v", id); err != nil {
			t.Errorf("remove fixture registry %s: %v %s", name, err, strings.TrimSpace(out))
		}
	})
	r.sh(t, "start", id)
	addr := r.sh(t, "port", id, "5000/tcp")
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("scratch registry has no loopback address: %q", addr)
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://" + addr + "/v2/")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 && resp.Header.Get("Docker-Distribution-API-Version") == "registry/2.0" {
				return addr
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("scratch registry %s did not answer at %s", name, addr)
	return ""
}

// With STORE_SCRATCH_DOCKER naming a scratch Docker daemon's socket
// (unix:///...: never the server's, nor one whose images matter), an old
// candidate pulled by its digest, as the check pulls, is removed once its
// tag goes, on whichever image store that daemon runs. On the containerd
// store RepoTags lists the image's digest reference too, so counting its
// entries would keep every old candidate for good (PR #44's second review,
// measured on dockerd 29.9.3). The test pushes its own source to a
// disposable registry and pulls only that repository's digest. Run it
// against each store: dockerd --feature containerd-snapshotter=true, and
// =false, each with its own --data-root, --exec-root and -H, and --label
// aurora-store-scratch=yes (scratchDaemon refuses one without).
func TestOldCandidatesGoOnARealDaemon(t *testing.T) {
	d := scratchHost(t)
	ctx := context.Background()
	e := New(t.TempDir(), t.TempDir(), d, nil)
	entry := "zz-scratch-test-" + testRun
	reg := d.testRegistry(t)
	repo := reg + "/aurora-store-test-" + testRun + "/old-candidate"
	source := repo + ":source"
	if existing := d.sh(t, "image", "ls", "--quiet", "--digests", repo); existing != "" {
		t.Fatalf("fixture repository %s already has local images", repo)
	}
	must(t, checkScratchCandidates(ctx, d, candidateTag(entry)))
	buildDir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(buildDir, "Dockerfile"), []byte("FROM scratch\nCOPY fixture /fixture\n"), 0o600))
	input := filepath.Join(buildDir, "fixture")
	must(t, os.WriteFile(input, []byte("candidate "+testRun), 0o600))
	d.build(t, "-q", "--provenance=false", "--label", testLabel(), "-t", source, buildDir)
	d.sh(t, "push", "-q", source)
	registry := scratchRegistry{sock: strings.TrimPrefix(d.host, "unix://")}
	digest, err := registry.Digest(ctx, source)
	if err != nil || !digestRE.MatchString(digest) {
		t.Fatalf("the digest of this test's source image: %q (%v)", digest, err)
	}
	ref := repo + "@" + digest
	d.sh(t, "image", "rm", source)
	d.sh(t, "pull", "-q", ref)
	id := d.sh(t, "image", "inspect", "--format", "{{.Id}}", ref)

	// An unrelated image must keep its tag while the candidate goes away.
	sentinel := "localhost/aurora-store-test-" + testRun + "/unrelated:keep"
	if existing := d.sh(t, "image", "ls", "--quiet", sentinel); existing != "" {
		t.Fatalf("fixture tag %s already exists", sentinel)
	}
	must(t, os.WriteFile(input, []byte("unrelated "+testRun), 0o600))
	d.build(t, "-q", "--label", testLabel(), "-t", sentinel, buildDir)
	sentinelID := d.sh(t, "image", "inspect", "--format", "{{.Id}}", sentinel)
	d.sh(t, "tag", id, candidateTag(entry))
	if n, err := e.tagCount(ctx, id); n != 1 || err != nil {
		t.Fatalf("tagged: %d tags, %v (RepoTags %s)", n, err, d.sh(t, "image", "inspect", "--format", "{{json .RepoTags}}", id))
	}
	e.untagCandidate(ctx, entry)
	if out, err := d.Output(ctx, "docker", "image", "inspect", "--format", "{{json .RepoTags}}", id); err == nil {
		t.Fatalf("the old candidate stays, known as %s", strings.TrimSpace(out))
	}
	if got := d.sh(t, "image", "inspect", "--format", "{{.Id}}", sentinel); got != sentinelID {
		t.Fatalf("unrelated tag %s moved from %s to %s", sentinel, sentinelID, got)
	}
}
