package main

import (
	"errors"
	"strings"
	"testing"
)

// The file is read before cobra parses anything, so this reader must agree with
// every spelling cobra accepts for the flag.
func TestTheEnvFlagIsReadInEverySpellingCobraAccepts(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"long equals":    {[]string{"--env=a.env"}, "a.env"},
		"long separate":  {[]string{"--env", "a.env"}, "a.env"},
		"short separate": {[]string{"-e", "a.env"}, "a.env"},
		"short equals":   {[]string{"-e=a.env"}, "a.env"},
		"short attached": {[]string{"-ea.env"}, "a.env"},
		"after command":  {[]string{"keys:list", "-e", "a.env"}, "a.env"},
		"none":           {[]string{"keys:list"}, ""},
		"flag as value":  {[]string{"-e", "--yes"}, ""},
		"after the stop": {[]string{"--", "-e", "a.env"}, ""},
	} {
		if got := envFlag(tc.args); got != tc.want {
			t.Errorf("%s: envFlag(%v) = %q, want %q", name, tc.args, got, tc.want)
		}
	}
}

// A command's failure can carry an upstream URL with a token in it, and the
// terminal is a place logs and screenshots come from.
func TestAnErrorPrintedAtTheTopIsScrubbed(t *testing.T) {
	out := scrubbed(errors.New(`Get "https://api.example.com/v1?api_key=sk-secret-value-1234567890": EOF`))
	if strings.Contains(out, "sk-secret-value") {
		t.Fatalf("the secret reached the terminal: %s", out)
	}
}
