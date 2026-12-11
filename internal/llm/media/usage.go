package media

import "github.com/tidwall/gjson"

// WholeCount reads the first of the named fields of obj that is present as a
// non-negative whole number, and says which one it was. A field that is present
// and is anything else (text, a fraction, a negative) is no count at all: a
// number a provider got wrong is never made right by reading the next name.
func WholeCount(obj gjson.Result, names ...string) (int64, string, bool) {
	for _, name := range names {
		v := obj.Get(name)
		if !v.Exists() {
			continue
		}
		if v.Type != gjson.Number || v.Float() != float64(v.Int()) || v.Int() < 0 {
			return 0, "", false
		}
		return v.Int(), name, true
	}
	return 0, "", false
}

// TokenCounts reads the input and output counts of a usage object under the
// spelling the provider used (Responses or chat), with the names it found them
// under. It reports false unless both are present and whole.
func TokenCounts(u gjson.Result) (in, out int64, inName, outName string, ok bool) {
	in, inName, ok1 := WholeCount(u, "input_tokens", "prompt_tokens")
	out, outName, ok2 := WholeCount(u, "output_tokens", "completion_tokens")
	return in, out, inName, outName, ok1 && ok2
}
