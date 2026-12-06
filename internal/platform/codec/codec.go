// Package codec is the one JSON codec. It is bytedance/sonic on the platforms
// where its JIT builds, and it falls back to encoding/json by itself everywhere
// else, so a cross-build needs no tag of its own. Both paths are held to
// encoding/json's own bytes by this package's test.
package codec

import (
	"encoding/json"
	"io"

	"github.com/bytedance/sonic"
)

// RawMessage and Number are the standard library's types, so a value written by
// this package stays interchangeable with any code that still uses it.
type (
	RawMessage = json.RawMessage
	Number     = json.Number
)

// std is the configuration that writes what encoding/json writes: HTML
// escaped, map keys sorted, strings checked as UTF-8.
var std = sonic.ConfigStd

// Decoder reads a stream of JSON values.
type Decoder interface {
	Decode(v any) error
	More() bool
	UseNumber()
	DisallowUnknownFields()
	Buffered() io.Reader
}

// Encoder writes JSON values.
type Encoder interface {
	Encode(v any) error
	SetEscapeHTML(on bool)
	SetIndent(prefix, indent string)
}

func Marshal(v any) ([]byte, error) { return std.Marshal(v) }
func MarshalIndent(v any, prefix, indent string) ([]byte, error) {
	return std.MarshalIndent(v, prefix, indent)
}
func Unmarshal(data []byte, v any) error { return std.Unmarshal(data, v) }
func Valid(data []byte) bool             { return std.Valid(data) }
func NewDecoder(r io.Reader) Decoder     { return std.NewDecoder(r) }
func NewEncoder(w io.Writer) Encoder     { return std.NewEncoder(w) }
