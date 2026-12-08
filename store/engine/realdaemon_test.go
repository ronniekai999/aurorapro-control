package engine

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
type realDocker struct{ host string }

func (r realDocker) cmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	// Select the scratch daemon and let each fixture's own files choose its
	// Compose project, profiles and environment. Keep DOCKER_CONFIG for plugins.
	c.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "COMPOSE_") || strings.HasPrefix(kv, "DOCKER_CONTEXT=") || strings.HasPrefix(kv, "DOCKER_HOST=")
	})
	c.Env = append(c.Env, "DOCKER_HOST="+r.host)
	return c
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

// With STORE_SCRATCH_DOCKER naming a scratch Docker daemon's socket
// (unix:///...: never the server's, nor one whose images matter), an old
// candidate pulled by its digest, as the check pulls, is removed once its
// tag goes, on whichever image store that daemon runs. On the containerd
// store RepoTags lists the image's digest reference too, so counting its
// entries would keep every old candidate for good (PR #44's second review,
// measured on dockerd 29.9.3). It pulls hello-world from Docker Hub. Run it
// against each store: dockerd --feature containerd-snapshotter=true, and
// =false, each with its own --data-root, --exec-root and -H, and --label
// aurora-store-scratch=yes (scratchDaemon refuses one without). STORE_SCRATCH_IMAGE
// names another image to use (a tag on a local registry, away from Docker
// Hub's anonymous limit).
func TestOldCandidatesGoOnARealDaemon(t *testing.T) {
	host := scratchDaemon(t)
	ctx := context.Background()
	d := realDocker{host: host}
	e := New(t.TempDir(), t.TempDir(), d, nil)
	sh := func(args ...string) string {
		t.Helper()
		out, err := d.Output(ctx, "docker", args...)
		if err != nil {
			t.Fatalf("docker %v: %v", args, err)
		}
		return strings.TrimSpace(out)
	}
	pull := func(ref string) {
		t.Helper()
		if out, err := d.Run(ctx, "docker", "pull", "-q", ref); err != nil {
			// Docker Hub's anonymous limit answers toomanyrequests: run it later.
			t.Fatalf("docker pull %s: %v: %s", ref, err, strings.TrimSpace(out))
		}
	}
	entry := "zz-scratch-test-" + testRun
	img := os.Getenv("STORE_SCRATCH_IMAGE") // a tag on a local registry, say, away from Docker Hub's limit
	if img == "" {
		img = "hello-world:latest"
	}
	pull(img)
	rd := sh("image", "inspect", "--format", "{{index .RepoDigests 0}}", img)
	ref := rd // repo@sha256:...: the repository's own name for it
	sh("image", "rm", img)
	pull(ref)
	id := sh("image", "inspect", "--format", "{{.Id}}", ref)
	sh("tag", id, candidateTag(entry))
	t.Cleanup(func() { _, _ = d.Run(context.Background(), "docker", "image", "rm", candidateTag(entry), ref) })
	if n, err := e.tagCount(ctx, id); n != 1 || err != nil {
		t.Fatalf("tagged: %d tags, %v (RepoTags %s)", n, err, sh("image", "inspect", "--format", "{{json .RepoTags}}", id))
	}
	e.untagCandidate(ctx, entry)
	if out, err := d.Output(ctx, "docker", "image", "inspect", "--format", "{{json .RepoTags}}", id); err == nil {
		t.Fatalf("the old candidate stays, known as %s", strings.TrimSpace(out))
	}
}
