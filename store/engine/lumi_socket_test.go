package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronniekai999/aurorapro-control/store/api"
	"github.com/ronniekai999/aurorapro-control/store/engine"
)

// lumiSocket serves the proposer's routes for e over a Unix socket. The
// caller's uid is a stub: TestTheProposerIsAnsweredOverARealSocket has the
// real one.
func lumiSocket(t *testing.T, e *engine.Engine) (srv *api.Server, post func(route string, body any) (int, string)) {
	t.Helper()
	const uid = 991
	srv = &api.Server{Engine: e, Ctx: context.Background(), Logs: &api.LogBook{Dir: filepath.Join(e.StateDir, "journal")}, Gate: &api.Gate{}}
	h := (&api.ProposeServer{Main: srv, ProposerUID: uid, Peer: func(*http.Request) (int, error) { return uid, nil }}).Handler()
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: h}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close(); srv.Wait() })
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	return srv, func(route string, body any) (int, string) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Post("http://x/v1/updates/"+route, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
}

func startedOp(t *testing.T, body string) string {
	t.Helper()
	var s api.Started
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return s.Op
}

// A signed approval over the socket: 202 with its op, the same op from a
// lookup, and nothing more for the same approval sent again.
func TestLumiApprovalOverTheSocket(t *testing.T) {
	e, approve := engine.LumiFixture(t)
	srv, post := lumiSocket(t, e)
	if code, body := post("preview", map[string]string{"app": "homepage"}); code != 200 || !strings.Contains(body, `"enabled":true`) {
		t.Fatalf("preview: %d %s", code, body)
	}
	req := approve("aaaaaaaaaaaa")
	forged := req
	forged.ID = "bbbbbbbbbbbb"
	if code, body := post("apply", forged); code != 400 || strings.Contains(body, e.StateDir) {
		t.Fatalf("forged: %d %s", code, body)
	}
	code, body := post("apply", req)
	id := startedOp(t, body)
	if code != 202 || id == "" {
		t.Fatalf("approved: %d %s", code, body)
	}
	srv.Wait()
	if op, ok, err := e.OpByID(id); err != nil || !ok || op.State != "done" || op.App != "homepage" || op.By.Via != "lumi" {
		t.Fatalf("its op: %+v %v", op, err)
	}
	lookup := map[string]string{"app": "homepage", "id": req.ID}
	if code, body := post("lookup", lookup); code != 200 || startedOp(t, body) != id {
		t.Errorf("lookup: %d %s", code, body)
	}
	if code, body := post("apply", req); code != 400 {
		t.Errorf("sent again: %d %s", code, body)
	}
}

// An op put back before its start could be told still answers with its id, so
// the bot never reads it as refused.
func TestLumiApprovalAnswersWithAnOpThatNeverTold(t *testing.T) {
	e, approve := engine.LumiFixture(t)
	engine.FailUpdateSave(e)
	_, post := lumiSocket(t, e)
	code, body := post("apply", approve("aaaaaaaaaaaa"))
	if code != 202 || startedOp(t, body) == "" {
		t.Fatalf("%d %s", code, body)
	}
}

// A check refused by the journal tells the proposer nothing of the op.
func TestLumiCheckRefusalKeepsTheOpToItself(t *testing.T) {
	e, _ := engine.LumiFixture(t)
	op := engine.PutUnfinishedOp(t, e)
	_, post := lumiSocket(t, e)
	code, body := post("check", struct{}{})
	if code != 409 || strings.Contains(body, op) || strings.Contains(body, "bazarr") || strings.Contains(body, "aurora-store ") {
		t.Fatalf("%d %s", code, body)
	}
}

// The proposer's checks go through its own window: one that failed at its
// first reads can't be followed by another at once.
func TestLumiChecksWaitEvenAfterAFailedOne(t *testing.T) {
	e, _ := engine.LumiFixture(t)
	if err := os.WriteFile(filepath.Join(e.StateDir, "updates.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, post := lumiSocket(t, e)
	if code, body := post("check", struct{}{}); code != 202 {
		t.Fatalf("%d %s", code, body)
	}
	srv.Wait()
	if code, body := post("check", struct{}{}); code != 429 {
		t.Fatalf("again at once: %d %s", code, body)
	}
}
