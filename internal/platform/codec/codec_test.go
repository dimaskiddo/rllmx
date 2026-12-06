package codec

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
)

// The codec must write exactly what encoding/json writes: every stored row and
// every wire body is compared, hashed or handed to a peer that expects those
// bytes.
func TestTheCodecWritesWhatTheStandardLibraryWrites(t *testing.T) {
	type embedded struct {
		B int `json:"b,omitempty"`
	}
	type sample struct {
		embedded
		String  string            `json:"string"`
		Float   float64           `json:"float"`
		Small   float64           `json:"small"`
		Big     float64           `json:"big"`
		NegZero float64           `json:"negzero"`
		Map     map[string]string `json:"map"`
		Raw     RawMessage        `json:"raw"`
		Num     Number            `json:"num"`
		Slice   []any             `json:"slice"`
		Empty   *int              `json:"empty,omitempty"`
	}
	values := []any{
		sample{
			String:  "a<b>&c\u2028\u2029",
			Float:   1.0 / 3.0,
			Small:   1e-7,
			Big:     1e21,
			NegZero: math.Copysign(0, -1),
			Map:     map[string]string{"z": "1", "a": "2", "m": "<"},
			Raw:     RawMessage(` { "k" : 1 } `),
			Num:     Number("123456789012345678901234567890"),
			Slice:   []any{true, nil, Number("1.0"), "x"},
		},
		map[string]any{"b": 2.5, "a": []any{1, "two"}, "c": map[string]any{"y": 1, "x": 2}},
		struct {
			V string `json:"v"`
		}{V: string([]byte{0xff, 'a'})},
		[]int{1, 2, 3},
		nil,
	}
	for _, v := range values {
		want, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Marshal(v)
		if err != nil {
			t.Fatalf("%T: %v", v, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%T:\n got %q\nwant %q", v, got, want)
		}
	}
}

var benchBody = []byte(`{"model":"claude-sonnet-4-5","max_tokens":4096,"stream":true,"temperature":0.7,` +
	`"system":"You are a careful engineer. Answer in the user's language and cite files.",` +
	`"messages":[{"role":"user","content":[{"type":"text","text":"Explain the pipeline, then list the files it reads."}]},` +
	`{"role":"assistant","content":[{"type":"text","text":"The pipeline starts at the handler and ends at the executor."}]}],` +
	`"tools":[{"name":"read_file","description":"Read one file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}]}`)

func BenchmarkUnmarshal(b *testing.B) {
	b.Run("codec", func(b *testing.B) {
		for b.Loop() {
			var v any
			if err := Unmarshal(benchBody, &v); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("encoding/json", func(b *testing.B) {
		for b.Loop() {
			var v any
			if err := json.Unmarshal(benchBody, &v); err != nil {
				b.Fatal(err)
			}
		}
	})
}

type benchPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type benchMessage struct {
	Role    string      `json:"role"`
	Content []benchPart `json:"content"`
}

type benchRequest struct {
	Model       string         `json:"model"`
	MaxTokens   int            `json:"max_tokens"`
	Stream      bool           `json:"stream"`
	Temperature float64        `json:"temperature"`
	System      string         `json:"system"`
	Messages    []benchMessage `json:"messages"`
	Tools       []struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Schema      map[string]any `json:"input_schema"`
	} `json:"tools"`
}

func BenchmarkMarshal(b *testing.B) {
	var v any
	if err := json.Unmarshal(benchBody, &v); err != nil {
		b.Fatal(err)
	}
	var typed benchRequest
	if err := json.Unmarshal(benchBody, &typed); err != nil {
		b.Fatal(err)
	}
	b.Run("map/codec", func(b *testing.B) {
		for b.Loop() {
			if _, err := Marshal(v); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("map/encoding_json", func(b *testing.B) {
		for b.Loop() {
			if _, err := json.Marshal(v); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("struct/codec", func(b *testing.B) {
		for b.Loop() {
			if _, err := Marshal(typed); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("struct/encoding_json", func(b *testing.B) {
		for b.Loop() {
			if _, err := json.Marshal(typed); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// A marshaler and a raw message keep their own bytes, and a stream decodes the
// same values the standard library reads.
func TestTheCodecReadsWhatTheStandardLibraryReads(t *testing.T) {
	body := []byte(`{"n":1.5,"n2":9007199254740993,"s":"x","arr":[1,2],"obj":{"b":true}}`)
	var ours map[string]any
	dec := NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&ours); err != nil {
		t.Fatal(err)
	}
	var theirs map[string]any
	std := json.NewDecoder(bytes.NewReader(body))
	std.UseNumber()
	if err := std.Decode(&theirs); err != nil {
		t.Fatal(err)
	}
	got, _ := Marshal(ours)
	want, _ := json.Marshal(theirs)
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded:\n got %s\nwant %s", got, want)
	}

	// A stream of values, read back to back, ends at EOF.
	stream := NewDecoder(bytes.NewReader([]byte("1\n2\n3")))
	for want := 1; want <= 3; want++ {
		var n int
		if err := stream.Decode(&n); err != nil || n != want {
			t.Fatalf("value %d: %d %v", want, n, err)
		}
	}
	var end int
	if err := stream.Decode(&end); err == nil {
		t.Fatal("the stream answered a fourth value")
	}

	if !Valid([]byte(`{"a":1}`)) || Valid([]byte(`{"a":`)) {
		t.Fatal("Valid disagrees with itself")
	}
}
