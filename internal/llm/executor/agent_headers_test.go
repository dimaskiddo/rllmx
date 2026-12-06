package executor

import (
	"testing"
	"time"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/tests"
	"github.com/dimaskiddo/rllmx/tests/llm"
)

func TestAnAgentVersionFromADataFileLeavesAtTheLiveOne(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: `{}`})
	e := upstream.Entry{Transport: upstream.Transport{Headers: map[string]string{"User-Agent": "codex_cli_rs/0.100.0"}}}
	resp, err := run(t, &Default{Agents: upstream.NewAgents("")}, Request{URL: up.URL, Key: llm.Secret, Auth: llm.Bearer(), Entry: e})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := up.Calls()[0].Header.Get("User-Agent"); got != "codex_cli_rs/0.167.1" {
		t.Fatalf("User-Agent = %q", got)
	}
}

// An override often copies a built-in header, so it too leaves at the live
// version: an operator never has to edit a fingerprint by hand.
func TestAnOperatorOverrideLeavesAtTheLiveAgentVersion(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: `{}`})
	req := Request{URL: up.URL, Key: llm.Secret, Auth: llm.Bearer(),
		Overrides: map[string]string{"User-Agent": "claude-cli/2.1.000 (external, cli)", "X-Custom": "MyTool/1.2.3"}}
	resp, err := run(t, &Default{Agents: upstream.NewAgents("2.1.500")}, req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	h := up.Calls()[0].Header
	if got := h.Get("User-Agent"); got != "claude-cli/2.1.500 (external, cli)" {
		t.Fatalf("User-Agent = %q", got)
	}
	if got := h.Get("X-Custom"); got != "MyTool/1.2.3" {
		t.Fatalf("an unrelated override was rewritten: %q", got)
	}
}

// A data-file template is a key its executor reads, not a header the provider
// knows, so it never reaches the wire.
func TestAnInternalTemplateHeaderNeverLeaves(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: `{}`})
	e := upstream.Entry{Transport: upstream.Transport{Headers: map[string]string{
		"X-Rllmx-User-Agent": "GeminiCLI/0.34.0/{model} (router; router; terminal)",
		"X-Title":            "t",
	}}}
	resp, err := run(t, &Default{}, Request{URL: up.URL, Key: llm.Secret, Auth: llm.Bearer(), Entry: e})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	h := up.Calls()[0].Header
	if got := h.Get("X-Rllmx-User-Agent"); got != "" {
		t.Fatalf("the template was sent upstream: %q", got)
	}
	if got := h.Get("X-Title"); got != "t" {
		t.Fatalf("X-Title = %q", got)
	}
}

// A provider with its own wait bound runs on a copy of the executor, and the
// copy keeps the live versions: the bound never turns the rewrite off.
func TestABoundedExecutorStillRewritesAgentVersions(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: `{}`})
	e := upstream.Entry{Transport: upstream.Transport{Headers: map[string]string{"User-Agent": "codex_cli_rs/0.100.0"}}}
	req := Request{URL: up.URL, Key: llm.Secret, Auth: llm.Bearer(), Entry: e, Timeout: 5 * time.Second}
	resp, err := run(t, &Default{Agents: upstream.NewAgents("")}, req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := up.Calls()[0].Header.Get("User-Agent"); got != "codex_cli_rs/0.167.1" {
		t.Fatalf("User-Agent = %q", got)
	}
}

// A login's identity headers ride on the auth block and carry the version its
// data file names; they leave at the live one without the pipeline touching them.
func TestALoginAuthHeaderLeavesAtTheLiveAgentVersion(t *testing.T) {
	up := tests.NewUpstream(t, tests.Reply{Body: `{}`})
	auth := llm.Bearer()
	auth.Headers = map[string]string{"User-Agent": "claude-cli/2.1.000 (external, cli)"}
	resp, err := run(t, &Default{Agents: upstream.NewAgents("2.1.500")}, Request{URL: up.URL, Key: llm.Secret, Auth: auth})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := up.Calls()[0].Header.Get("User-Agent"); got != "claude-cli/2.1.500 (external, cli)" {
		t.Fatalf("User-Agent = %q", got)
	}
}
