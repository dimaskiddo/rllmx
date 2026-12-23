package guardrail

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
	"github.com/dimaskiddo/rllmx/internal/platform/codec"
)

func policy(t *testing.T, doc string) *Policy {
	t.Helper()
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse %s: %v", doc, err)
	}
	return p
}

func ids(f Findings) string {
	var s []string
	for _, x := range f {
		s = append(s, x.Rule)
	}
	return strings.Join(s, ",")
}

func TestEveryBuiltInDetectorFindsItsShapeAndSkipsLookalikes(t *testing.T) {
	on := `{"mode":"detect","detectors":{"ipv4":{"enabled":true},"ipv6":{"enabled":true}}}`
	tests := []struct {
		name, in, rule string
		hit            bool
	}{
		{"aws access key", "key AKIAIOSFODNN7EXAMPLE here", "aws_access_key", true},
		{"aws secret", `aws_secret_access_key = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`, "aws_secret_key", true},
		{"gcp key", "AIza" + strings.Repeat("a1B", 10), "gcp_api_key", true},
		{"azure key", "AccountKey=" + strings.Repeat("Ab1+", 11) + "==", "azure_storage_key", true},
		{"github token", "ghp_" + strings.Repeat("a1", 20), "github_token", true},
		{"gitlab token", "glpat-" + strings.Repeat("a1", 12), "gitlab_token", true},
		{"slack token", "xoxb-1234567890-abcdefghij", "slack_token", true},
		{"stripe key", "sk_live_" + strings.Repeat("a1", 12), "stripe_key", true},
		{"anthropic key", "sk-ant-api03-" + strings.Repeat("aB1", 8), "anthropic_key", true},
		{"openai key", "sk-proj-" + strings.Repeat("aB1", 8), "openai_key", true},
		{"pem block", "-----BEGIN RSA PRIVATE KEY-----\nMIIBOgIBAAJBAK\n-----END RSA PRIVATE KEY-----", "private_key", true},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig_abc-1", "jwt", true},
		{"dsn password", "postgres://app:s3cretPw@db.local:5432/x", "url_credentials", true},
		{"bearer", "Authorization: Bearer abcdef0123456789abcdef", "auth_header", true},
		{"secret assignment", `api_key = "Zk3x9QpL0mWv7TnB2cYh"`, "secret_assignment", true},
		{"email", "mail me at jane.doe+x@example.co.uk now", "email", true},
		{"card", "pay 4111 1111 1111 1111 today", "payment_card", true},
		{"iban", "IBAN GB82 WEST 1234 5698 7654 32", "iban", true},
		{"nik", "NIK 3171241506900001 atas nama", "id_nik", true},
		{"ssn", "ssn 123-45-6789", "us_ssn", true},
		{"nino", "NI AB 12 34 56 C", "uk_nino", true},
		{"phone intl", "call +62 812-3456-7890", "phone", true},
		{"ipv4", "host 203.0.113.9 down", "ipv4", true},
		{"ipv6", "addr 2001:db8:85a3::8a2e:370:7334", "ipv6", true},

		{"card fails luhn", "pay 4111 1111 1111 1112 today", "payment_card", false},
		{"iban fails mod 97", "IBAN GB82 WEST 1234 5698 7654 33", "iban", false},
		{"nik with an unknown province", "id 9999234567890001", "id_nik", false},
		{"ssn in a reserved range", "000-12-3456 and 666-12-3456 and 900-12-3456", "us_ssn", false},
		{"uuid", "id 123e4567-e89b-12d3-a456-426614174000", "payment_card", false},
		{"sha256", "sum " + strings.Repeat("ab12", 16), "secret_assignment", false},
		{"git sha", "commit 9fceb02d0ae598e95dc970b74767f19372d61af8", "payment_card", false},
		{"version", "go 1.26.10 and v10.20.30.40", "ipv4", false},
		{"timestamp", "at 2026-12-10T10:20:30Z", "phone", false},
		{"low entropy assignment", "token = aaaaaaaaaaaaaaaaaaaa", "secret_assignment", false},
		{"template assignment", "password = ${DB_PASSWORD_VALUE_X}", "secret_assignment", false},
		{"short bearer prose", "the bearer token is required", "auth_header", false},
		{"code", "func Add(a, b int) int { return a + b }", "email", false},
	}
	p := policy(t, on)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, f, err := Text(tt.in, p)
			if err != nil {
				t.Fatal(err)
			}
			got := false
			for _, x := range f {
				if x.Rule == tt.rule {
					got = true
				}
			}
			if got != tt.hit {
				t.Errorf("rule %s hit=%v want %v (found %q)", tt.rule, got, tt.hit, ids(f))
			}
		})
	}
}

func TestTheDryRunOfAnOffPolicyFindsNothing(t *testing.T) {
	in := "mail user@mail.example.com"
	out, f, err := Text(in, policy(t, `{"mode":"off"}`))
	if err != nil || out != in || len(f) != 0 {
		t.Errorf("%q %v %v", out, f, err)
	}
}

func TestPrivateAddressesAreOffUntilEnabled(t *testing.T) {
	_, f, _ := Text("host 203.0.113.9", policy(t, `{"mode":"redact"}`))
	if len(f) != 0 {
		t.Errorf("ipv4 matched while off: %v", f)
	}
}

func TestRedactMaskAndBlockActOnTheHubRequest(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	build := func() *translate.Request {
		return &translate.Request{Messages: []translate.Message{
			{Role: translate.RoleSystem, Content: translate.TextPart("be brief")},
			{Role: translate.RoleUser, Content: translate.TextPart("use " + secret + " twice: " + secret)},
			{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{ID: "1", Name: "x", Arguments: `{"t":"` + secret + `"}`}}},
			{Role: translate.RoleTool, ToolCallID: "1", Content: translate.TextPart("out " + secret)},
		}}
	}
	t.Run("redact", func(t *testing.T) {
		r := build()
		f, err := Apply(r, policy(t, `{"mode":"redact"}`), nil)
		if err != nil || !f.Rewrites() {
			t.Fatalf("%v %v", f, err)
		}
		all := r.Messages[1].Text() + r.Messages[2].ToolCalls[0].Arguments + r.Messages[3].Text()
		if strings.Contains(all, secret) || !strings.Contains(all, "[REDACTED:GITHUB_TOKEN]") {
			t.Errorf("not redacted: %s", all)
		}
		if f[0].Count != 4 {
			t.Errorf("count = %d", f[0].Count)
		}
	})
	t.Run("mask gives one token per value and restores it", func(t *testing.T) {
		r, v := build(), NewVault()
		if _, err := Apply(r, policy(t, `{"mode":"mask"}`), v); err != nil {
			t.Fatal(err)
		}
		text := r.Messages[1].Text()
		if strings.Contains(text, secret) || strings.Count(text, "<<RLLMX_SECRET_1>>") != 2 || v.Len() != 1 {
			t.Fatalf("mask: %s (%d)", text, v.Len())
		}
		if got := v.Replace(text); !strings.Contains(got, secret) || strings.Contains(got, "RLLMX") {
			t.Errorf("restore: %s", got)
		}
		args := r.Messages[2].ToolCalls[0].Arguments
		if got := v.ReplaceArgs(args); got != `{"t":"`+secret+`"}` {
			t.Errorf("args: %s", got)
		}
		v.Drop()
		if v.Len() != 0 || v.Replace(text) != text {
			t.Error("a dropped vault still restores")
		}
	})
	t.Run("block finds the rule and leaves the request alone", func(t *testing.T) {
		r := build()
		f, err := Apply(r, policy(t, `{"mode":"block"}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if b, ok := f.Blocking(); !ok || b.Rule != "github_token" || b.Category != CategorySecret {
			t.Errorf("blocking = %v %v", b, ok)
		}
	})
	t.Run("a mask rule without a vault redacts", func(t *testing.T) {
		r := build()
		if _, err := Apply(r, policy(t, `{"mode":"mask"}`), nil); err != nil || strings.Contains(r.Messages[1].Text(), secret) {
			t.Errorf("%v %s", err, r.Messages[1].Text())
		}
	})
	t.Run("detect leaves the text and counts", func(t *testing.T) {
		r := build()
		f, _ := Apply(r, policy(t, `{"mode":"detect"}`), nil)
		if !strings.Contains(r.Messages[1].Text(), secret) || total(f) != 4 || f.Rewrites() {
			t.Errorf("%v %s", f, r.Messages[1].Text())
		}
	})
	t.Run("off finds nothing", func(t *testing.T) {
		f, err := Scan(build(), policy(t, `{"mode":"off"}`))
		if err != nil || f != nil {
			t.Errorf("%v %v", f, err)
		}
	})
}

func TestARestoredSecretKeepsTheArgumentsValidJSON(t *testing.T) {
	v := NewVault()
	tok := v.Token("a\"b\\c")
	got := v.ReplaceArgs(`{"x":"` + tok + `"}`)
	var out struct{ X string }
	if err := codec.Unmarshal([]byte(got), &out); err != nil || out.X != "a\"b\\c" {
		t.Errorf("%s %v %q", got, err, out.X)
	}
}

func TestAMatchInAnUnmodeledFieldRefusesAnEnforcingPolicy(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	req := &translate.Request{
		Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("hi")}},
		Extra:    map[string]codec.RawMessage{"metadata": codec.RawMessage(`{"k":"` + secret + `"}`)},
	}
	if _, err := Apply(req, policy(t, `{"mode":"redact"}`), nil); !errors.Is(err, ErrUnsafe) {
		t.Errorf("redact: %v", err)
	}
	f, err := Apply(req, policy(t, `{"mode":"detect"}`), nil)
	if err != nil || total(f) != 1 {
		t.Errorf("detect: %v %v", f, err)
	}
}

func TestAnOversizedFieldRefusesAnEnforcingPolicyAndOnlyTruncatesDetect(t *testing.T) {
	big := strings.Repeat("x ", maxField)
	req := func() *translate.Request {
		return &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart(big)}}}
	}
	if _, err := Apply(req(), policy(t, `{"mode":"redact"}`), nil); !errors.Is(err, ErrLimit) {
		t.Errorf("redact: %v", err)
	}
	if _, err := Apply(req(), policy(t, `{"mode":"detect"}`), nil); err != nil {
		t.Errorf("detect: %v", err)
	}
}

func TestMoreReplacementsThanTheCapRefuseAnEnforcingPolicy(t *testing.T) {
	in := strings.Repeat("a@b.co ", maxReplace+5)
	req := &translate.Request{Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart(in)}}}
	if _, err := Apply(req, policy(t, `{"mode":"redact"}`), nil); !errors.Is(err, ErrLimit) {
		t.Errorf("got %v", err)
	}
}

func TestOverlappingMatchesTakeTheLongerOne(t *testing.T) {
	out, f, _ := Text("x sk-ant-api03-"+strings.Repeat("aB1", 8)+" y", policy(t, `{"mode":"redact"}`))
	if !strings.Contains(out, "[REDACTED:ANTHROPIC_KEY]") || strings.Count(out, "[REDACTED") != 1 || len(f) != 1 {
		t.Errorf("%s %v", out, f)
	}
}

func TestADetectorActionOverridesTheModeAndCanBeSwitchedOff(t *testing.T) {
	p := policy(t, `{"mode":"custom","detectors":{"email":{"action":"block"},"phone":{"enabled":false}}}`)
	_, f, _ := Text("a@b.co +62 812-3456-7890", p)
	if len(f) != 1 || f[0].Rule != "email" || f[0].Action != Block {
		t.Errorf("%v", f)
	}
}

func TestCustomRules(t *testing.T) {
	p := policy(t, `{"mode":"redact","rules":[
		{"name":"acme","kind":"regex","pattern":"ACME-[0-9]{4}"},
		{"name":"codename","kind":"keyword","pattern":"project (x)","action":"block"}]}`)
	out, f, _ := Text("ticket ACME-1234 for Project (X)", p)
	if !strings.Contains(out, "[REDACTED:CUSTOM_ACME]") || len(f) != 2 || f[1].Action != Block {
		t.Errorf("%s %v", out, f)
	}
	if f[0].Category != CategoryCustom {
		t.Errorf("category %s", f[0].Category)
	}
}

func TestParseRefusesWhatItCannotRunSafely(t *testing.T) {
	long := strings.Repeat("a", MaxPattern+1)
	var many strings.Builder
	many.WriteString(`{"mode":"redact","rules":[`)
	for i := 0; i <= MaxRules; i++ {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"name":"r` + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `","kind":"keyword","pattern":"x"}`)
	}
	many.WriteString(`]}`)
	tests := []struct{ name, doc string }{
		{"unknown mode", `{"mode":"nuke"}`},
		{"unknown field", `{"mode":"off","extra":1}`},
		{"unknown detector", `{"detectors":{"nope":{"enabled":true}}}`},
		{"bad detector action", `{"detectors":{"email":{"action":"burn"}}}`},
		{"invalid re2", `{"rules":[{"name":"a","kind":"regex","pattern":"(a"}]}`},
		{"lookahead is not re2", `{"rules":[{"name":"a","kind":"regex","pattern":"a(?=b)"}]}`},
		{"matches empty", `{"rules":[{"name":"a","kind":"regex","pattern":"a*"}]}`},
		{"pattern too long", `{"rules":[{"name":"a","kind":"keyword","pattern":"` + long + `"}]}`},
		{"empty pattern", `{"rules":[{"name":"a","kind":"keyword","pattern":""}]}`},
		{"bad name", `{"rules":[{"name":"A B","kind":"keyword","pattern":"x"}]}`},
		{"duplicate name", `{"rules":[{"name":"a","kind":"keyword","pattern":"x"},{"name":"a","kind":"keyword","pattern":"y"}]}`},
		{"bad kind", `{"rules":[{"name":"a","kind":"script","pattern":"x"}]}`},
		{"too many rules", many.String()},
		{"not json", `nope`},
		{"too large", `{"mode":"off","pad":"` + strings.Repeat("a", MaxRaw) + `"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Parse([]byte(tt.doc)); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestAMissingModeDetectsAndOffStaysOff(t *testing.T) {
	for _, doc := range []string{"", `{}`, `{"rules":[]}`} {
		p, err := Parse([]byte(doc))
		if err != nil || !p.Active() || p.mode != Detect || p.Enforcing() {
			t.Errorf("%q: active=%v mode=%s enforcing=%v err=%v", doc, p.Active(), p.mode, p.Enforcing(), err)
		}
	}
	if p := policy(t, `{"mode":"off"}`); p.Active() {
		t.Error("an explicit off scans")
	}
}

func actionOf(t *testing.T, p *Policy, id string) Action {
	t.Helper()
	for _, r := range p.rules {
		if r.id == id {
			return r.action
		}
	}
	t.Fatalf("no rule %s", id)
	return ""
}

func TestAFixedModeSetsEveryDetectorButTheAddresses(t *testing.T) {
	p := policy(t, `{"mode":"redact","detectors":{"email":{"action":"block"},"ipv4":{"enabled":true}}}`)
	if got := actionOf(t, p, "email"); got != Redact {
		t.Errorf("email = %s, want the mode's redact", got)
	}
	if got := actionOf(t, p, "ipv4"); got != Detect {
		t.Errorf("ipv4 = %s, want detect", got)
	}
	p = policy(t, `{"mode":"redact","detectors":{"ipv4":{"enabled":true,"action":"block"}}}`)
	if got := actionOf(t, p, "ipv4"); got != Block {
		t.Errorf("ipv4 = %s, want its own block", got)
	}
}

func TestCustomModeTakesEachOwnActionAndDetectsByDefault(t *testing.T) {
	p := policy(t, `{"mode":"custom","detectors":{"email":{"action":"block"}},"rules":[{"name":"acme","kind":"keyword","pattern":"acme"}]}`)
	for id, want := range map[string]Action{"email": Block, "phone": Detect, "github_token": Detect, "acme": Detect} {
		if got := actionOf(t, p, id); got != want {
			t.Errorf("%s = %s, want %s", id, got, want)
		}
	}
}

func TestAnErrorNamesNoPattern(t *testing.T) {
	_, err := Parse([]byte(`{"rules":[{"name":"a","kind":"regex","pattern":"(secret-pattern"}]}`))
	if err == nil || strings.Contains(err.Error(), "secret-pattern") {
		t.Errorf("%v", err)
	}
}

func TestChecksums(t *testing.T) {
	for _, ok := range []string{"4111111111111111", "5500005555555559", "378282246310005"} {
		if !validCard(ok) {
			t.Errorf("%s rejected", ok)
		}
	}
	for _, bad := range []string{"4111111111111112", "0000000000000000", "1111111111111111", "1234"} {
		if validCard(bad) {
			t.Errorf("%s accepted", bad)
		}
	}
	if !validIBAN("GB82WEST12345698765432") || validIBAN("GB82WEST12345698765431") {
		t.Error("iban")
	}
}

func FuzzGuardrailScan(f *testing.F) {
	for _, s := range []string{"", "a@b.co", "4111 1111 1111 1111", "ghp_" + strings.Repeat("a", 36), "-----BEGIN PRIVATE KEY-----", "postgres://u:p@h/", `{"k":"\u0000"}`, "<<RLLMX_SECRET_1>>"} {
		f.Add(s)
	}
	p, err := Parse([]byte(`{"mode":"mask","detectors":{"ipv4":{"enabled":true,"action":"mask"},"ipv6":{"enabled":true,"action":"mask"}}}`))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, in string) {
		v := NewVault()
		out, _, err := textWith(in, p, v)
		if err != nil {
			t.Fatal(err)
		}
		// Masking is reversible, so the answer side gets back exactly what was sent.
		if !strings.Contains(in, tokenOpen) {
			if back := v.Replace(out); back != in {
				t.Fatalf("round trip changed the text: %q -> %q -> %q", in, out, back)
			}
		}
	})
}

func textWith(s string, p *Policy, v *Vault) (string, Findings, error) {
	sc := &scanner{p: p, v: v, apply: true}
	var out string
	err := sc.guard(func() error {
		var err error
		out, err = sc.text(s, false)
		return err
	})
	return out, sc.found, err
}

func TestAllowExemptsOnlyWhatTheOperatorNamed(t *testing.T) {
	a := Allow{
		Providers: []string{"ollama-local"}, Models: []string{"openai/gpt-4o", "llama3"},
		Hosts: []string{"ollama.internal"}, Nets: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::1/128")},
	}
	tests := []struct {
		provider, model, endpoint string
		want                      bool
	}{
		{"Ollama-Local", "x", "https://api.example.com/v1", true},
		{"openai", "GPT-4o", "https://api.openai.com/v1", true},
		{"other", "llama3", "https://api.example.com/v1", true},
		{"other", "gpt-4o", "https://api.example.com/v1", false},
		{"other", "x", "http://Ollama.Internal:11434/v1", true},
		{"other", "x", "http://ollama.internal.evil.com/v1", false},
		{"other", "x", "http://10.2.3.4:8080/v1", true},
		{"other", "x", "http://[::1]:8080/v1", true},
		{"other", "x", "http://11.2.3.4/v1", false},
		{"other", "x", "http://[::ffff:10.2.3.4]/v1", true},
		{"other", "x", "not a url", false},
	}
	for _, tt := range tests {
		if got := a.Exempt(tt.provider, tt.model, tt.endpoint); got != tt.want {
			t.Errorf("%s %s %s = %v", tt.provider, tt.model, tt.endpoint, got)
		}
	}
	if (Allow{}).Exempt("ollama-local", "x", "http://127.0.0.1/") {
		t.Error("an empty allow list exempted a local provider")
	}
}

func TestTheEngineKeepsTheLastPolicyThatCompiled(t *testing.T) {
	var e Engine
	if e.Last() != nil {
		t.Fatal("a fresh engine has a policy")
	}
	p1, err := e.Policy(`{"mode":"redact"}`)
	if err != nil || e.Last() != p1 {
		t.Fatal(err)
	}
	if p2, _ := e.Policy(`{"mode":"redact"}`); p2 != p1 {
		t.Error("an unchanged document was compiled again")
	}
	if _, err := e.Policy(`{"mode":"nuke"}`); err == nil || e.Last() != p1 {
		t.Errorf("a bad document replaced the policy: %v", err)
	}
}

func TestTheDryRunTextIsWhatTheModeWouldSend(t *testing.T) {
	in := "mail " + "user" + "@" + "mail.example.com" + " now"
	tests := []struct{ mode, want string }{
		{"detect", in},
		{"block", in},
		{"redact", "mail [REDACTED:EMAIL] now"},
		{"mask", "mail <<RLLMX_SECRET_1>> now"},
	}
	for _, tt := range tests {
		out, f, err := Text(in, policy(t, `{"mode":"`+tt.mode+`"}`))
		if err != nil || out != tt.want || len(f) != 1 {
			t.Errorf("%s: %q %v %v", tt.mode, out, f, err)
		}
	}
}

func TestWhatLooksLikeANumberButIsNotACardOrAnIDIsLeftAlone(t *testing.T) {
	p := policy(t, `{"mode":"redact"}`)
	for _, in := range []string{
		// A Luhn-valid number that starts like a timestamp or a database id.
		"ts 1700000000004 end", "id 9123456789016 end",
		// A NIK with a day or month out of range, and an SSN with a zero group.
		"nik 3171241506900001 is real but 3171249915900001 is not", "ssn 123-00-6789 and 123-45-0000",
	} {
		_, f, err := Text(in, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range f {
			if x.Rule == "payment_card" && !strings.Contains(in, "nik") {
				t.Errorf("%q matched as a card", in)
			}
			if x.Rule == "us_ssn" {
				t.Errorf("%q matched as an SSN", in)
			}
		}
	}
	_, f, _ := Text("nik 3171249915900001", p)
	for _, x := range f {
		if x.Rule == "id_nik" {
			t.Error("a NIK with month 99 matched")
		}
	}
}

func TestACardMatchesOnlyWithAValidChecksumAndAnIssuerDigit(t *testing.T) {
	if validCard("4111111111111112") || !validCard("4111111111111111") || validCard("1700000000004") || validCard("9123456789016") {
		t.Error("the checksum or the leading digit is not enforced")
	}
}

func TestAnAssignmentNeedsARandomLookingValue(t *testing.T) {
	p := policy(t, `{"mode":"redact"}`)
	for in, want := range map[string]bool{
		"token = Zk3x9QpL0mWv7TnB2cYh": true,
		"token = abcdefghijklmnopqrst": false, // one kind of character
		"token = aAaAaAaAaAaAaAaAaAaA": false, // two kinds but a flat spread
		"token = 1111111111111111aaaa": false,
	} {
		_, f, _ := Text(in, p)
		got := false
		for _, x := range f {
			got = got || x.Rule == "secret_assignment"
		}
		if got != want {
			t.Errorf("%q matched=%v want %v", in, got, want)
		}
	}
}

func TestAMatchInAnUnmodeledFieldIsReportedAsFoundWhenDetectingAndRefusedWhenRewriting(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	build := func() *translate.Request {
		return &translate.Request{
			Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("hi")}},
			Extra:    map[string]codec.RawMessage{"k": codec.RawMessage(`"` + secret + `"`)},
		}
	}
	for _, mode := range []string{"redact", "mask", "block"} {
		if _, err := Apply(build(), policy(t, `{"mode":"`+mode+`"}`), NewVault()); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if _, err := Apply(build(), policy(t, `{"mode":"custom","detectors":{"github_token":{"action":"redact"}}}`), nil); !errors.Is(err, ErrUnsafe) {
		t.Errorf("an own redact action in the custom mode: %v", err)
	}
	if f, err := Apply(build(), policy(t, `{"mode":"detect"}`), nil); err != nil || total(f) != 1 {
		t.Errorf("detect: %v %v", f, err)
	}
}

func TestTheChecksumRejectsEveryWrongRemainderNotJustOne(t *testing.T) {
	// Remainders 1 to 9 of the wrong digit all fail; only the right one passes.
	good := 0
	for last := '0'; last <= '9'; last++ {
		if validCard("411111111111111" + string(last)) {
			good++
		}
	}
	if good != 1 || !validCard("4111111111111111") {
		t.Errorf("%d last digits pass", good)
	}
}

func TestANIKNeedsAPossibleDayAndAPossibleMonthEachOnItsOwn(t *testing.T) {
	for in, want := range map[string]bool{
		"nik 3171241506900001": true,  // 15 June
		"nik 3171245506900001": true,  // a woman's 15th, written as 55
		"nik 3171243206900001": false, // day 32
		"nik 3171240006900001": false, // day 0
		"nik 3171241513900001": false, // month 13
		"nik 3171241500900001": false, // month 0
	} {
		_, f, _ := Text(in, policy(t, `{"mode":"redact"}`))
		got := false
		for _, x := range f {
			got = got || x.Rule == "id_nik"
		}
		if got != want {
			t.Errorf("%q matched=%v want %v", in, got, want)
		}
	}
}

func TestAScanOnlyReportsAFindingInAnUnmodeledFieldAndLeavesTheRefusalToTheRewrite(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1", 20)
	req := &translate.Request{
		Messages: []translate.Message{{Role: translate.RoleUser, Content: translate.TextPart("hi")}},
		Extra:    map[string]codec.RawMessage{"k": codec.RawMessage(`"` + secret + `"`)},
	}
	f, err := Scan(req, policy(t, `{"mode":"redact"}`))
	if err != nil || total(f) != 1 {
		t.Errorf("scan: %v %v", f, err)
	}
}

func requestWith(m translate.Message) *translate.Request {
	return &translate.Request{Messages: []translate.Message{m}}
}

func total(f Findings) int {
	n := 0
	for _, x := range f {
		n += x.Count
	}
	return n
}

func TestAnOversizedFieldIsSentOnWhole(t *testing.T) {
	big := strings.Repeat("é ", maxField)
	req := requestWith(translate.Message{Role: translate.RoleUser, Content: translate.TextPart(big)})
	if _, err := Apply(req, policy(t, `{"mode":"detect"}`), nil); err != nil {
		t.Fatal(err)
	}
	if got := req.Messages[0].Content[0].Text; got != big {
		t.Errorf("detect changed the text: %d bytes, was %d", len(got), len(big))
	}
}

func TestASecretAfterAJSONEscapeIsFound(t *testing.T) {
	key := "AKIA" + strings.Repeat("A1", 8)
	args := `{"content":"x\n` + key + `"}`
	req := requestWith(translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{Name: "write", Arguments: args}}})
	f, err := Apply(req, policy(t, `{"mode":"redact"}`), nil)
	if err != nil || total(f) != 1 {
		t.Fatalf("%v %v", f, err)
	}
	if got := req.Messages[0].ToolCalls[0].Arguments; strings.Contains(got, key) || !strings.Contains(got, `x\n[REDACTED:AWS_ACCESS_KEY]`) {
		t.Errorf("arguments %s", got)
	}
}

func TestAnAssignmentInsideEncodedJSONIsFound(t *testing.T) {
	args := `{"body":"{\"password\":\"Xy9kQ2mP7vLw4RtZ8sNb\"}"}`
	req := requestWith(translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{Name: "post", Arguments: args}}})
	if f, err := Apply(req, policy(t, `{"mode":"redact"}`), nil); err != nil || total(f) != 1 {
		t.Errorf("%v %v", f, err)
	}
}

func TestADetectedMatchIsNotAReplacement(t *testing.T) {
	in := strings.Repeat("+14155550123;", maxReplace+100)
	req := requestWith(translate.Message{Role: translate.RoleUser, Content: translate.TextPart(in)})
	p := policy(t, `{"mode":"custom","detectors":{"email":{"action":"redact"}}}`)
	if f, err := Apply(req, p, nil); err != nil || total(f) != maxReplace+100 {
		t.Errorf("%d %v", total(f), err)
	}
}

func TestACredentialAssignmentIsFound(t *testing.T) {
	_, f, err := Text("DB_CREDENTIAL=q8ZtX2mLw9RvK4nB7sPc", policy(t, `{"mode":"detect"}`))
	if err != nil || ids(f) != "secret_assignment" {
		t.Errorf("%v %v", f, err)
	}
}

func TestSignedReasoningIsLeftAlone(t *testing.T) {
	mail := "user" + "@" + "mail.example.com"
	signed := requestWith(translate.Message{Role: translate.RoleAssistant, Reasoning: "write " + mail, ReasoningSignature: "sig"})
	if _, err := Apply(signed, policy(t, `{"mode":"redact"}`), nil); err != nil || signed.Messages[0].Reasoning != "write "+mail {
		t.Errorf("signed: %q %v", signed.Messages[0].Reasoning, err)
	}
	plain := requestWith(translate.Message{Role: translate.RoleAssistant, Reasoning: "write " + mail})
	if _, err := Apply(plain, policy(t, `{"mode":"redact"}`), nil); err != nil || strings.Contains(plain.Messages[0].Reasoning, mail) {
		t.Errorf("plain: %q %v", plain.Messages[0].Reasoning, err)
	}
}

func TestTheUserFieldIsChecked(t *testing.T) {
	mail := "user" + "@" + "mail.example.com"
	req := requestWith(translate.Message{Role: translate.RoleUser, Content: translate.TextPart("hi")})
	req.Params.User = mail
	if f, err := Apply(req, policy(t, `{"mode":"redact"}`), nil); err != nil || total(f) != 1 || strings.Contains(req.Params.User, mail) {
		t.Errorf("%v %v %q", f, err, req.Params.User)
	}
}

func TestAnUnclosedPlaceholderCostsOnlyItsOwnLength(t *testing.T) {
	v := NewVault()
	v.Token("secret")
	in := strings.Repeat(tokenOpen, 1<<16)
	if got := v.Replace(in); got != in {
		t.Error("an unclosed placeholder changed the text")
	}
}

func TestABadDocumentIsRememberedAndReportedOnce(t *testing.T) {
	var e Engine
	bad := `{"mode":"nonsense"}`
	if _, err := e.Policy(bad); err == nil {
		t.Fatal("a bad document compiled")
	}
	if !e.FirstFailure(bad) || e.FirstFailure(bad) {
		t.Error("a failure must be reported once")
	}
	if _, err := e.Policy(bad); err == nil || e.FirstFailure(bad) {
		t.Error("a repeat must fail again and not be reported again")
	}
	good, err := e.Policy(`{"mode":"redact"}`)
	if err != nil || e.Last() != good {
		t.Fatalf("%v", err)
	}
	if _, err := e.Policy(`{"mode":"also-nonsense"}`); err == nil || !e.FirstFailure(`{"mode":"also-nonsense"}`) {
		t.Error("a different bad document is a new failure")
	}
	if e.Last() != good {
		t.Error("a bad document replaced the last good policy")
	}
}

// Other wires are sent the joined text of a turn with several signed blocks, so
// it is checked; the blocks a Claude wire takes stay as they were signed.
func TestTheJoinedTextOfSeveralSignedBlocksIsChecked(t *testing.T) {
	mail := "user" + "@" + "mail.example.com"
	req := requestWith(translate.Message{Role: translate.RoleAssistant, Reasoning: "write " + mail,
		Thinking: []translate.ThinkingSegment{{Blocks: []translate.ThinkingBlock{{Type: "thinking", Text: "write " + mail, Signature: "sig"}}}}})
	if _, err := Apply(req, policy(t, `{"mode":"redact"}`), nil); err != nil {
		t.Fatal(err)
	}
	if m := req.Messages[0]; strings.Contains(m.Reasoning, mail) || m.Thinking[0].Blocks[0].Text != "write "+mail {
		t.Errorf("joined %q, block %q", m.Reasoning, m.Thinking[0].Blocks[0].Text)
	}
}
