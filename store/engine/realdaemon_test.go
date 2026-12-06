package engine

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// realDocker runs the docker CLI as it is, for TestOldCandidatesGoOnARealDaemon.
type realDocker struct{ host string }

func (r realDocker) cmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "DOCKER_HOST="+r.host)
	return c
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
// =false, each with its own --data-root, --exec-root and -H.
func TestOldCandidatesGoOnARealDaemon(t *testing.T) {
	host := os.Getenv("STORE_SCRATCH_DOCKER")
	if host == "" {
		t.Skip("set STORE_SCRATCH_DOCKER to a scratch Docker daemon's socket (unix:///...) to run this")
	}
	if !strings.HasPrefix(host, "unix:///") || host == "unix:///var/run/docker.sock" || host == "unix:///run/docker.sock" {
		t.Fatalf("STORE_SCRATCH_DOCKER=%s: a scratch daemon's own socket, never the default one", host)
	}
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
	const entry = "zz-scratch-test"
	pull("hello-world:latest")
	rd := sh("image", "inspect", "--format", "{{index .RepoDigests 0}}", "hello-world:latest")
	ref := "hello-world@" + rd[strings.LastIndex(rd, "@")+1:]
	sh("image", "rm", "hello-world:latest")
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
