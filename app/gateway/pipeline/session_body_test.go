package pipeline

import (
	"testing"

	"github.com/tidwall/gjson"

	"rllmx/tests"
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
