package rules

import (
	"context"
	"testing"
)

func TestMaxBytesCountsBytesNotRunes(t *testing.T) {
	v, err := Engine().Make(context.Background(), map[string]any{"name": "éé"}, map[string]any{"name": "required|max_bytes:3"})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Fails() {
		t.Fatal("two runes in four bytes must be over a three-byte cap")
	}
	if got := v.Errors().One("name"); got != "The name field is too long." {
		t.Fatalf("message = %q", got)
	}
}

func TestMaxBytesAcceptsAValueAtTheCap(t *testing.T) {
	v, err := Engine().Make(context.Background(), map[string]any{"name": "abcd"}, map[string]any{"name": "required|max_bytes:4"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Fails() {
		t.Fatalf("a value of exactly the cap failed: %v", v.Errors().All())
	}
}

func TestPrintableRefusesAControlCharacter(t *testing.T) {
	for _, value := range []string{"a\nb", "a\x00b", "a\u0085b"} {
		v, err := Engine().Make(context.Background(), map[string]any{"name": value}, map[string]any{"name": "required|printable"})
		if err != nil {
			t.Fatal(err)
		}
		if !v.Fails() {
			t.Fatalf("%q passed", value)
		}
	}
}

func TestPrintableAcceptsOrdinaryText(t *testing.T) {
	v, err := Engine().Make(context.Background(), map[string]any{"name": "DeepSeek V4"}, map[string]any{"name": "required|printable"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Fails() {
		t.Fatalf("%v", v.Errors().All())
	}
}

func TestEngineRegistersBothRules(t *testing.T) {
	if _, err := Engine().Make(context.Background(), map[string]any{}, map[string]any{"a": "max_bytes:1", "b": "printable"}); err != nil {
		t.Fatalf("a rule is not registered: %v", err)
	}
}
