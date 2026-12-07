package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/dimaskiddo/rllmx/internal/platform/codec"
	"github.com/dimaskiddo/rllmx/internal/platform/file"
	"github.com/dimaskiddo/rllmx/internal/platform/network"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

// ClaudeCLIFloor is the oldest Claude Code version this build advertises. A
// model launch can require a newer CLI, so the live value may climb above it and
// never falls below.
const ClaudeCLIFloor = "2.1.337"

// AgentsNPM serves every agent CLI's published version.
const AgentsNPM = "https://registry.npmjs.org/"

const (
	agentProbe     = 3 * time.Second
	agentMaxBytes  = 256 << 10
	agentParallel  = 4
	agentVersionRe = `\d+\.\d+\.\d+`
	// agentVersionMax bounds a fetched version: no release has a longer one, and
	// the value goes into every header the program sends for the product.
	agentVersionMax = 32
)

var (
	versionRe = regexp.MustCompile(`^` + agentVersionRe + `$`)
	// errNoVersion and errOversized say a registry answer was unusable, which
	// keeps the last known version and is retried on the next run.
	errNoVersion = errors.New("upstream: no usable version in the registry answer")
	errOversized = errors.New("upstream: the registry answer is too large")
	// agentSpecs is every fingerprint this program sends that a registry can
	// answer for. A product with no published package keeps a static floor in
	// its data file instead of a row here.
	agentSpecs = []agentSpec{
		{name: "claude", pkg: "@anthropic-ai/claude-code", floor: ClaudeCLIFloor, pattern: `(claude-cli/)` + agentVersionRe},
		{name: "codex", pkg: "@openai/codex", floor: "0.167.1", pattern: `(codex_cli_rs/)` + agentVersionRe, header: "version", anchor: "codex_cli_rs/"},
		{name: "gemini-cli", pkg: "@google/gemini-cli", floor: "0.34.0", pattern: `(GeminiCLI/)` + agentVersionRe},
		{name: "opencode", pkg: "opencode-ai", floor: "1.18.31", pattern: `(opencode/)` + agentVersionRe},
		{name: "qoder", pkg: "@qoder-ai/qodercli", floor: "1.0.0", pattern: `(qodercli/)` + agentVersionRe, header: "Cosy-Version"},
		{name: "codebuddy", pkg: "@tencent-ai/codebuddy-code", floor: "2.108.1", pattern: `((?:CLI|IDE|CodeBuddy)/)` + agentVersionRe, anchor: "CodeBuddy/"},
		{name: "command-code", pkg: "command-code", floor: "1.88.5", header: "x-command-code-version"},
	}
)

// agentSpec is one product: where its version comes from and every header form
// that carries it.
type agentSpec struct {
	name    string
	pkg     string
	floor   string
	pattern string
	// header is a header whose whole value is the version.
	header string
	// anchor is a token that must appear in the same header set before header
	// and pattern apply, so a generic "version" or "CLI/x.y.z" elsewhere is
	// never rewritten.
	anchor string
}

// Agent is one product's live version. A value read from the registry can climb
// above the floor and never falls below it.
type Agent struct {
	spec   agentSpec
	re     *regexp.Regexp
	live   atomic.Pointer[string]
	frozen bool
}

// Agents is every agent fingerprint the router imitates, with the Claude pin
// applied. A nil store answers with the floors, so a caller never has to check.
type Agents struct {
	list []*Agent
	by   map[string]*Agent
	base string
}

// NewAgents builds the store. A non-empty claudePin freezes Claude at that
// version and leaves every other product's lookup running.
func NewAgents(claudePin string) *Agents {
	a := &Agents{by: make(map[string]*Agent, len(agentSpecs)), base: AgentsNPM}
	for _, spec := range agentSpecs {
		ag := &Agent{spec: spec}
		// A product whose version lives only in a bare header has no pattern;
		// compiling an empty one would match between every character.
		if spec.pattern != "" {
			ag.re = regexp.MustCompile(spec.pattern)
		}
		if spec.name == "claude" && claudePin != "" {
			v := claudePin
			ag.live.Store(&v)
			ag.frozen = true
		}
		a.list = append(a.list, ag)
		a.by[spec.name] = ag
	}
	return a
}

// Version is the fingerprint value for name. An unknown product, or a nil store,
// answers with the build's floor for it.
func (a *Agents) Version(name string) string {
	if a == nil {
		return floorOf(name)
	}
	if ag, ok := a.by[name]; ok {
		return ag.version()
	}
	return floorOf(name)
}

// Rewrite replaces every agent version a header value carries, and every bare
// version header, with the live value. It is safe on a nil store, which leaves
// the floors as they are.
func (a *Agents) Rewrite(headers map[string]string) {
	if a == nil || len(headers) == 0 {
		return
	}
	for _, ag := range a.list {
		if ag.spec.anchor != "" && !carries(headers, ag.spec.anchor) {
			continue
		}
		v := ag.version()
		if ag.re != nil {
			for k, val := range headers {
				if !ag.re.MatchString(val) {
					continue
				}
				if out := ag.re.ReplaceAllString(val, "${1}"+v); out != val {
					headers[k] = out
				}
			}
		}
		if ag.spec.header != "" {
			for k, val := range headers {
				if strings.EqualFold(k, ag.spec.header) && versionRe.MatchString(val) {
					headers[k] = v
				}
			}
		}
	}
}

// Change is one product's refresh outcome. From and To are the value before and
// after, so a caller can log only what moved.
type Change struct {
	Name     string
	From, To string
	Err      error
}

// Refresh reads every product's published version once, at most agentParallel at
// a time. A failed read keeps the last value and reports it in its Change; a
// frozen product is skipped entirely.
func (a *Agents) Refresh(ctx context.Context, client *http.Client) []Change {
	if a == nil || client == nil {
		return nil
	}
	out := make([]Change, len(a.list))
	var g errgroup.Group
	g.SetLimit(agentParallel)
	for i, ag := range a.list {
		if ag.frozen {
			v := ag.version()
			out[i] = Change{Name: ag.spec.name, From: v, To: v}
			continue
		}
		g.Go(func() error {
			from := ag.version()
			v, err := a.read(ctx, client, ag.spec.pkg)
			if err == nil {
				ag.observe(v)
			}
			out[i] = Change{Name: ag.spec.name, From: from, To: ag.version(), Err: err}
			// One product's failure never stops the others.
			return nil
		})
	}
	_ = g.Wait()
	return out
}

// read asks the registry for a package's latest release.
func (a *Agents) read(ctx context.Context, client *http.Client, pkg string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, agentProbe)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+pkg+"/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", network.EdgeUserAgent())
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("upstream: ask the registry for %s: %w", pkg, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, agentMaxBytes))
		return "", fmt.Errorf("upstream: %s answered %d: %w", pkg, resp.StatusCode, errNoVersion)
	}
	raw, err := file.ReadCapped(resp.Body, agentMaxBytes)
	if errors.Is(err, file.ErrTooLarge) {
		return "", errOversized
	}
	if err != nil {
		return "", fmt.Errorf("upstream: read %s: %w", pkg, err)
	}
	var body struct {
		Version string `json:"version"`
	}
	if codec.Unmarshal(raw, &body) != nil || len(body.Version) > agentVersionMax || !versionRe.MatchString(body.Version) {
		return "", errNoVersion
	}
	return body.Version, nil
}

// version is the value this product advertises: its floor, raised by the last
// answer the registry gave. A frozen product answers its pin verbatim, because
// an operator who pinned one meant it.
func (ag *Agent) version() string {
	if ag.frozen {
		if v := ag.live.Load(); v != nil {
			return *v
		}
	}
	best := ag.spec.floor
	if v := ag.live.Load(); v != nil && *v != "" && text.CompareVersions(*v, best) > 0 {
		best = *v
	}
	return best
}

// observe keeps a published version only if it is newer than both the floor and
// what is already stored, so a registry that answers an older release, or two
// reads that finish out of order, never lower the fingerprint.
func (ag *Agent) observe(v string) {
	if !versionRe.MatchString(v) {
		return
	}
	for {
		cur := ag.live.Load()
		if text.CompareVersions(v, ag.version()) <= 0 {
			return
		}
		if ag.live.CompareAndSwap(cur, &v) {
			return
		}
	}
}

// floorOf is the build's floor for a product, without a store.
func floorOf(name string) string {
	for _, spec := range agentSpecs {
		if spec.name == name {
			return spec.floor
		}
	}
	return ""
}

// carries reports whether any header value holds token, case-insensitively.
func carries(headers map[string]string, token string) bool {
	lower := strings.ToLower(token)
	for _, v := range headers {
		if strings.Contains(strings.ToLower(v), lower) {
			return true
		}
	}
	return false
}
