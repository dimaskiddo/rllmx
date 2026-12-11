package claude

import (
	"encoding/base64"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// maxSignature bounds the bytes a thinking signature may take, so a client
// string cannot make the router decode an unbounded payload. A real signature
// grows with the thinking it seals and stays far below this.
const maxSignature = 1 << 20

// claudeSignature reports a signature Anthropic could have issued: base64 whose
// decoded first byte is its marker, in the single-layer E form, the double-layer
// R form, or the C form of the newest models, whose protobuf envelope is
// checked field by field. A client's cache prefix before '#' is not part of it.
func claudeSignature(raw string) bool {
	sig := translate.SignatureBody(raw)
	if sig == "" || len(sig) > maxSignature {
		return false
	}
	switch sig[0] {
	case 'E':
		b, ok := decode(sig)
		return ok && len(b) > 0 && b[0] == 0x12
	case 'R':
		outer, ok := decode(sig)
		if !ok || len(outer) == 0 || outer[0] != 'E' {
			return false
		}
		inner, ok := decode(string(outer))
		return ok && len(inner) > 0 && inner[0] == 0x12
	case 'C':
		return claudeEnvelope(sig)
	}
	return false
}

// decode accepts padded and unpadded base64, because both forms reach the
// router from real transcripts.
func decode(s string) ([]byte, bool) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, true
	}
	b, err := base64.RawStdEncoding.DecodeString(s)
	return b, err == nil
}
