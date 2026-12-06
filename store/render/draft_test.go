package render

import (
	"strconv"
	"strings"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// freshRSS is a draft as Lumi proposes LinuxServer's FreshRSS: no desktop,
// no shared memory.
func freshRSS() catalog.Draft {
	return catalog.Draft{Image: "freshrss", Summary: "A free, self-hostable aggregator for RSS feeds.",
		Category: "RSS", Version: "1.30.4-ls331", Built: "2026-11-15", Port: 80, Volumes: []string{"/config"}}
}

// lidarr is a library app's draft, with a left-out item.
func lidarr() catalog.Draft {
	return catalog.Draft{Image: "lidarr", Summary: "Lidarr is a music collection manager for Usenet and BitTorrent users.",
		Category: "Downloaders,Media Servers", Version: "3.1.0.4875-ls36", Built: "2026-11-15", Port: 8686,
		Volumes: []string{"/config", "/music", "/downloads"}, LeftOut: []string{"/books (optional)"}}
}

// firefox is a desktop's draft as Lumi proposes LinuxServer's Firefox: its
// HTTP port of the 3000/3001 pair, and 1 GB of shared memory.
func firefox() catalog.Draft {
	return catalog.Draft{Image: "firefox", Summary: "Firefox Browser is a free and open-source web browser.",
		Category: "Web Browser", Version: "1460.0.0-ls12", Built: "2026-11-15", Port: 3000,
		Volumes: []string{"/config"}, Desktop: true, ShmMiB: 1024}
}

// Every catalog app's compose file is pinned byte for byte, so a new part
// (shared memory) that a catalog app doesn't ask for leaves it as it was.
func TestEveryCatalogAppsComposeFileIsPinned(t *testing.T) {
	for _, a := range catalog.Apps {
		golden(t, a.ID+".compose.yaml", Compose(a, a.Defaults(), st, false))
	}
}

// A draft without the desktop fields gets the compose file it got before
// they existed, under every choice.
func TestADraftsComposeFileIsAsBefore(t *testing.T) {
	a := freshRSS().App(9105, catalog.Choices{}, catalog.ProposerLumi)
	golden(t, "draft-freshrss.compose.yaml", Compose(a, a.Defaults(), st, false))
	a = lidarr().App(9106, catalog.Choices{LibraryWrite: true, StackNetwork: true}, catalog.ProposerRoot)
	golden(t, "draft-lidarr.compose.yaml", Compose(a, a.Defaults(), st, false))
}

// A desktop draft's shared memory is its compose file's shm_size, in MiB
// ("m" is compose's binary unit: 1024m is 1 GiB), and nothing else changes:
// the file is a draft's without it but for that one line.
func TestADesktopDraftGetsItsSharedMemory(t *testing.T) {
	a := firefox().App(9107, catalog.Choices{}, catalog.ProposerLumi)
	got := Compose(a, a.Defaults(), st, false)
	golden(t, "draft-firefox.compose.yaml", got)
	if n := strings.Count(got, "shm_size"); n != 1 || !strings.Contains(got, "\n    shm_size: \"1024m\"\n") {
		t.Fatalf("shm_size %d times:\n%s", n, got)
	}
	plain := a
	plain.ShmMiB = 0
	if without := Compose(plain, plain.Defaults(), st, false); strings.Replace(got, "    shm_size: \"1024m\"\n", "", 1) != without {
		t.Errorf("more than the shm_size line differs:\n%s\n---\n%s", got, without)
	}
	for _, n := range []int{64, 1536, 2048} {
		a.ShmMiB = n
		if c := Compose(a, a.Defaults(), st, false); !strings.Contains(c, "    shm_size: \""+strconv.Itoa(n)+"m\"\n") {
			t.Errorf("%d MiB:\n%s", n, c)
		}
	}
}
