package google

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/executor"
	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/settings"
	"github.com/dimaskiddo/rllmx/internal/store/dialect"
	"github.com/dimaskiddo/rllmx/internal/store/document"
)

// imageModel names the models that make images, which Google answers only
// without a stream.
var imageModel = regexp.MustCompile(`(?i)image|imagen`)

// cliAgentHeader is the data key that holds the Gemini CLI user agent template.
// It is a name no request ever carries, so the common header merge cannot send
// the template itself.
const cliAgentHeader = "X-Rllmx-User-Agent"

const (
	// retryCeiling is the longest wait an in-place retry accepts: a longer reset
	// goes to the next account instead.
	retryCeiling = 10 * time.Second
	// transientCeiling caps the backoff for a failure that carries no reset.
	transientCeiling = 15 * time.Second
	retryTries       = 3
)

// transientWords are the words Antigravity's backend uses for a failure worth
// trying again.
var transientWords = regexp.MustCompile(`(?i)high\s+traffic|agent\s+(execution\s+)?terminated\s+due\s+to\s+error|capacity|temporarily\s+unavailable|timeout|stream\s+(ended|closed|terminated|interrupted)|empty\s+response`)

// resetAfter reads "reset after 2h7m23s" in a refusal's text.
var resetAfter = regexp.MustCompile(`(?i)reset after (\d+h)?(\d+m)?(\d+s)?`)

// CloudCode sends a request to Google's Cloud Code API, as Gemini CLI or as
// Antigravity. The body arrives wrapped by the codec with its model and no
// project; this fills in the account's project, the session and the request id,
// picks the address and shapes the headers. It holds no state.
type CloudCode struct {
	Default *executor.Default
	// Antigravity selects the Antigravity client; false is Gemini CLI.
	Antigravity bool
	Now         func() time.Time
	// Refused remembers the requests Antigravity refused without a reason, so an
	// identical one is answered here; nil remembers none.
	Refused *Refusals
	// Budget429 is how many upstream 429s one client request may spend in all its
	// attempts, the first included; zero takes settings.Antigravity429Default.
	Budget429 int
	// FirstEvent is how long a stream may stay silent after its headers before the
	// attempt is failed over; zero waits as long as the answer takes.
	FirstEvent time.Duration
}

func (c *CloudCode) budget() int {
	switch {
	case c.Budget429 < 1:
		return settings.Antigravity429Default
	case c.Budget429 > settings.Antigravity429Max:
		return settings.Antigravity429Max
	}
	return c.Budget429
}

func (c *CloudCode) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Execute sends one call.
func (c *CloudCode) Execute(ctx context.Context, req executor.Request) (executor.Response, error) {
	if req.Key == "" {
		return executor.Response{}, executor.ErrNoCredential
	}
	project := ""
	if req.Account != nil {
		project = req.Account("projectId")
	}
	if !upstream.ValidProject(project) {
		return executor.Response{}, executor.ErrBadAccount
	}
	image := c.Antigravity && imageModel.MatchString(req.Model)
	stream := req.Stream && !image
	req.Stream = stream
	req.URL = cloudCodeURL(req.URL, stream)
	req.Body = c.fill(req, project)
	if req.Auth != nil {
		a := *req.Auth
		a.Headers = executor.WithHeaders(a.Headers, c.headers(req))
		req.Auth = &a
	}
	key := ""
	if c.Antigravity && !image {
		key = Fingerprint(accountKey(req), req.Body)
		if left, strikes, ok := c.Refused.Active(key, c.now()); ok {
			// The answer is a verdict on this request, not on the account, so it
			// leaves as the same request-scoped 400 a refusal does.
			body, _ := replayBody(left, strikes)
			return executor.ReplyWith(executor.Response{Header: http.Header{}}, http.StatusBadRequest, body, "application/json"), nil
		}
	}
	spent := 0
	resp, err := c.attempt(ctx, req, &spent)
	if err != nil || resp.Status < http.StatusBadRequest {
		return c.ready(ctx, resp, err, req)
	}
	raw := executor.FailedBody(resp)
	if c.Antigravity && promptRejected(resp.Status, raw) && !image {
		c.Refused.Remember(key, retryHint(resp.Header, raw, c.now()), c.now())
		if moved, ok := moveSystem(req.Body); ok {
			req.Body = moved
			if resp, err = c.attempt(ctx, req, &spent); err != nil || resp.Status < http.StatusBadRequest {
				return c.ready(ctx, resp, err, req)
			}
			raw = executor.FailedBody(resp)
			if promptRejected(resp.Status, raw) {
				c.Refused.Remember(Fingerprint(accountKey(req), req.Body), retryHint(resp.Header, raw, c.now()), c.now())
			}
		}
	}
	if c.Antigravity && promptRejected(resp.Status, raw) {
		return executor.ReplyWith(resp, http.StatusBadRequest, []byte(refusedPrompt), "application/json"), nil
	}
	if out, ok := c.limited(resp.Status, resp.Header, raw); ok {
		return executor.ReplyWith(resp, resp.Status, out, "application/json"), nil
	}
	return executor.ReplyWith(resp, resp.Status, raw, ""), nil
}

// accountKey names the account for the memory of refusals: the project it
// sends under, which is the account's own.
func accountKey(req executor.Request) string {
	if req.Account == nil {
		return ""
	}
	return req.Account("projectId") + "\x00" + req.Model
}

// retryHint is the delay the provider stated for a refusal, or zero.
func retryHint(h http.Header, raw []byte, now time.Time) time.Duration {
	if d := headerDelay(h, now); d > 0 {
		return d
	}
	return textDelay(raw)
}

// ready holds a streaming answer until its first event arrives. Headers are not
// a stream: the provider can accept a request and never speak, and the attempt
// is better failed over than left to the global timeout. A silent stream is a
// 504 and one that closes first a 502, both before anything reaches the client.
func (c *CloudCode) ready(ctx context.Context, resp executor.Response, err error, req executor.Request) (executor.Response, error) {
	if err != nil || !c.Antigravity || !req.Stream || resp.Status != http.StatusOK || c.FirstEvent <= 0 || resp.Body == nil {
		return resp, err
	}
	// A body that ends is told from one that only went quiet by the read that
	// returned the end, which the peek does not report.
	watch := &endWatch{ReadCloser: resp.Body}
	_, rest, seen := executor.PeekUntil(ctx, watch, c.FirstEvent, func(seen []byte) (int, bool, bool) {
		return 0, false, len(bytes.TrimSpace(seen)) > 0
	})
	if len(bytes.TrimSpace(seen)) > 0 || ctx.Err() != nil {
		resp.Body = rest
		return resp, nil
	}
	_ = rest.Close()
	status, msg := http.StatusGatewayTimeout, "Antigravity accepted the request but returned no stream data before the readiness timeout."
	if watch.ended.Load() {
		status, msg = http.StatusBadGateway, "Antigravity closed the stream before sending any data."
	}
	body, _ := sjson.SetBytes([]byte(`{"error":{}}`), "error.message", msg)
	return executor.Response{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

// endWatch notes that the body it wraps returned an error or the end.
type endWatch struct {
	io.ReadCloser
	ended atomic.Bool
}

func (e *endWatch) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if err != nil {
		e.ended.Store(true)
	}
	return n, err
}

// attempt sends the request and, for Antigravity, tries again in place on the
// statuses the provider asks for, for as long as its own reset hint allows.
func (c *CloudCode) attempt(ctx context.Context, req executor.Request, spent *int) (executor.Response, error) {
	tries := 0
	// The in-place retry of 429, 500 and 503 is this executor's own, with delays
	// from the provider's hints, so the common table must not retry them as well.
	d := *c.Default
	if c.Antigravity {
		d.Retry = map[int]executor.Rule{}
	}
	for {
		resp, err := d.Execute(ctx, req)
		if err != nil || !c.Antigravity || tries >= retryTries || !antigravityRetryable(resp.Status) {
			return resp, err
		}
		raw := executor.FailedBody(resp)
		if promptRejected(resp.Status, raw) {
			*spent++
			return executor.ReplyWith(resp, resp.Status, raw, ""), nil
		}
		if resp.Status == http.StatusTooManyRequests {
			// A request's 429s are counted across every attempt, so a refusal that
			// follows the request content cannot multiply into dozens of calls.
			if *spent++; *spent >= c.budget() {
				return executor.ReplyWith(resp, resp.Status, raw, ""), nil
			}
		}
		delay, ok := antigravityDelay(resp.Header, raw, resp.Status, tries, c.now())
		if !ok {
			return executor.ReplyWith(resp, resp.Status, raw, ""), nil
		}
		tries++
		if werr := executor.Wait(ctx, delay, c.Default.Sleep); werr != nil {
			return executor.Response{}, werr
		}
	}
}

// exhaustedText is the only text of a refusal Antigravity gives a prompt it
// does not accept. A real quota error carries details with a reset time.
const exhaustedText = "Resource has been exhausted (e.g. check quota)"

// refusedPrompt is what the client reads when a prompt is refused after its
// system text was moved: a request-scoped 400, so no account is locked for it.
const refusedPrompt = `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"Antigravity refused this request. Its backend answered with an empty exhausted-resource error, which is not your quota: it refuses prompts that carry certain third-party agent text."}}`

// promptRejected reports the detail-free 429 Antigravity answers a refused
// prompt with. The same body is refused the same way every time, so waiting or
// locking the account cannot help.
func promptRejected(status int, raw []byte) bool {
	if status != http.StatusTooManyRequests || !gjson.ValidBytes(raw) {
		return false
	}
	e := gjson.GetBytes(raw, "error")
	if e.Get("status").String() != "RESOURCE_EXHAUSTED" {
		return false
	}
	if strings.TrimSuffix(strings.TrimSpace(e.Get("message").String()), ".") != exhaustedText {
		return false
	}
	d := e.Get("details")
	return !d.Exists() || d.Type == gjson.Null || (d.IsArray() && len(d.Array()) == 0)
}

// moveSystem puts the envelope's system text at the front of the first user
// turn. Antigravity fingerprints systemInstruction only: the same text in a user
// turn passes. It reports false when there is no text to move. The input is not
// changed.
func moveSystem(body []byte) ([]byte, bool) {
	if !gjson.ValidBytes(body) {
		return nil, false
	}
	var moved []string
	for _, p := range gjson.GetBytes(body, "request.systemInstruction.parts").Array() {
		if t := p.Get("text"); t.Type == gjson.String && strings.TrimSpace(t.String()) != "" {
			part, _ := sjson.SetBytes([]byte(`{}`), "text", t.String())
			moved = append(moved, string(part))
		}
	}
	if len(moved) == 0 {
		return nil, false
	}
	out, _ := sjson.DeleteBytes(body, "request.systemInstruction")
	contents := gjson.GetBytes(out, "request.contents").Array()
	lead := strings.Join(moved, ",")
	if len(contents) > 0 && contents[0].Get("role").String() == "user" {
		rest := strings.TrimSuffix(strings.TrimPrefix(contents[0].Get("parts").Raw, "["), "]")
		parts := "[" + lead + "]"
		if strings.TrimSpace(rest) != "" {
			parts = "[" + lead + "," + rest + "]"
		}
		out, _ = sjson.SetRawBytes(out, "request.contents.0.parts", []byte(parts))
		return out, true
	}
	turn := `{"role":"user","parts":[` + lead + `]}`
	all := "[" + turn
	for _, c := range contents {
		all += "," + c.Raw
	}
	out, _ = sjson.SetRawBytes(out, "request.contents", []byte(all+"]"))
	return out, true
}

func antigravityRetryable(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusInternalServerError || status == http.StatusServiceUnavailable
}

// cloudCodeURL turns the base address into the action's address.
func cloudCodeURL(base string, stream bool) string {
	base = strings.TrimRight(base, "/")
	if stream {
		return base + ":streamGenerateContent?alt=sse"
	}
	return base + ":generateContent"
}

// fill puts the account's project, the session and the request id into the
// envelope.
func (c *CloudCode) fill(req executor.Request, project string) []byte {
	body := req.Body
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return body
	}
	body, _ = sjson.SetBytes(body, "project", project)
	if c.Antigravity {
		session := req.Session
		if session == "" {
			session = "anonymous"
		}
		id, trajectory, step := c.identity(body, req, session)
		body, _ = sjson.SetBytes(body, "requestId", id)
		body, _ = sjson.SetBytes(body, "request.sessionId", numericSession(session))
		body = withIdentityLabels(body, trajectory, step, claudeModel.MatchString(req.Model))
	} else {
		body, _ = sjson.SetBytes(body, "requestId", "agent-"+dialect.NewID())
		body, _ = sjson.SetBytes(body, "request.sessionId", numericSession(cmp.Or(req.Session, dialect.NewID())))
	}
	return body
}

// ideRequestID is the shape of the id the native client sends:
// agent/<conversation>/<ms>/<trajectory>/<step>.
var ideRequestID = regexp.MustCompile(`^agent/[^/]+/\d+/[^/]+/\d+$`)

var claudeModel = regexp.MustCompile(`(?i)claude`)

// identity is the request id and the trajectory and step it names. A client that
// already speaks the native format keeps its own id, and the labels are taken
// from it so they cannot contradict it; any other client gets one built from its
// session.
func (c *CloudCode) identity(body []byte, req executor.Request, session string) (id, trajectory string, step int64) {
	if own := gjson.GetBytes(body, "requestId").String(); ideRequestID.MatchString(own) {
		parts := strings.Split(own, "/")
		n, err := strconv.ParseInt(parts[4], 10, 64)
		if err != nil {
			n = 1
		}
		return own, parts[3], n
	}
	step = int64(max(1, 2*int(gjson.GetBytes(body, "request.contents.#").Int())-1))
	trajectory = seededUUID("antigravity:trajectory:" + session + ":" + req.Model + ":agent")
	return antigravityRequestID(session, req.Model, step, c.now()), trajectory, step
}

// withIdentityLabels sets the labels the native client sends beside its request
// id: the step before this one, the trajectory and whether Claude is in use. A
// label the caller sent stays unless one of these names it.
func withIdentityLabels(body []byte, trajectory string, step int64, claude bool) []byte {
	used := strconv.FormatBool(claude)
	for _, l := range []struct{ name, value string }{
		{"last_step_index", strconv.FormatInt(max(0, step-1), 10)},
		{"trajectory_id", trajectory},
		{"used_claude", used},
		{"used_claude_conservative", used},
	} {
		body, _ = sjson.SetBytes(body, "request.labels."+l.name, l.value)
	}
	return body
}

// numericSession turns a session id into the "-<int64>" form the clients send.
func numericSession(id string) string {
	sum := sha256.Sum256([]byte(id))
	var n uint64
	for _, b := range sum[:8] {
		n = n<<8 | uint64(b)
	}
	return "-" + strconv.FormatUint(n&0x7fffffffffffffff, 10)
}

// seededUUID makes a version 5 shaped UUID from a seed, so one conversation keeps
// one id.
func seededUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// antigravityRequestID is `agent/<conversation>/<ms>/<trajectory>/<step>`.
func antigravityRequestID(session, model string, step int64, now time.Time) string {
	return "agent/" + seededUUID("antigravity:conversation:"+session) + "/" + strconv.FormatInt(now.UnixMilli(), 10) +
		"/" + seededUUID("antigravity:trajectory:"+session+":"+model+":agent") + "/" + strconv.FormatInt(step, 10)
}

// headers are the identity headers of the client, with fixed words where the
// real client would send the host's own details.
func (c *CloudCode) headers(req executor.Request) map[string]string {
	h := map[string]string{"Accept": "application/json"}
	if req.Stream {
		h["Accept"] = "text/event-stream"
	}
	if !c.Antigravity {
		// The version and the client string come from the provider's data; the
		// model is the request's. The host's own system and architecture are
		// never sent.
		h["User-Agent"] = geminiCLIAgent(req.Entry.Transport.Headers[cliAgentHeader], req.Model)
	}
	return h
}

// limited reads a Google refusal's retry hint and writes it where the lock
// reporter looks: error.resets_at. Gemini CLI reads RetryInfo on a 429;
// Antigravity reads the quota reset stamp or retry delay on a 429 or 409.
func (c *CloudCode) limited(status int, h http.Header, raw []byte) ([]byte, bool) {
	if status != http.StatusTooManyRequests && !(c.Antigravity && status == http.StatusConflict) {
		return nil, false
	}
	at, ok := googleReset(raw, c.Antigravity, c.now())
	if !ok {
		return nil, false
	}
	msg := document.FirstString(gjson.GetBytes(raw, "error.message"), gjson.GetBytes(raw, "message"))
	out, _ := sjson.SetBytes([]byte(`{"error":{}}`), "error.message", msg)
	out, _ = sjson.SetBytes(out, "error.resets_at", at.Unix())
	return out, true
}

// googleReset finds the moment a limit ends in a Google error body.
func googleReset(raw []byte, antigravity bool, now time.Time) (time.Time, bool) {
	if !gjson.ValidBytes(raw) {
		return time.Time{}, false
	}
	for _, d := range gjson.GetBytes(raw, "error.details").Array() {
		if antigravity {
			if ts := d.Get("metadata.quotaResetTimeStamp").String(); ts != "" {
				if t, err := time.Parse(time.RFC3339, ts); err == nil && t.After(now) {
					return t, true
				}
			}
		}
		delay := d.Get("retryDelay").String()
		if !antigravity && d.Get("@type").String() != "type.googleapis.com/google.rpc.RetryInfo" {
			continue
		}
		if wait, ok := delayWithin(delay, maxCloudDelay); ok {
			return now.Add(wait), true
		}
	}
	return time.Time{}, false
}

// maxCloudDelay is the longest retry delay a Cloud Code refusal may name before
// it is taken for garbage.
const maxCloudDelay = 7 * 24 * time.Hour

// delayWithin reads a google.rpc.Duration such as "301s" or "0.5s" and reports it
// when it is positive and shorter than max, so a huge or negative value never
// reaches a time.Duration conversion.
func delayWithin(s string, max time.Duration) (time.Duration, bool) {
	secs, err := strconv.ParseFloat(strings.TrimSuffix(s, "s"), 64)
	if err != nil || !(secs > 0 && secs < max.Seconds()) {
		return 0, false
	}
	return time.Duration(secs * float64(time.Second)), true
}

// antigravityDelay says how long to wait before trying again, or false when the
// failure should go to the next account: a reset hint over the ceiling, or a
// failure with no hint that is not a known transient one.
func antigravityDelay(h http.Header, raw []byte, status, tries int, now time.Time) (time.Duration, bool) {
	hint := headerDelay(h, now)
	if hint == 0 {
		hint = textDelay(raw)
	}
	if hint > 0 {
		return hint, hint <= retryCeiling
	}
	if status != http.StatusTooManyRequests && status < 500 && !transientWords.Match(raw) {
		return 0, false
	}
	ceiling := transientCeiling
	if status == http.StatusTooManyRequests {
		ceiling = retryCeiling
	}
	return min(time.Second<<tries, ceiling), true
}

// headerDelay is how long the provider's own headers say to wait.
func headerDelay(h http.Header, now time.Time) time.Duration {
	if at := executor.RetryAt(h, now); !at.IsZero() {
		return at.Sub(now)
	}
	return 0
}

// textDelay reads "reset after 1h30m" in an error's text.
func textDelay(raw []byte) time.Duration {
	m := resetAfter.FindStringSubmatch(string(raw))
	if m == nil {
		return 0
	}
	var d time.Duration
	for i, unit := range []time.Duration{time.Hour, time.Minute, time.Second} {
		if m[i+1] == "" {
			continue
		}
		n, _ := strconv.Atoi(strings.TrimRight(m[i+1], "hms"))
		d += time.Duration(n) * unit
	}
	return d
}

// geminiCLIAgent fills the model into the user agent the data names, which holds
// the tool, its version and the fixed system words, with {model} where the model
// goes.
func geminiCLIAgent(template, model string) string {
	if template == "" {
		return "GeminiCLI/unknown (router; router; terminal)"
	}
	if model == "" {
		model = "unknown"
	}
	return strings.ReplaceAll(template, "{model}", model)
}
