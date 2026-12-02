package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// InstallDraft installs a waiting draft as reviewed: ReviewDraft with the
// same draft id, choices and settings s (nil: the draft's defaults), whose
// hash must still match, so nothing changed since it was shown (its port
// included). Drafts are installed from the Store page only (D2), so by must
// be the page's. It checks the draft again (CheckDraft, waiting), and
// records its draft id, host port and choices in the op and the record,
// with the pulled image's digest and version label in the op (D8). Like
// Install, it returns once the op is journaled; the op runs to the end, or
// is put back, on ctx: pass the engine's own lifetime.
func (e *Engine) InstallDraft(ctx context.Context, draftID string, c catalog.Choices, s *catalog.Settings, hash string, by Who, started func(opID string)) (Op, error) {
	if err := by.Check(); err != nil {
		return Op{}, err
	}
	if by.Via != "page" {
		return Op{}, errors.New("a draft is installed on the Store page only")
	}
	if !e.mu.TryLock() {
		return Op{}, ErrBusy
	}
	defer e.mu.Unlock()
	if err := e.ready(); err != nil {
		return Op{}, err
	}
	// Under mu from here to the op: only Discard changes a draft's file, and
	// it needs mu; a proposal for the same App ID is refused while this one
	// is waiting or installing (holdsID).
	r, a, err := e.reviewDraftApp(ctx, draftID, c, s)
	if err != nil {
		return Op{}, err
	}
	if err := checksPass(r); err != nil {
		return Op{}, err
	}
	if hash != r.Hash {
		return Op{}, errors.New("the server changed since this review was made; review it again")
	}
	st, err := e.stack()
	if err != nil {
		return Op{}, err
	}
	if e.stopping() {
		return Op{}, errNotNow
	}
	op, err := e.newOp("install", a.ID, r.Settings, by)
	if err != nil {
		return Op{}, fmt.Errorf("couldn't start the journal: %v", err)
	}
	op.Draft, op.HostPort, op.Choices = r.Draft.ID, r.Draft.HostPort, r.Draft.Choices
	if err := e.save(op); err != nil {
		return *op, e.rollback(ctx, op, err)
	}
	if started != nil {
		started(op.ID)
	}
	e.logf(op.ID, "→ install draft %s (%s) at %s (%s)", op.Draft, a.Name, r.Address, by.from())
	if err := e.install(ctx, op, a, r.Settings, st, false, ""); err != nil {
		if errors.Is(err, errCrash) {
			return *op, err
		}
		return *op, e.rollback(ctx, op, err)
	}
	e.logf(op.ID, "done: %s is running at %s", a.Name, r.Address)
	return *op, e.finish(op)
}

// checksPass is the error an install gets for a review whose checks don't
// all pass: each failed check's name and detail.
func checksPass(r Review) error {
	if r.OK {
		return nil
	}
	var bad []string
	for _, c := range r.Checks {
		if !c.OK {
			bad = append(bad, c.Name+": "+c.Detail)
		}
	}
	return fmt.Errorf("the review's checks don't pass: %s", strings.Join(bad, "; "))
}
