package engine

import (
	"context"
	"testing"
	"time"
)

// Container updates 1.2b's two changes to the check (Ronnie, Dec 7).

// Rule 2: once a pull outside the Store has put the image that failed back on
// an entry's tag, the check still asks the registry, and offers the image it
// names when that's neither the failed image nor the one running: upstream's
// fix is offered without anyone pulling again. Any doubt (the registry
// silent, or naming the failed image or the running one) keeps the entry
// failed last time, as before.
func TestAFixShippedAfterAFailedImageCameBackOnTheTagIsOffered(t *testing.T) {
	ref := "example.com/sonarr:latest"
	setup := func(t *testing.T) (*Engine, *updDocker, *updRegistry) {
		e, d, reg := updFixture(t)
		must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}}}))
		d.images[ref] = iid("e") // a pull outside the Store put the failed image on the tag
		d.images["example.com/sonarr@"+dg("b")] = iid("e")
		d.digests[iid("e")] = []string{"example.com/sonarr@" + dg("b")}
		return e, d, reg
	}
	t.Run("a fix", func(t *testing.T) {
		e, d, reg := setup(t)
		reg.digests[ref] = dg("c")
		d.pulls["example.com/sonarr@"+dg("c")] = iid("f")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := stateOf(t, e, "sonarr")
		if s.State != StateUpdate || s.Candidate != iid("f") || s.Digest != dg("c") || s.Failed != "" || s.Reason != ReasonNewImage {
			t.Fatalf("sonarr: %+v", s)
		}
		if d.image(candidateTag("sonarr")) != iid("f") {
			t.Errorf("the candidate tag names %s", d.image(candidateTag("sonarr")))
		}
		if d.image(ref) != iid("e") {
			t.Error("the app's own tag moved")
		}
	})
	for what, set := range map[string]func(*updRegistry){
		"the registry names the failed image": func(r *updRegistry) { r.digests[ref] = dg("b") },
		"the registry names what runs":        func(r *updRegistry) { r.digests[ref] = dg("a") },
		"the registry is silent":              func(r *updRegistry) { delete(r.digests, ref) },
	} {
		t.Run(what, func(t *testing.T) {
			e, d, reg := setup(t)
			set(reg)
			if err := e.NightlyCheck(context.Background()); err != nil {
				t.Fatal(err)
			}
			s := stateOf(t, e, "sonarr")
			if s.State != StateFailed || s.Candidate != iid("e") || s.Failed != dg("b") {
				t.Errorf("sonarr: %+v", s)
			}
			if d.saw(" pull ") {
				t.Error("something was downloaded")
			}
		})
	}
}

// Rule 7: an entry that has read missing or stopped for over a week has its
// candidate untagged and removed, as rule 1 removes one (Plex's after stack
// remove plex). Its failed-last-time mark stays: it names the image, so it
// still holds if that image comes back.
func TestACandidateGoesOnceItsEntryHasBeenMissingOrStoppedAWeek(t *testing.T) {
	for _, state := range []string{StateMissing, StateStopped} {
		t.Run(state, func(t *testing.T) {
			e, d, reg := updFixture(t)
			now := time.Date(2026, 12, 8, 3, 17, 0, 0, time.UTC)
			e.Now = func() time.Time { return now }
			ref := "example.com/sonarr:latest"
			reg.digests[ref] = dg("b")
			d.pulls["example.com/sonarr@"+dg("b")] = iid("e")
			check := func() EntryState {
				t.Helper()
				if err := e.NightlyCheck(context.Background()); err != nil {
					t.Fatal(err)
				}
				return stateOf(t, e, "sonarr")
			}
			if s := check(); s.State != StateUpdate || s.Candidate != iid("e") {
				t.Fatalf("sonarr: %+v", s)
			}
			u, _ := e.UpdateList()
			for i := range u.Entries {
				if u.Entries[i].Name == "sonarr" {
					u.Entries[i].Failed = "id:" + iid("9") // a mark from an earlier candidate
				}
			}
			must(t, e.writeUpdates(u))
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				if state == StateMissing {
					delete(d.containers, svc)
					continue
				}
				c := d.containers[svc]
				c.running = false
				d.containers[svc] = c
			}
			first := now
			if s := check(); s.State != state || s.Candidate != iid("e") || !s.Since.Equal(first) {
				t.Fatalf("at first: %+v", s)
			}
			now = now.Add(7 * 24 * time.Hour)
			if s := check(); s.Candidate != iid("e") || !s.Since.Equal(first) || d.image(candidateTag("sonarr")) != iid("e") {
				t.Fatalf("a week on, not over it: %+v", s)
			}
			now = now.Add(time.Minute)
			s := check()
			if s.State != state || s.Candidate != "" || s.Digest != "" || s.Failed != "id:"+iid("9") {
				t.Fatalf("over a week: %+v", s)
			}
			if d.image(candidateTag("sonarr")) != "" {
				t.Error("the candidate tag stays")
			}
			if !d.removed[iid("e")] {
				t.Error("the candidate image stays, though nothing holds it")
			}
			// Back again: it reads as any entry does, and the week counts afresh.
			for _, svc := range []string{"sonarr", "sonarr4k"} {
				d.containers[svc] = updContainer{image: ref, id: d.images[ref], hash: hh("c"), running: true}
			}
			if s := check(); s.State != StateUpdate || !s.Since.IsZero() {
				t.Errorf("back: %+v", s)
			}
		})
	}
}
