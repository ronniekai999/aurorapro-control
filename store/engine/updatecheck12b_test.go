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
		// The mark stays while the app's tag names the image that failed, so
		// the next checks offer the fix again rather than that image (PR #49's
		// review: a second check took the candidate tag back to it, removed
		// the fix, and offered the failed image as a plain update).
		for i := 1; i <= 3; i++ {
			if i > 1 {
				if err := e.NightlyCheck(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			s := stateOf(t, e, "sonarr")
			if s.State != StateUpdate || s.Candidate != iid("f") || s.Digest != dg("c") || s.Failed != dg("b") || s.Reason != ReasonNewImage {
				t.Fatalf("check %d: sonarr: %+v", i, s)
			}
			if d.image(candidateTag("sonarr")) != iid("f") {
				t.Errorf("check %d: the candidate tag names %s", i, d.image(candidateTag("sonarr")))
			}
			if d.image(ref) != iid("e") {
				t.Errorf("check %d: the app's own tag moved", i)
			}
			if d.removed[iid("f")] {
				t.Fatalf("check %d: the fix was removed", i)
			}
		}
		if n := d.count(" pull ", ""); n != 1 {
			t.Errorf("the fix was downloaded %d times", n)
		}
		// Once the registry names the failed image again, it reads failed
		// last time again, and the fix it no longer names goes.
		reg.digests[ref] = dg("b")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("e") || s.Failed != dg("b") {
			t.Errorf("once the registry names the failed image: %+v", s)
		}
		if !d.removed[iid("f")] {
			t.Error("the fix the registry no longer names stayed")
		}
	})
	t.Run("a fix, then a check in doubt", func(t *testing.T) {
		// A check that can't tell (the registry silent) keeps the offer as it
		// was, reading unreadable as any entry does, and never moves the
		// candidate tag back to the failed image nor removes the fix (PR
		// #49's review).
		e, d, reg := setup(t)
		reg.digests[ref] = dg("c")
		d.pulls["example.com/sonarr@"+dg("c")] = iid("f")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		reg.mu.Lock()
		delete(reg.digests, ref)
		reg.mu.Unlock()
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := stateOf(t, e, "sonarr")
		if s.State != StateUnreadable || s.Candidate != iid("f") || s.Failed != dg("b") || s.Digest != dg("c") {
			t.Errorf("in doubt: %+v", s)
		}
		if d.image(candidateTag("sonarr")) != iid("f") || d.removed[iid("f")] {
			t.Error("the fix's candidate tag moved, or the fix was removed")
		}
		reg.mu.Lock()
		reg.digests[ref] = dg("c")
		reg.mu.Unlock()
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateUpdate || s.Candidate != iid("f") || s.Failed != dg("b") {
			t.Errorf("once it answers again: %+v", s)
		}
		if n := d.count(" pull ", ""); n != 1 {
			t.Errorf("the fix was downloaded %d times", n)
		}
	})
	t.Run("a fix, then the update fails", func(t *testing.T) {
		// The fix's own failure is what the entry reads after it.
		e, d, reg := setup(t)
		reg.digests[ref] = dg("c")
		d.pulls["example.com/sonarr@"+dg("c")] = iid("f")
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		u, err := e.readUpdates()
		must(t, err)
		for i := range u.Entries {
			if u.Entries[i].Name == "sonarr" {
				s := &u.Entries[i]
				s.State, s.Failed = StateFailed, s.candidateKey()
			}
		}
		must(t, e.writeUpdates(u))
		d.images[ref] = d.containers["sonarr"].id // the put-back tags the old image back
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("f") || s.Failed != dg("c") {
			t.Errorf("sonarr: %+v", s)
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

func TestAFixIsOfferedWhenTheFailedTagWasRecordedByImageID(t *testing.T) {
	e, d, reg := updFixture(t)
	const ref = "example.com/sonarr:latest"
	failed, fixed := iid("e"), iid("f")
	mark := "id:" + failed
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", Failed: mark, Candidate: failed}}}))
	d.images[ref] = failed
	d.images[candidateTag("sonarr")] = failed
	reg.digests[ref] = dg("c")
	d.pulls["example.com/sonarr@"+dg("c")] = fixed

	for _, want := range []string{StateUpdate, StateUpdate, StateUnreadable, StateUpdate} {
		if want == StateUnreadable {
			delete(reg.digests, ref)
		} else {
			reg.digests[ref] = dg("c")
		}
		must(t, e.NightlyCheck(context.Background()))
		s := stateOf(t, e, "sonarr")
		if s.State != want || s.Candidate != fixed || s.Digest != dg("c") || s.Failed != mark {
			t.Fatalf("want %s, got %+v", want, s)
		}
		if d.image(candidateTag("sonarr")) != fixed || d.image(ref) != failed {
			t.Fatal("the fix lost its candidate tag or the app's tag moved")
		}
	}
	if n := d.count(" pull ", ""); n != 1 {
		t.Errorf("downloaded the fix %d times", n)
	}

	// Docker can refuse the tag move for a newly downloaded replacement.
	// The existing fix must remain available for a subsequent check.
	reg.digests[ref] = dg("d")
	d.pulls["example.com/sonarr@"+dg("d")] = iid("9")
	d.failTag = true
	must(t, e.NightlyCheck(context.Background()))
	s := stateOf(t, e, "sonarr")
	if s.State != StateUnreadable || s.Candidate != fixed || s.Failed != mark || d.image(candidateTag("sonarr")) != fixed {
		t.Fatalf("after a failed retag: %+v", s)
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

// PR #49's review, round 3: what pins each of rule 2's no-answers and doubts
// once the image that failed is back on an entry's tag.
func TestAFailedImageBackOnTheTagIsNeverOfferedAsItsOwnFix(t *testing.T) {
	ref := "example.com/sonarr:latest"
	setup := func(t *testing.T, prev EntryState) (*Engine, *updDocker, *updRegistry) {
		e, d, reg := updFixture(t)
		prev.Name = "sonarr"
		must(t, e.writeUpdates(Updates{Entries: []EntryState{prev}}))
		d.images[ref] = iid("e") // a pull outside the Store put the failed image on the tag
		d.digests[iid("e")] = []string{"example.com/sonarr@" + dg("b")}
		return e, d, reg
	}
	marked := EntryState{Failed: dg("b"), Candidate: iid("e"), Digest: dg("b")}
	failedAgain := func(t *testing.T, e *Engine) {
		t.Helper()
		if err := e.NightlyCheck(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := stateOf(t, e, "sonarr"); s.State != StateFailed || s.Candidate != iid("e") || s.Failed != dg("b") {
			t.Errorf("sonarr: %+v", s)
		}
	}
	// The registry names a digest whose image is, once downloaded, the one
	// that failed or the one running (another digest of the same image):
	// neither is a fix.
	t.Run("the registry's digest brings the failed image", func(t *testing.T) {
		e, d, reg := setup(t, marked)
		reg.digests[ref] = dg("d")
		d.pulls["example.com/sonarr@"+dg("d")] = iid("e")
		failedAgain(t, e)
	})
	t.Run("the registry's digest brings the running image", func(t *testing.T) {
		e, d, reg := setup(t, marked)
		reg.digests[ref] = dg("d")
		d.pulls["example.com/sonarr@"+dg("d")] = d.containers["sonarr"].id
		failedAgain(t, e)
	})
	// No room: nothing is downloaded, and it reads failed last time.
	t.Run("no room for the fix", func(t *testing.T) {
		e, d, reg := setup(t, marked)
		reg.digests[ref] = dg("c")
		d.pulls["example.com/sonarr@"+dg("c")] = iid("f")
		e.freeSpace = func(string) (uint64, error) { return 1 << 30, nil }
		failedAgain(t, e)
		if d.saw(" pull ") {
			t.Error("something was downloaded")
		}
	})
	// A check in doubt with no fix offered before (no candidate recorded:
	// the failed image came back after its candidate went) reads failed last
	// time, never unreadable.
	t.Run("in doubt, with no candidate recorded", func(t *testing.T) {
		e, _, reg := setup(t, EntryState{Failed: dg("b")})
		delete(reg.digests, ref)
		failedAgain(t, e)
	})
}

// Rule 7: a recorded candidate the candidate tag no longer names (a stop
// between a tag's move and the list's write) goes too, once its entry has
// been missing a week.
func TestARecordedCandidateTheTagNoLongerNamesGoesAfterAWeek(t *testing.T) {
	e, d, _ := updFixture(t)
	now := time.Date(2026, 12, 8, 3, 17, 0, 0, time.UTC)
	e.Now = func() time.Time { return now }
	must(t, e.writeUpdates(Updates{Entries: []EntryState{{Name: "sonarr", State: StateMissing,
		Since: now.Add(-8 * 24 * time.Hour), Candidate: iid("e"), Digest: dg("b")}}}))
	d.images["example.com/sonarr@"+dg("b")] = iid("e") // its digest reference alone
	d.images[candidateTag("sonarr")] = iid("f")        // the tag on another image
	d.images["example.com/sonarr@"+dg("c")] = iid("f")
	delete(d.containers, "sonarr")
	delete(d.containers, "sonarr4k")
	if err := e.NightlyCheck(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := stateOf(t, e, "sonarr"); s.State != StateMissing || s.Candidate != "" {
		t.Errorf("sonarr: %+v", s)
	}
	if !d.removed[iid("e")] || !d.removed[iid("f")] {
		t.Errorf("removed: %v", d.removed)
	}
}
