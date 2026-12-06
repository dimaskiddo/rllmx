package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/dimaskiddo/rllmx/internal/access/identity"
	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/tests"
)

// A Kiro body carries the conversation id, and the id is bound to the account,
// so two accounts must not send the same one. A pinned request is the smallest
// way to make the account known.
func TestKiroCarriesTheAccountConversationID(t *testing.T) {
	r := newRig(t,
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("kir", "k1")
	second := r.conn("kir", "k2")
	ask := `{"model":"kir/km","messages":[{"role":"user","content":"hi"}]}`

	seen := map[string]string{}
	for _, conn := range []string{first.ID, second.ID} {
		// The answer shape is the Kiro transport's business; this test reads the
		// request the account chose.
		before := len(r.up.Calls())
		r.pinned(conn, "/v1/chat/completions", ask)
		calls := r.up.Calls()
		if len(calls) == before {
			t.Fatalf("%s: nothing reached the upstream", conn)
		}
		id := gjson.GetBytes(calls[len(calls)-1].Body, "conversationState.conversationId").String()
		if id == "" {
			t.Fatalf("the Kiro body carried no conversation id")
		}
		if other, ok := seen[id]; ok {
			t.Fatalf("accounts %s and %s sent the same conversation id", other, conn)
		}
		seen[id] = conn
	}
}

// CommandCode's thread id is the conversation, not the model: two accounts on
// one model must not be told they are the same thread.
func TestCommandCodeCarriesTheAccountThread(t *testing.T) {
	r := newRig(t,
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn("cmd", "k1")
	second := r.conn("cmd", "k2")
	ask := `{"model":"cmd/ccm","messages":[{"role":"user","content":"hi"}]}`

	seen := map[string]string{}
	for _, conn := range []string{first.ID, second.ID} {
		r.pinned(conn, "/v1/chat/completions", ask)
		calls := r.up.Calls()
		id := gjson.GetBytes(calls[len(calls)-1].Body, "threadId").String()
		if id == "" {
			t.Fatalf("the CommandCode body carried no thread id")
		}
		if other, ok := seen[id]; ok {
			t.Fatalf("accounts %s and %s sent the same thread id", other, conn)
		}
		seen[id] = conn
	}
}

// A client names a session with a header; the id a Kiro or CommandCode body
// carries is derived from it per account, never the client's own string.
func TestAClientSessionIDIsBoundToTheAccountInKiroAndCommandCodeBodies(t *testing.T) {
	const raw = "client-chosen-session"
	cases := []struct{ provider, model, path string }{
		{"kir", "km", "conversationState.conversationId"},
		{"cmd", "ccm", "threadId"},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			r := newRig(t,
				tests.Reply{ContentType: "application/json", Body: okJSON},
				tests.Reply{ContentType: "application/json", Body: okJSON},
				tests.Reply{ContentType: "application/json", Body: okJSON})
			first := r.conn(tc.provider, "k1")
			second := r.conn(tc.provider, "k2")
			ask := `{"model":"` + tc.provider + `/` + tc.model + `","messages":[{"role":"user","content":"hi"}]}`
			header := http.Header{"X-Session-Id": []string{raw}}

			send := func(conn string) string {
				r.pinnedWith(conn, "/v1/chat/completions", ask, header)
				calls := r.up.Calls()
				return gjson.GetBytes(calls[len(calls)-1].Body, tc.path).String()
			}
			a1, a2, b := send(first.ID), send(first.ID), send(second.ID)
			if a1 == "" || a1 == raw || bytes.Contains(r.up.Calls()[0].Body, []byte(raw)) {
				t.Fatalf("the body carries the client's own id: %q", a1)
			}
			if a1 != a2 {
				t.Fatalf("one account and one session gave two ids: %q %q", a1, a2)
			}
			if a1 == b {
				t.Fatalf("two accounts sent the same id %q", a1)
			}
		})
	}
}

// A body the router cannot write for the account is its own failure: the client
// gets a 500 and no account is blamed or locked for it.
func TestAFailedPerAccountBodyWriteIsALocalFailureNotTheAccounts(t *testing.T) {
	r := newRig(t)
	c := &call{p: r.p, in: Input{Caller: identity.Probe()}}
	err := fmt.Errorf("pipeline: write the body for the account: %w", translate.ErrBadBody)
	out, fail := c.executeFailed(context.Background(), err)
	if fail != nil || out.Status != http.StatusInternalServerError {
		t.Fatalf("a local write failure was handed to the account: %d %+v", out.Status, fail)
	}
}
