package pipeline

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/store/repository"
	"github.com/dimaskiddo/rllmx/tests"
)

// targets answers the wire format every model is served in. The real one reads
// the provider's live catalog; a test needs no catalog.
type targets struct{}

func (targets) Format(context.Context, repository.Connection, string) (string, error) {
	return upstream.FormatOpenAI, nil
}

// roundRobin is the settings document that turns a provider's accounts over
// once each.
func roundRobin(provider string) string {
	raw, _ := json.Marshal(map[string]any{"providerStrategies": map[string]any{
		provider: map[string]any{"fallbackStrategy": "round-robin", "stickyRoundRobinLimit": 1},
	}})
	return string(raw)
}

// counts reads the rotation state of each account, in the order the store
// lists them.
func (r *rig) counts(provider string) map[string]int64 {
	r.t.Helper()
	conns, err := r.st.Connections().List(context.Background(), repository.ConnFilter{Provider: provider})
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]int64{}
	for _, c := range conns {
		n, _ := c.Doc().GetInt("consecutiveUseCount")
		out[c.ID] = n
	}
	return out
}

// The format lookup runs before the account is chosen and asks the catalog a
// provider-wide question, so it must not move the rotation; otherwise every
// request spends two turns and the upstream never alternates.
func TestTheZedFormatLookupSpendsNoAccountTurn(t *testing.T) {
	r := newRigWith(t, roundRobin("zed"), tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("zed", "k1")
	r.conn("zed", "k2")
	c := &call{p: r.p, requested: "zed/zm"}
	if _, out, ok := c.liveFormat(context.Background(), destination{provider: "zed", model: "zm"}); !ok {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	for id, n := range r.counts("zed") {
		if n != 0 {
			t.Fatalf("the format lookup spent a turn on %s (count %d)", id, n)
		}
	}
}

// A custom node is a provider like any other: its accounts take turns, and the
// account named in the usage row is the one whose key left the process.
func TestACustomNodeRotatesAccountsRoundRobin(t *testing.T) {
	r := newRigWith(t, roundRobin(nodeID),
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON},
		tests.Reply{ContentType: "application/json", Body: okJSON})
	first := r.conn(nodeID, "k1")
	second := r.conn(nodeID, "k2")
	owner := map[string]string{"Bearer k1": first.ID, "Bearer k2": second.ID}

	want := []string{"Bearer k1", "Bearer k2", "Bearer k1"}
	for i, key := range want {
		out, _ := r.do("/v1/chat/completions", chatBody)
		if out.Status != 200 {
			t.Fatalf("request %d: %d %s", i, out.Status, out.Body)
		}
		calls := r.up.Calls()
		if got := auth(calls[len(calls)-1]); got != key {
			t.Fatalf("request %d carried %q, want %q", i, got, key)
		}
		if row := r.last(); row.ConnectionID != owner[key] {
			t.Fatalf("request %d: the row names %s, the key sent belongs to %s", i, row.ConnectionID, owner[key])
		}
	}
}

// A node has no fingerprint of its own, so its outbound call claims the browser
// identity rather than naming this program's transport.
func TestACustomNodeCarriesTheBrowserUserAgent(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn(nodeID, "k1")
	if out, _ := r.do("/v1/chat/completions", chatBody); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	if got := r.up.Calls()[0].Header.Get("User-Agent"); got != network.EdgeUserAgent() {
		t.Fatalf("the node call carried %q", got)
	}
}

// A registry provider with no fingerprint of its own leaves the same way, and
// keeps the headers its data declares beside it.
func TestAProviderWithNoFingerprintCarriesTheBrowserUserAgent(t *testing.T) {
	r := newRig(t, tests.Reply{ContentType: "application/json", Body: okJSON})
	r.conn("wire", "k1")
	ask := `{"model":"wire/short","messages":[{"role":"user","content":"hi"}]}`
	if out, _ := r.do("/v1/chat/completions", ask); out.Status != 200 {
		t.Fatalf("%d %s", out.Status, out.Body)
	}
	h := r.up.Calls()[0].Header
	if got := h.Get("User-Agent"); got != network.EdgeUserAgent() {
		t.Fatalf("the provider call carried %q", got)
	}
	if got := h.Get("X-Title"); got != "rllmx" {
		t.Fatalf("the provider's own header was lost: %q", got)
	}
}
