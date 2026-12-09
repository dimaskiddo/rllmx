package claude

import (
	"encoding/base64"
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
