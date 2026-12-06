package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// firefoxDraft is LinuxServer's Firefox as Lumi proposes it: a desktop on
// the HTTP port of its 3000/3001 pair, with 1 GB of shared memory.
func firefoxDraft() catalog.Draft {
	return catalog.Draft{Image: "firefox", Summary: "Firefox Browser is a free and open-source web browser.",
		Category: "Web Browser", Version: "1460.0.0-ls12", Built: "2026-12-01", Port: 3000, Volumes: []string{"/config"},
		Desktop: true, ShmMiB: 1024}
}

// installFirefox proposes Firefox's draft and installs it as reviewed, and
// gives its compose file as the review showed it and as it was written.
func (w *world) installFirefox() (shown, written string) {
	w.t.Helper()
	w.run.image = draftImage("firefox", "1460.0.0-ls12")
	sd, err := w.e.Propose(firefoxDraft(), ProposerLumi)
	must(w.t, err)
	op, r, err := w.installDraft(sd.ID, catalog.Choices{})
	if err != nil || op.State != "done" {
		w.t.Fatalf("install: %v %+v", err, op)
	}
	b, err := os.ReadFile(w.path("apps/firefox/compose.yaml"))
	must(w.t, err)
	return strings.Join(fileNamed(w.t, r, "compose.yaml").Lines, "\n") + "\n", string(b)
}

// A desktop draft is kept with its two fields, listed with them, and
// installed with its shared memory in its compose file, as its review
// showed it. A draft kept before the fields existed reads as no desktop
// and no shared memory.
func TestADesktopDraftIsInstalledWithItsSharedMemory(t *testing.T) {
	w := newWorld(t)
	shown, written := w.installFirefox()
	if shown != written {
		t.Errorf("written:\n%s\nshown:\n%s", written, shown)
	}
	if strings.Count(written, "shm_size") != 1 || !strings.Contains(written, "\n    shm_size: \"1024m\"\n") || !strings.Contains(written, `"127.0.0.1:9100:3000"`) {
		t.Errorf("compose file:\n%s", written)
	}
	ds, err := w.e.Drafts()
	must(t, err)
	if len(ds) != 1 || !ds[0].Draft.Desktop || ds[0].Draft.ShmMiB != 1024 {
		t.Fatalf("drafts: %+v", ds)
	}
	b, err := os.ReadFile(w.e.draftPath(ds[0].ID))
	must(t, err)
	if !strings.Contains(string(b), `"desktop": true`) || !strings.Contains(string(b), `"shm_mib": 1024`) {
		t.Errorf("the kept draft:\n%s", b)
	}

	// A draft kept by an engine before the fields: the same file, without
	// them, and nothing else changed.
	old := strings.NewReplacer(",\n    \"desktop\": true", "", ",\n    \"shm_mib\": 1024", "").Replace(string(b))
	if old == string(b) || strings.Contains(old, "desktop") || strings.Contains(old, "shm_mib") {
		t.Fatalf("not an older engine's file:\n%s", old)
	}
	must(t, os.WriteFile(w.e.draftPath(ds[0].ID), []byte(old), 0o600))
	ds, err = w.e.Drafts()
	must(t, err)
	if len(ds) != 1 || ds[0].Draft.Desktop || ds[0].Draft.ShmMiB != 0 {
		t.Fatalf("an older engine's draft: %+v", ds)
	}
}

// With STORE_COMPOSE naming Docker (with the compose plugin), the real
// compose reads a desktop draft's compose file as the engine writes it, and
// takes its shared memory as 1 GiB: compose's "m" is binary, as Docker's is.
// "docker compose config" needs no daemon.
func TestComposeTakesADesktopDraftsSharedMemory(t *testing.T) {
	docker := os.Getenv("STORE_COMPOSE")
	if docker == "" {
		t.Skip("set STORE_COMPOSE to the docker binary to read the compose file with the real compose")
	}
	w := newWorld(t)
	_, written := w.installFirefox()
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(written), 0o600))
	out, err := exec.Command(docker, "compose", "-f", filepath.Join(dir, "compose.yaml"), "config", "--format", "json").Output()
	if err != nil {
		t.Fatalf("docker compose config: %v", err)
	}
	var got struct {
		Services map[string]struct {
			ShmSize json.RawMessage `json:"shm_size"`
		} `json:"services"`
	}
	must(t, json.Unmarshal(out, &got))
	if s := strings.Trim(string(got.Services["firefox"].ShmSize), `"`); s != "1073741824" {
		t.Fatalf("shm_size %s, want 1073741824 (1 GiB):\n%s", got.Services["firefox"].ShmSize, out)
	}
}

// A desktop draft's review says what it is (desktop drafts, step 1.2): the
// five desktop risks in place of a draft's unknown login and, with the stack
// network on, what the apps there get. A draft that isn't a desktop keeps
// both of a draft's own lines.
func TestADesktopDraftsReviewSaysWhatItIs(t *testing.T) {
	w := newWorld(t)
	sd, err := w.e.Propose(firefoxDraft(), ProposerLumi)
	must(t, err)
	stack := "It joins the stack's network (mediastack_default) as you chose in the review, to reach the stack's apps by name. " +
		"Every app there (the arrs, Seerr, Lumi and its tools, other Store apps) can open its desktop directly, without Tinyauth: " +
		"it has no login of its own, so they get a root terminal in it. As root there, with Docker's default network rights, it " +
		"could also watch or imitate traffic between the stack's apps. It can reach their ports too, Homepage's (no login) among them."
	for _, c := range []catalog.Choices{{}, {StackNetwork: true}} {
		r, err := w.e.ReviewDraft(t.Context(), sd.ID, c, nil)
		must(t, err)
		want := append([]string(nil), catalog.DesktopRisks()...)
		if c.StackNetwork {
			want = append(want, stack)
		}
		if strings.Join(r.Risks, "\n") != strings.Join(want, "\n") {
			t.Errorf("choices %+v: risks\n%q\nwant\n%q", c, r.Risks, want)
		}
		if got := strings.Join(r.Risks, " "); strings.Contains(got, "is unknown") || strings.Contains(got, "Every app there can reach firefox") {
			t.Errorf("choices %+v: a draft's unknown login in a desktop's risks: %q", c, r.Risks)
		}
	}
	plain, err := w.e.Propose(freshRSSDraft(), ProposerLumi)
	must(t, err)
	r, err := w.e.ReviewDraft(t.Context(), plain.ID, catalog.Choices{StackNetwork: true}, nil)
	must(t, err)
	if got := strings.Join(r.Risks, " "); !strings.Contains(got, "Whether it has a login of its own is unknown") ||
		!strings.Contains(got, "whether freshrss has a login of its own is unknown") || strings.Contains(got, "root terminal") {
		t.Errorf("a draft that isn't a desktop: %q", r.Risks)
	}
}
