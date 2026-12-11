package claude

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func TestASignatureAnthropicCouldHaveIssued(t *testing.T) {
	inner := []byte{0x12, 0x01, 0x02}
	double := b64([]byte(b64(inner)))
	for name, sig := range map[string]string{
		"single layer":  b64(inner),
		"double layer":  double,
		"cache prefix":  "cache#" + b64(inner),
		"unpadded form": strings.TrimRight(b64(inner), "="),
		"long real one": b64(append([]byte{0x12}, make([]byte, 200<<10)...)),
	} {
		if !claudeSignature(sig) {
			t.Errorf("%s: a signature Anthropic could issue was refused", name)
		}
	}
	for name, sig := range map[string]string{
		"empty":         "",
		"wrong prefix":  "A" + b64(inner)[1:],
		"wrong marker":  b64([]byte{0x13, 0x01}),
		"not base64":    "not base64 at all",
		"double, short": b64([]byte("E")),
		"oversize":      "E" + strings.Repeat("A", maxSignature),
	} {
		if claudeSignature(sig) {
			t.Errorf("%s: a signature Anthropic could not issue was accepted", name)
		}
	}
}

// pb builds protobuf bytes for the C-form tests: each part is a ready field.
func pbVarint(num int, v uint64) []byte {
	return append(binary.AppendUvarint(nil, uint64(num)<<3), binary.AppendUvarint(nil, v)...)
}

func pbBytes(num int, b []byte) []byte {
	out := binary.AppendUvarint(nil, uint64(num)<<3|2)
	out = binary.AppendUvarint(out, uint64(len(b)))
	return append(out, b...)
}

func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

const ctxID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

// cais is a version-3 envelope whose channel block holds the given fields.
func cais(version uint64, channel ...[]byte) []byte {
	container := pbBytes(1, cat(channel...))
	return cat(pbVarint(1, version), pbBytes(2, container), pbVarint(3, 1))
}

func goodChannel() [][]byte {
	return [][]byte{
		pbVarint(1, 7), pbBytes(5, []byte("sig")), pbBytes(6, []byte("claude-opus-5-5")), pbBytes(11, []byte(ctxID)),
	}
}

func TestACFormSignatureIsCheckedStructurally(t *testing.T) {
	caqs := func(kind string, extra ...[]byte) []byte {
		ch := [][]byte{pbVarint(1, 7), pbBytes(5, []byte("sig")), pbBytes(8, []byte(kind))}
		return cais(4, append(ch, extra...)...)
	}
	containerSigOnly := cat(pbVarint(1, 4), pbBytes(2, cat(
		pbBytes(1, cat(pbVarint(1, 7), pbBytes(8, []byte("thinking")))), pbBytes(5, []byte("outer")))))
	for name, raw := range map[string][]byte{
		"a version 3 envelope":                cais(3, goodChannel()...),
		"caqs thinking":                       caqs("thinking"),
		"caqs narration":                      caqs("narration"),
		"caqs needs no model text":            caqs("thinking"),
		"caqs may keep its signature outside": containerSigOnly,
		"unknown fields are skipped":          cat(cais(3, goodChannel()...), pbVarint(9, 1), pbBytes(10, []byte("x"))),
		"fixed fields are walked":             cat(cais(3, goodChannel()...), append(binary.AppendUvarint(nil, 12<<3|1), make([]byte, 8)...)),
	} {
		if !claudeSignature(b64(raw)) {
			t.Errorf("%s: refused", name)
		}
		if !claudeSignature("cache#" + b64(raw)) {
			t.Errorf("%s: refused with a cache prefix", name)
		}
	}
	noModel := cais(3, pbVarint(1, 7), pbBytes(5, []byte("sig")))
	noChannelID := cais(3, pbBytes(5, []byte("sig")), pbBytes(6, []byte("claude-x")))
	noSig := cais(3, pbVarint(1, 7), pbBytes(6, []byte("claude-x")))
	emptySig := cais(3, pbVarint(1, 7), pbBytes(5, nil), pbBytes(6, []byte("claude-x")))
	for name, raw := range map[string][]byte{
		"empty":                            nil,
		"a marker that still encodes as C": append([]byte{0x09}, cais(3, goodChannel()...)[1:]...),
		"no container":                     cat(pbVarint(1, 3)),
		"no channel block":                 cat(pbVarint(1, 3), pbBytes(2, pbBytes(5, []byte("x")))),
		"no model text before caqs":        noModel,
		"no channel id":                    noChannelID,
		"no signature":                     noSig,
		"an empty channel signature":       emptySig,
		"model text not claude":            cais(3, pbVarint(1, 7), pbBytes(5, []byte("s")), pbBytes(6, []byte("gpt-5"))),
		"model text not utf8":              cais(3, pbVarint(1, 7), pbBytes(5, []byte("s")), pbBytes(6, []byte{'c', 'l', 'a', 'u', 'd', 'e', '-', 0xff})),
		"context id not a uuid":            cais(3, append(goodChannel()[:3], pbBytes(11, []byte("not-a-uuid")))...),
		"caqs with an unknown kind":        caqs("other"),
		"caqs with no kind":                cais(4, pbVarint(1, 7), pbBytes(5, []byte("s"))),
		"version has the wrong wire type":  cat(pbBytes(1, []byte{3}), pbBytes(2, pbBytes(1, cat(goodChannel()...)))),
		"container has the wrong type":     cat(pbVarint(1, 3), pbVarint(2, 5)),
		"channel id has the wrong type":    cais(3, pbBytes(1, []byte{7}), pbBytes(5, []byte("s")), pbBytes(6, []byte("claude-x"))),
		"a truncated length":               cat(pbVarint(1, 3), binary.AppendUvarint(nil, 2<<3|2), binary.AppendUvarint(nil, 50), []byte("ab")),
		"a truncated varint":               cat(pbVarint(1, 3), []byte{0x10, 0x80}),
		"a field number of zero":           cat(pbVarint(1, 3), []byte{0x00, 0x01}),
		"an unsupported wire type":         cat(pbVarint(1, 3), binary.AppendUvarint(nil, 5<<3|3)),
		"a truncated fixed field":          cat(pbVarint(1, 3), binary.AppendUvarint(nil, 5<<3|1), []byte{1, 2}),
		"an overlong varint":               cat([]byte{0x08, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}, pbBytes(2, pbBytes(1, cat(goodChannel()...)))),
	} {
		if claudeSignature(b64(raw)) {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestACFormSignatureNeedsStrictBase64(t *testing.T) {
	sig := b64(cais(3, goodChannel()...))
	if !claudeSignature(sig) {
		t.Fatal("the good signature is refused")
	}
	for name, bad := range map[string]string{
		"unpadded":     strings.TrimRight(sig, "="),
		"a newline":    sig[:8] + "\n" + sig[8:],
		"a space":      sig[:8] + " " + sig[8:],
		"a url-safe":   strings.NewReplacer("+", "-", "/", "_").Replace(sig + "+"),
		"junk at tail": sig + "!!",
	} {
		// The unpadded and padded forms differ only when padding is present.
		if name == "unpadded" && sig == bad {
			continue
		}
		if claudeSignature(bad) {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzClaudeSignature(f *testing.F) {
	f.Add(b64(cais(3, goodChannel()...)))
	f.Add(b64([]byte{0x12, 1}))
	f.Add("R" + b64([]byte("E")))
	f.Add("C")
	f.Fuzz(func(t *testing.T, sig string) {
		if !claudeSignature(sig) {
			return
		}
		s := strings.TrimSpace(sig)
		if i := strings.IndexByte(s, '#'); i >= 0 {
			s = strings.TrimSpace(s[i+1:])
		}
		if s == "" || !strings.ContainsRune("ERC", rune(s[0])) {
			t.Fatalf("accepted %q", sig)
		}
	})
}
