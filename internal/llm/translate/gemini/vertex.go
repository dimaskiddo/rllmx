package gemini

import (
	"strconv"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// VertexCodec is a Gemini body for Vertex AI. Vertex refuses the id Gemini adds
// to a function call and its response, so the writer takes the ids off. An answer
// is read as Gemini's.
type VertexCodec struct{ GeminiCodec }

func init() { translate.Register(VertexCodec{}) }

// Name is the format name.
func (VertexCodec) Name() string { return translate.FormatVertex }

// WriteRequest writes the Gemini body and fits it to Vertex.
func (g VertexCodec) WriteRequest(r *translate.Request, c *translate.Ctx) ([]byte, error) {
	cc := *c
	cc.Safety = false
	body, err := g.GeminiCodec.WriteRequest(r, &cc)
	if err != nil {
		return nil, err
	}
	return dropCallIDs(body), nil
}

// dropCallIDs removes the ids from calls and responses.
func dropCallIDs(body []byte) []byte {
	contents := gjson.GetBytes(body, "contents")
	if !contents.IsArray() {
		return body
	}
	for i, turn := range contents.Array() {
		for j, part := range turn.Get("parts").Array() {
			base := "contents." + strconv.Itoa(i) + ".parts." + strconv.Itoa(j)
			if part.Get("functionCall.id").Exists() {
				body, _ = sjson.DeleteBytes(body, base+".functionCall.id")
			}
			if part.Get("functionResponse.id").Exists() {
				body, _ = sjson.DeleteBytes(body, base+".functionResponse.id")
			}
		}
	}
	return body
}
