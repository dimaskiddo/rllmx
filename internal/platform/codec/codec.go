// Package codec is the one JSON entry point: encoding/json, named here so a
// call site depends on this package instead of on whichever encoder the
// standard library swaps in.
package codec

import (
	"encoding/json"
	"io"
)

// RawMessage and Number are the standard library's types, so a value written by
// this package stays interchangeable with any code that still uses it.
type (
	RawMessage = json.RawMessage
	Number     = json.Number
)

func Marshal(v any) ([]byte, error) { return json.Marshal(v) }
func MarshalIndent(v any, prefix, indent string) ([]byte, error) {
	return json.MarshalIndent(v, prefix, indent)
}
func Unmarshal(data []byte, v any) error   { return json.Unmarshal(data, v) }
func Valid(data []byte) bool               { return json.Valid(data) }
func NewDecoder(r io.Reader) *json.Decoder { return json.NewDecoder(r) }
func NewEncoder(w io.Writer) *json.Encoder { return json.NewEncoder(w) }
