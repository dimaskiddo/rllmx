package media

import (
	"testing"

	"github.com/tidwall/gjson"
)

func TestWholeCountReadsTheFirstNameThatIsThere(t *testing.T) {
	obj := gjson.Parse(`{"b":7,"c":9}`)
	if n, name, ok := WholeCount(obj, "a", "b", "c"); !ok || n != 7 || name != "b" {
		t.Fatalf("%d %q %v", n, name, ok)
	}
	if n, _, ok := WholeCount(gjson.Parse(`{"a":0}`), "a"); !ok || n != 0 {
		t.Fatalf("zero is a count: %d %v", n, ok)
	}
}

// A name that is present and wrong ends the read: reading the next name instead
// would make a bad number good by looking elsewhere.
func TestWholeCountDoesNotFallThroughAPresentButBadField(t *testing.T) {
	for name, body := range map[string]string{
		"a negative": `{"a":-1,"b":5}`, "a fraction": `{"a":1.5,"b":5}`, "text": `{"a":"1","b":5}`, "null": `{"a":null,"b":5}`,
		"an object": `{"a":{},"b":5}`, "a bool": `{"a":true,"b":5}`,
	} {
		if n, _, ok := WholeCount(gjson.Parse(body), "a", "b"); ok {
			t.Errorf("%s: read %d from the next name", name, n)
		}
	}
}

func TestWholeCountOfAnythingButAnObjectIsNothing(t *testing.T) {
	for _, body := range []string{`5`, `"x"`, `null`, `[1]`, ``, `not json`} {
		if _, _, ok := WholeCount(gjson.Parse(body), "a"); ok {
			t.Errorf("%q gave a count", body)
		}
	}
	if _, _, ok := WholeCount(gjson.Parse(`{"a":1}`)); ok {
		t.Error("no names gave a count")
	}
}

func TestWholeCountAcceptsTheLargestWholeNumberAndRefusesPastIt(t *testing.T) {
	if n, _, ok := WholeCount(gjson.Parse(`{"a":9007199254740991}`), "a"); !ok || n != 9007199254740991 {
		t.Fatalf("%d %v", n, ok)
	}
	if _, _, ok := WholeCount(gjson.Parse(`{"a":1e30}`), "a"); ok {
		t.Error("a number past the integer range was read as a count")
	}
}

func TestTokenCountsNeedsBothSidesWholeAndSaysWhichNamesItRead(t *testing.T) {
	in, out, inName, outName, ok := TokenCounts(gjson.Parse(`{"prompt_tokens":3,"output_tokens":4}`))
	if !ok || in != 3 || out != 4 || inName != "prompt_tokens" || outName != "output_tokens" {
		t.Fatalf("%d %d %q %q %v", in, out, inName, outName, ok)
	}
	for _, body := range []string{`{}`, `{"input_tokens":1}`, `{"input_tokens":1,"output_tokens":-1}`, `{"input_tokens":"1","output_tokens":2}`} {
		if _, _, _, _, ok := TokenCounts(gjson.Parse(body)); ok {
			t.Errorf("%s was read as counts", body)
		}
	}
}
