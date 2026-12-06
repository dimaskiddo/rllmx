package settings

import (
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

// The shapes a real .env file takes are pinned here, so a parser change that
// silently reinterprets one is caught.
func TestTheEnvParserReadsTheShapesARealFileUses(t *testing.T) {
	cases := map[string]struct {
		text string
		want map[string]string
	}{
		"plain":             {"A=1\nB=two\n", map[string]string{"A": "1", "B": "two"}},
		"quoted":            {"A=\"a b\"\nB='c d'\n", map[string]string{"A": "a b", "B": "c d"}},
		"space around":      {"A = 1\n", map[string]string{"A": "1"}},
		"export":            {"export A=1\n", map[string]string{"A": "1"}},
		"inline comment":    {"A=1 # note\n", map[string]string{"A": "1"}},
		"blank and comment": {"\n# note\nA=1\n\n", map[string]string{"A": "1"}},
		"escaped quote":     {"A=\"a\\\"b\"\n", map[string]string{"A": `a"b`}},
		"colon":             {"A: 1\n", map[string]string{"A": "1"}},
		"empty":             {"A=\n", map[string]string{"A": ""}},
		"crlf":              {"A=1\r\nB=2\r\n", map[string]string{"A": "1", "B": "2"}},
		// A hash needs whitespace before it to start a comment; otherwise it is
		// part of the value, which is the common .env rule.
		"hash in value": {"B=2#note\n", map[string]string{"B": "2#note"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := godotenv.Parse(strings.NewReader(c.text))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestAMalformedLineIsRefused(t *testing.T) {
	if _, err := godotenv.Parse(strings.NewReader("A=\"unterminated\n")); err == nil {
		t.Fatal("an unterminated value was accepted")
	}
}
