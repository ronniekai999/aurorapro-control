package engine

import (
	"errors"
	"testing"

	"github.com/ronniekai999/aurorapro-control/store/catalog"
)

// LumiFixture is homepage with an update waiting and approvals on, for tests
// outside this package: the api package imports this one, so a test of both
// can't be inside it. approve signs a fresh approval of that update.
func LumiFixture(t *testing.T) (e *Engine, approve func(id string) LumiRequest) {
	t.Helper()
	e, _, _, _ = updateFixture(t)
	sign := lumiSigner(t, e)
	card, ok := e.LumiPreview("homepage")
	if !ok {
		t.Fatal("no card")
	}
	return e, func(id string) LumiRequest { return sign(card, lumiTestOwner, id, e.Now().Unix()) }
}

// FailUpdateSave fails the first save of an op's update record.
func FailUpdateSave(e *Engine) {
	e.failSave = func(op *Op) error {
		if op.Update != nil {
			e.failSave = nil
			return errors.New("disk full")
		}
		return nil
	}
}

// PutUnfinishedOp journals a removal that couldn't be put back, and returns
// its id.
func PutUnfinishedOp(t *testing.T, e *Engine) string {
	t.Helper()
	op, err := e.newOp("remove", "bazarr", catalog.Settings{}, Root)
	if err != nil {
		t.Fatal(err)
	}
	op.State = "rollback_failed"
	if err := e.save(op); err != nil {
		t.Fatal(err)
	}
	return op.ID
}
