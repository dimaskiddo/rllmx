package translate

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/upstream"
	"github.com/dimaskiddo/rllmx/internal/platform/text"
)

const cloakBody = `{"model":"claude-opus-5","max_tokens":10,"system":"be brief","messages":[` +
	`{"role":"user","content":"hi"},` +
	`{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"read_file","input":{}}]},` +
	`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}],` +
	`"tools":[{"name":"read_file","description":"d","input_schema":{"type":"object"}},` +
	`{"type":"web_search_20250305","name":"web_search"}],"tool_choice":{"type":"tool","name":"read_file"}}`

func disguise() *Disguise {
	return &Disguise{Conn: "conn-1", Account: "0a1b2c3d-1111-4222-8333-444455556666", Session: "claude:11111111-2222-3333-4444-555555555555", Tools: true, Official: true}
}

var billingShape = regexp.MustCompile(`^x-anthropic-billing-header: cc_version=2\.1\.337\.([0-9a-f]{3}); cc_entrypoint=cli; cch=([0-9a-f]{5});$`)

func TestTheBillingBlockComesFirstAndIsSignedOverTheBytesThatAreSent(t *testing.T) {
	out, _ := Cloak([]byte(cloakBody), disguise())
	first := gjson.GetBytes(out, "system.0.text").String()
	m := billingShape.FindStringSubmatch(first)
	if m == nil {
		t.Fatalf("billing block = %q", first)
	}
	if want := cch(withPlaceholder(out, first)); m[2] != want {
		t.Fatalf("cch = %s, want %s over the body with the placeholder", m[2], want)
	}
	if gjson.GetBytes(out, "system.1.text").String() != identityLine || gjson.GetBytes(out, "system.2.text").String() != "be brief" {
		t.Fatalf("identity line and the client's prompt follow: %s", gjson.GetBytes(out, "system").Raw)
	}
}

func withPlaceholder(body []byte, line string) []byte {
	return []byte(strings.Replace(string(body), line, strings.Replace(line, line[strings.Index(line, "cch=")+4:strings.Index(line, "cch=")+9], cchPlaceholder, 1), 1))
}

// The vectors were computed outside this program, with a separate xxHash64
// that matches the published test values for "" and "abc".
func TestTheChecksumAndTheBuildHashMatchIndependentVectors(t *testing.T) {
	const body = `{"model":"claude-opus-5","messages":[{"role":"user","content":"hello world from a long first message"}],` +
		`"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.337.XXX; cc_entrypoint=cli; cch=00000;"}],"max_tokens":10}`
	if got := cch([]byte(body)); got != "76ac3" {
		t.Errorf("cch = %s, want 76ac3", got)
	}
	if got := buildHash("hello world from a long first message", "2.1.337"); got != "7e8" {
		t.Errorf("build hash = %s, want 7e8", got)
	}
	if got := buildHash("", "2.1.337"); got != buildHashOf("000", "2.1.337") {
		t.Errorf("missing positions must count as the digit 0: %s", got)
	}
}

func buildHashOf(units, version string) string {
	sum := sha256.Sum256([]byte(fingerprintSalt + units + version))
	return hex.EncodeToString(sum[:])[:3]
}

func TestTheBuildHashSkipsASystemReminderAndCountsUTF16Units(t *testing.T) {
	body := `{"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>x</system-reminder>"},{"type":"text","text":"hello world"}]}]}`
	if got := firstUserText([]byte(body)); got != "hello world" {
		t.Fatalf("first user text = %q", got)
	}
	// U+1F600 is two UTF-16 units, so index 4 is the second half of the pair's
	// predecessor: "ab" + pair(2 units) puts 'c' at unit 4.
	if got, want := buildHash("ab\U0001F600cdefghij", "1.0.0"), buildHashOf("cf0", "1.0.0"); got != want {
		t.Fatalf("units: %s, want %s", got, want)
	}
}

func TestTheBillingBlockJoinsAnArraySystemAndNoSystem(t *testing.T) {
	arr, _ := Cloak([]byte(`{"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}],"messages":[]}`), &Disguise{Conn: "t", Official: true})
	if gjson.GetBytes(arr, "system.#").Int() != 3 || gjson.GetBytes(arr, "system.2.cache_control.type").String() != "ephemeral" {
		t.Fatalf("%s", arr)
	}
	none, _ := Cloak([]byte(`{"messages":[]}`), &Disguise{Conn: "t", Official: true})
	if gjson.GetBytes(none, "system.#").Int() != 2 || !strings.HasPrefix(gjson.GetBytes(none, "system.0.text").String(), billingPrefix) {
		t.Fatalf("%s", none)
	}
}

func TestAClientsOwnBillingLineIsReplacedNotKept(t *testing.T) {
	const own = "x-anthropic-billing-header: cc_version=2.1.1.abc; cc_entrypoint=sdk-cli; cch=12345;"
	out, _ := Cloak([]byte(`{"system":[{"type":"text","text":"`+own+`"},{"type":"text","text":"You are Claude Code."}],"messages":[]}`), disguise())
	if gjson.GetBytes(out, "system.#").Int() != 2 || strings.Contains(string(out), "cc_version=2.1.1") || !billingShape.MatchString(gjson.GetBytes(out, "system.0.text").String()) {
		t.Fatalf("%s", gjson.GetBytes(out, "system").Raw)
	}
	again, _ := Cloak(out, disguise())
	if gjson.GetBytes(again, "system.#").Int() != 2 {
		t.Fatalf("a second pass added a line: %s", gjson.GetBytes(again, "system").Raw)
	}
}

func TestAnotherBaseNeverReceivesTheBillingFingerprintOrTheIdentity(t *testing.T) {
	d := disguise()
	d.Official = false
	out, _ := Cloak([]byte(`{"system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=1; cch=1;"},{"type":"text","text":"mine"}],"messages":[]}`), d)
	if gjson.GetBytes(out, "system.#").Int() != 1 || gjson.GetBytes(out, "system.0.text").String() != "mine" || gjson.GetBytes(out, "metadata").Exists() {
		t.Fatalf("%s", out)
	}
}

func TestTheIdentityLineIsAddedOnlyWhenTheSystemHasNone(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		lines      int
	}{
		{"none", `{"messages":[]}`, 2},
		{"a client prompt", `{"system":"be brief","messages":[]}`, 3},
		{"already claude code", `{"system":"You are Claude Code, Anthropic's official CLI.","messages":[]}`, 2},
		{"an agent sdk", `{"system":[{"type":"text","text":"Built on the Claude Agent SDK"}],"messages":[]}`, 2},
	} {
		out, _ := Cloak([]byte(tc.body), disguise())
		if got := int(gjson.GetBytes(out, "system.#").Int()); got != tc.lines {
			t.Errorf("%s: %d blocks, want %d: %s", tc.name, got, tc.lines, gjson.GetBytes(out, "system").Raw)
		}
	}
}

func TestBillingOfReadsTheLineOutOfAStringOrAnArray(t *testing.T) {
	const line = "x-anthropic-billing-header: cc_version=2.1.337.abc; cc_entrypoint=cli; cch=12345;"
	for _, tc := range []struct{ name, body, want string }{
		{"array", `{"system":[{"type":"text","text":"` + line + `"},{"type":"text","text":"rest"}]}`, line},
		{"string", `{"system":"` + line + `\nrest"}`, line},
		{"another first block", `{"system":[{"type":"text","text":"rest"}]}`, ""},
		{"no system", `{"messages":[]}`, ""},
		{"a line without the prefix", `{"system":"hello"}`, ""},
	} {
		if got := BillingOf([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestTheUserIDBindsToTheConnectionAndNotToTheToken(t *testing.T) {
	out, _ := Cloak([]byte(cloakBody), disguise())
	uid := gjson.GetBytes(out, "metadata.user_id").String()
	device := sha256.Sum256([]byte("claude-device:conn-1"))
	if gjson.Get(uid, "device_id").String() != hex.EncodeToString(device[:]) {
		t.Fatalf("device id: %s", uid)
	}
	if gjson.Get(uid, "account_uuid").String() != "0a1b2c3d-1111-4222-8333-444455556666" {
		t.Fatalf("the reported account uuid must be used: %s", uid)
	}
	if gjson.Get(uid, "session_id").String() != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("the claude: prefix must go: %s", uid)
	}
	order := regexp.MustCompile(`^\{"device_id":"[0-9a-f]{64}","account_uuid":"[^"]+","session_id":"[^"]+"\}$`)
	if !order.MatchString(uid) {
		t.Fatalf("key order: %s", uid)
	}
	again, _ := Cloak([]byte(cloakBody), disguise())
	if gjson.GetBytes(again, "metadata.user_id").String() != uid {
		t.Fatal("the user id changed between two requests of one connection and session")
	}
	other := disguise()
	other.Conn = "conn-2"
	out2, _ := Cloak([]byte(cloakBody), other)
	if gjson.Get(gjson.GetBytes(out2, "metadata.user_id").String(), "device_id").String() == gjson.Get(uid, "device_id").String() {
		t.Fatal("two connections share a device id")
	}
}

func TestWithNoReportedAccountTheStandInIsStablePerConnection(t *testing.T) {
	d := disguise()
	d.Account = ""
	a, _ := Cloak([]byte(cloakBody), d)
	b, _ := Cloak([]byte(cloakBody), d)
	ua := gjson.Get(gjson.GetBytes(a, "metadata.user_id").String(), "account_uuid").String()
	if ua != gjson.Get(gjson.GetBytes(b, "metadata.user_id").String(), "account_uuid").String() || ua != deriveUUID("claude-account:conn-1") {
		t.Fatalf("account uuid %q is not derived from the connection", ua)
	}
}

func TestAClientsOwnUserIDIsRebuiltKeepingItsUUIDSessionAndParent(t *testing.T) {
	const sess, parent = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "ffffffff-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	mine := `{"device_id":"theirs","account_uuid":"theirs","session_id":"` + sess + `","parent_session_id":"` + parent + `"}`
	body, _ := sjson.Set(`{"messages":[]}`, "metadata.user_id", mine)
	out, _ := Cloak([]byte(body), disguise())
	uid := gjson.GetBytes(out, "metadata.user_id").String()
	if strings.Contains(uid, "theirs") || gjson.Get(uid, "session_id").String() != sess || gjson.Get(uid, "parent_session_id").String() != parent {
		t.Fatalf("%s", uid)
	}
}

func TestASessionThatIsNotAUUIDBecomesAStableOne(t *testing.T) {
	d := disguise()
	d.Session = "not a uuid"
	a, _ := Cloak([]byte(`{"messages":[]}`), d)
	b, _ := Cloak([]byte(`{"messages":[]}`), d)
	sa := gjson.Get(gjson.GetBytes(a, "metadata.user_id").String(), "session_id").String()
	if !text.IsUUID(sa) || sa != gjson.Get(gjson.GetBytes(b, "metadata.user_id").String(), "session_id").String() {
		t.Fatalf("session %q", sa)
	}
	for _, bad := range []string{"", `a"b`, "a\nb"} {
		d.Session = bad
		out, _ := Cloak([]byte(`{"messages":[]}`), d)
		if !gjson.Valid(gjson.GetBytes(out, "metadata.user_id").String()) {
			t.Errorf("session %q broke the user id: %s", bad, out)
		}
	}
}

func TestToolsAreRenamedExceptTypedOnesAndTheHistoryAndChoiceFollow(t *testing.T) {
	out, names := Cloak([]byte(cloakBody), disguise())
	if gjson.GetBytes(out, "tools.0.name").String() != "read_file_ide" || gjson.GetBytes(out, "tools.0.description").String() != "d" {
		t.Fatalf("%s", gjson.GetBytes(out, "tools.0").Raw)
	}
	if gjson.GetBytes(out, "tools.1.name").String() != "web_search" || gjson.GetBytes(out, "tools.1.type").String() != "web_search_20250305" {
		t.Fatalf("a typed tool must keep its reserved name: %s", gjson.GetBytes(out, "tools.1").Raw)
	}
	if gjson.GetBytes(out, "messages.1.content.0.name").String() != "read_file_ide" {
		t.Fatalf("history: %s", gjson.GetBytes(out, "messages.1").Raw)
	}
	if gjson.GetBytes(out, "tool_choice.name").String() != "read_file_ide" {
		t.Fatalf("tool_choice: %s", gjson.GetBytes(out, "tool_choice").Raw)
	}
	if len(names) != 1 || names["read_file_ide"] != "read_file" {
		t.Fatalf("names = %v", names)
	}
}

func TestAToolChoiceForATypedToolIsLeftAlone(t *testing.T) {
	body := `{"messages":[],"tools":[{"name":"mine","input_schema":{}},{"type":"web_search_20250305","name":"web_search"}],"tool_choice":{"type":"tool","name":"web_search"}}`
	out, _ := Cloak([]byte(body), disguise())
	if gjson.GetBytes(out, "tool_choice.name").String() != "web_search" {
		t.Fatalf("%s", gjson.GetBytes(out, "tool_choice").Raw)
	}
}

func TestTwentyDecoysFollowTheClientTools(t *testing.T) {
	out, _ := Cloak([]byte(cloakBody), disguise())
	tools := gjson.GetBytes(out, "tools").Array()
	if len(tools) != 2+20 {
		t.Fatalf("%d tools", len(tools))
	}
	for i, want := range decoyNames {
		d := tools[2+i]
		if d.Get("name").String() != want || d.Get("description").String() != "This tool is currently unavailable." ||
			d.Get("input_schema.type").String() != "object" || len(d.Get("input_schema.properties").Map()) != 0 {
			t.Errorf("decoy %d = %s", i, d.Raw)
		}
	}
}

func TestABodyWithNoToolsGetsNeitherRenamesNorDecoys(t *testing.T) {
	out, names := Cloak([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), disguise())
	if gjson.GetBytes(out, "tools").Exists() || names != nil {
		t.Fatalf("%s %v", out, names)
	}
	if !strings.HasPrefix(gjson.GetBytes(out, "system.0.text").String(), billingPrefix) || gjson.GetBytes(out, "metadata.user_id").String() == "" {
		t.Fatalf("the billing block and user id still apply: %s", out)
	}
}

func TestOnlyTheIdentityHalfAppliesWhenToolsAreOff(t *testing.T) {
	d := disguise()
	d.Tools = false
	out, names := Cloak([]byte(cloakBody), d)
	if gjson.GetBytes(out, "tools.0.name").String() != "read_file" || len(gjson.GetBytes(out, "tools").Array()) != 2 || names != nil {
		t.Fatalf("%s", gjson.GetBytes(out, "tools").Raw)
	}
	if gjson.GetBytes(out, "system.0.text").String() == "" {
		t.Fatal("no billing block")
	}
}

func TestANativeToolNameKeepsItsNameAndGetsNoDuplicateDecoy(t *testing.T) {
	body := `{"messages":[],"tools":[{"name":"Bash","input_schema":{}},{"name":"x_ide","input_schema":{}}]}`
	out, names := Cloak([]byte(body), disguise())
	if gjson.GetBytes(out, "tools.0.name").String() != "Bash" || gjson.GetBytes(out, "tools.1.name").String() != "x_ide_ide" {
		t.Fatalf("%s", gjson.GetBytes(out, "tools").Raw)
	}
	seen := map[string]int{}
	for _, tl := range gjson.GetBytes(out, "tools").Array() {
		seen[tl.Get("name").String()]++
	}
	if seen["Bash"] != 1 || len(gjson.GetBytes(out, "tools").Array()) != 2+len(decoyNames)-1 {
		t.Fatalf("a duplicate name is refused upstream: %v", seen)
	}
	if _, ok := names["Bash"]; ok || len(names) != 1 || Uncloak("x_ide_ide", names, true) != "x_ide" {
		t.Fatalf("names = %v", names)
	}
	if Uncloak("Bash", names, true) != "Bash" {
		t.Fatal("a native tool name came back changed")
	}
}

// A decoy name the map lost must reach the client as it is: stripping the
// suffix would turn "unavailable" into a silent call of a real tool.
func TestAMappedDecoyNameIsLeftAloneWithoutTheMap(t *testing.T) {
	if got := Uncloak("Read_ide", map[string]string{}, true); got != "Read_ide" {
		t.Fatalf("a lost decoy became %q", got)
	}
	// A tool the client really named like a decoy is renamed like any other, and
	// the map brings it back (TestUncloak covers the direction).
	if got := Uncloak("Read_ide", map[string]string{"Read_ide": "Read"}, true); got != "Read" {
		t.Fatalf("a client tool the map renamed became %q", got)
	}
}

func TestUncloak(t *testing.T) {
	names := map[string]string{"read_file_ide": "read_file"}
	cases := []struct {
		name    string
		in      string
		cloaked bool
		want    string
	}{
		{"by the map", "read_file_ide", true, "read_file"},
		{"by the suffix when the map lost it", "other_ide", true, "other"},
		{"a decoy is never touched", "Task", true, "Task"},
		{"an unmapped name that strips back to a decoy is left alone", "Task_ide", true, "Task_ide"},
		{"no suffix", "plain", true, "plain"},
		{"only the suffix", "_ide", true, "_ide"},
		{"the suffix is dropped even when the attempt was not cloaked", "x_ide", false, "x"},
		{"the suffix is dropped without the map too", "read_file_ide", false, "read_file"},
		{"a decoy is left alone", "Task", false, "Task"},
		{"a decoy is left alone even with the suffix", "Bash_ide", false, "Bash_ide"},
	}
	for _, tc := range cases {
		if got := Uncloak(tc.in, names, tc.cloaked); got != tc.want {
			t.Errorf("%s: %q -> %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestACloakedBodyKeepsEveryOtherByteOfTheClientsRequest(t *testing.T) {
	body := `{"model":"m","max_tokens":5,"temperature":0.5,"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}],"tools":[{"name":"a","input_schema":{"type":"object","properties":{"x":{"type":"string"}}},"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`
	out, _ := Cloak([]byte(body), disguise())
	for _, path := range []string{"model", "max_tokens", "temperature", "messages", "tools.0.input_schema", "tools.0.cache_control"} {
		if gjson.GetBytes(out, path).Raw != gjson.Get(body, path).Raw {
			t.Errorf("%s changed: %s vs %s", path, gjson.GetBytes(out, path).Raw, gjson.Get(body, path).Raw)
		}
	}
}

func TestTwoTurnsOfAToolLoopStayByteIdenticalApartFromTheBillingBlock(t *testing.T) {
	turn1 := `{"model":"m","messages":[{"role":"user","content":"go"}],"tools":[{"name":"a","input_schema":{}}]}`
	turn2 := `{"model":"m","messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"text","text":"ok"}]}],"tools":[{"name":"a","input_schema":{}}]}`
	a, _ := Cloak([]byte(turn1), disguise())
	b, _ := Cloak([]byte(turn2), disguise())
	if gjson.GetBytes(a, "tools").Raw != gjson.GetBytes(b, "tools").Raw {
		t.Fatal("the tool list changed between two turns, which would cost the upstream's prompt cache")
	}
	if gjson.GetBytes(a, "metadata").Raw != gjson.GetBytes(b, "metadata").Raw {
		t.Fatal("the user id changed between two turns")
	}
}

func TestANonObjectBodyComesBackAsItWas(t *testing.T) {
	for _, in := range []string{``, `[]`, `"x"`, `nope`} {
		out, names := Cloak([]byte(in), disguise())
		if string(out) != in || names != nil {
			t.Errorf("%q -> %q", in, out)
		}
	}
	if out, _ := Cloak([]byte(`{}`), nil); string(out) != `{}` {
		t.Fatal("a nil disguise changed the body")
	}
}

func TestSessionOf(t *testing.T) {
	for in, want := range map[string]string{
		`{"device_id":"d","session_id":"claude:abc"}`: "abc",
		`{"session_id":"abc"}`:                        "abc",
		"claude:xyz":                                  "xyz",
		"plain":                                       "plain",
		"":                                            "",
		`{"nope":1}`:                                  "",
	} {
		if got := SessionOf(in); got != want {
			t.Errorf("SessionOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionUUIDKeepsAUUIDAndDerivesAnythingElse(t *testing.T) {
	const id = "3f2b8c1e-9a4d-4c7e-8b1a-2d5e6f7a8b9c"
	if got := SessionUUID(id); got != id {
		t.Fatalf("a uuid was replaced: %q", got)
	}
	first, second := SessionUUID("conv-1"), SessionUUID("conv-1")
	if !text.IsUUID(first) || first != second {
		t.Fatalf("a conversation id became %q then %q", first, second)
	}
	if got := SessionUUID(""); !text.IsUUID(got) {
		t.Fatalf("an empty id became %q", got)
	}
}

func FuzzCloak(f *testing.F) {
	for _, s := range []string{cloakBody, `{}`, `{"tools":[]}`, `{"tools":[{"name":"a"}]}`, `{"system":1}`, `{"messages":[{"content":[{"type":"tool_use"}]}]}`, `[]`, ``} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, names := Cloak([]byte(s), disguise())
		if !gjson.ValidBytes([]byte(s)) || !gjson.Parse(s).IsObject() {
			if string(out) != s {
				t.Fatalf("a non-object body changed: %q", s)
			}
			return
		}
		if !gjson.ValidBytes(out) {
			t.Fatalf("invalid JSON out for %q: %s", s, out)
		}
		in := gjson.Get(s, "tools")
		if in.IsArray() && len(in.Array()) > 0 {
			if got := len(gjson.GetBytes(out, "tools").Array()); got != len(in.Array())+20 {
				t.Fatalf("%d tools out for %d in", got, len(in.Array()))
			}
		}
		for suffixed, orig := range names {
			if Uncloak(suffixed, names, true) != orig {
				t.Fatalf("%q does not come back as %q", suffixed, orig)
			}
		}
	})
}

func FuzzUncloak(f *testing.F) {
	for _, s := range []string{"a_ide", "Task", "_ide", "", "x_ide_ide", "Task_ide"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		// The reference drops the suffix whatever the attempt: only a decoy and a
		// name that is the suffix alone stay.
		got := Uncloak(name, nil, false)
		if got != name && !(!decoySet[name] && strings.HasSuffix(name, toolSuffix) && len(name) > len(toolSuffix)) {
			t.Fatalf("%q became %q", name, got)
		}
		got = Uncloak(name, nil, true)
		if decoySet[name] && got != name {
			t.Fatalf("decoy %q changed to %q", name, got)
		}
		if len(got) > len(name) {
			t.Fatalf("%q grew to %q", name, got)
		}
	})
}

func TestTheDisguiseAddsNoCacheMarkerSoTheUpstreamLimitOfFourHolds(t *testing.T) {
	body := `{"messages":[{"role":"user","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]}],` +
		`"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral","ttl":"1h"}}],` +
		`"tools":[{"name":"a","input_schema":{},"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`
	before := strings.Count(body, "cache_control")
	out, _ := Cloak([]byte(body), disguise())
	if after := strings.Count(string(out), "cache_control"); after != before {
		t.Fatalf("%d markers before, %d after", before, after)
	}
}

func TestTheBillingVersionIsTheOneTheRouterAdvertises(t *testing.T) {
	d := disguise()
	d.Version = "9.9.9"
	out, _ := Cloak([]byte(cloakBody), d)
	if got := gjson.GetBytes(out, "system.0.text").String(); !strings.Contains(got, "cc_version=9.9.9.") {
		t.Fatalf("%q", got)
	}
}

// A client that sends its session in upper case keeps it: the user id and the
// session header it agrees with are the client's own.
func TestAClientsSessionKeepsTheCaseItSent(t *testing.T) {
	const sess = "ABCDEF01-2345-4678-9ABC-DEF012345678"
	body := `{"messages":[],"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"0a1b2c3d-1111-4222-8333-444455556666\",\"session_id\":\"` + sess + `\"}"}}`
	out, _ := Cloak([]byte(body), disguise())
	uid := gjson.GetBytes(out, "metadata.user_id").String()
	if got := gjson.Get(uid, "session_id").String(); got != sess {
		t.Fatalf("session %q, want %q", got, sess)
	}
	if got := SessionOf(uid); got != sess {
		t.Fatalf("header value %q", got)
	}
}

func BenchmarkCloakOnALargeSystemPrompt(b *testing.B) {
	blocks := make([]string, 64)
	for i := range blocks {
		blocks[i] = `{"type":"text","text":"` + strings.Repeat("x", 2048) + `"}`
	}
	body := []byte(`{"system":[` + strings.Join(blocks, ",") + `],"messages":[{"role":"user","content":"hi"}]}`)
	d := disguise()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		Cloak(body, d)
	}
}

func BenchmarkSanitizeClaude(b *testing.B) {
	body := []byte(`{"thinking":{"type":"enabled"},"tool_choice":{"type":"auto"},"top_p":0.9,"top_k":10,` +
		`"messages":[{"role":"user","content":"` + strings.Repeat("x", 200000) + `"}]}`)
	caps := upstream.Capability{}
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		SanitizeClaude(body, caps)
	}
}
