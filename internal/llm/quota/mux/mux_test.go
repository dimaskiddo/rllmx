package mux

import "testing"

func TestTheTableCoversEveryReaderItClaims(t *testing.T) {
	table := Table()
	if len(table) < 20 {
		t.Fatalf("only %d readers", len(table))
	}
	for name, want := range map[string]bool{"claude": true, "iflow": false, "ollama-web": false} {
		if _, ok := table[name]; ok != want {
			t.Fatalf("the dispatch table has %s = %v", name, ok)
		}
	}
	for _, name := range []string{"qoder", "xiaomi-mimo", "minimax-code", "minimax-code-global"} {
		if _, ok := table[name]; !ok {
			t.Fatalf("%s has no reader", name)
		}
	}
}

func TestServesSaysWhichConnectionsAReadingAnswers(t *testing.T) {
	for _, tt := range []struct {
		provider, auth string
		ok             bool
	}{
		{"claude", "oauth", true},
		{"claude", "apikey", false},
		{"glm", "apikey", true},
		{"deepseek", "oauth", false},
		{"deepseek", "cookie", false},
		{"codex", "access_token", true},
	} {
		if got := Serves(tt.provider, tt.auth); got != tt.ok {
			t.Errorf("Serves(%s, %s) = %v", tt.provider, tt.auth, got)
		}
	}
}
