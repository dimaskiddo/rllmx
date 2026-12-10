package toolloop

import (
	"crypto/sha256"
	"strconv"
	"testing"

	"github.com/dimaskiddo/rllmx/internal/llm/translate"
)

// plain signs the raw text: the pipeline's signer canonicalizes first, and its
// own tests cover that.
func plain(name, args string, failed bool) ([32]byte, bool) {
	if args == "bad" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(name + "\x00" + args + "\x00" + strconv.FormatBool(failed))), true
}

func call(id, name, args string) translate.Message {
	return translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{{ID: id, Name: name, Arguments: args}}}
}

func result(id string, failed bool) translate.Message {
	return translate.Message{Role: translate.RoleTool, ToolCallID: id, Error: failed, Content: translate.TextPart("out")}
}

func user(text string) translate.Message {
	return translate.Message{Role: translate.RoleUser, Content: translate.TextPart(text)}
}

// turns builds assistant/tool pairs from "name:args" strings, each with a new id.
func turns(spec ...string) []translate.Message {
	msgs := []translate.Message{user("do it")}
	for i, s := range spec {
		name, args := s[:1], s[2:]
		id := "c" + strconv.Itoa(i)
		msgs = append(msgs, call(id, name, args), result(id, false))
	}
	return msgs
}

func TestThreeIdenticalTurnsAreARepeat(t *testing.T) {
	got, ok := Detect(turns("r:{}", "r:{}", "r:{}"), plain)
	if !ok || got.Kind != KindRepeat || got.Count != 3 {
		t.Fatalf("%+v %v", got, ok)
	}
}

func TestTwoIdenticalTurnsAreNotYet(t *testing.T) {
	if got, ok := Detect(turns("r:{}", "r:{}"), plain); ok {
		t.Fatalf("%+v", got)
	}
}

func TestAnABABTradeIsACycle(t *testing.T) {
	got, ok := Detect(turns("a:1", "b:2", "a:1", "b:2"), plain)
	if !ok || got.Kind != KindCycle || got.Count != 4 {
		t.Fatalf("%+v %v", got, ok)
	}
	got, ok = Detect(turns("a:1", "b:2", "a:1", "b:2", "a:1", "b:2"), plain)
	if !ok || got.Kind != KindCycle || got.Count != 6 {
		t.Fatalf("a longer trade: %+v %v", got, ok)
	}
}

func TestABAIsNotACycleYet(t *testing.T) {
	if got, ok := Detect(turns("a:1", "b:2", "a:1"), plain); ok {
		t.Fatalf("%+v", got)
	}
}

func TestDifferentArgumentsToTheSameToolAreProgress(t *testing.T) {
	if got, ok := Detect(turns("r:file1", "r:file2", "r:file3", "r:file4"), plain); ok {
		t.Fatalf("reading four files fired: %+v", got)
	}
	if got, ok := Detect(turns("r:lines1-50", "r:lines51-100", "r:lines101-150"), plain); ok {
		t.Fatalf("reading three ranges fired: %+v", got)
	}
}

func TestARepeatThatChangedItsResultIsNotTheSameTurn(t *testing.T) {
	msgs := []translate.Message{user("go"),
		call("1", "r", "{}"), result("1", true),
		call("2", "r", "{}"), result("2", true),
		call("3", "r", "{}"), result("3", false),
	}
	if got, ok := Detect(msgs, plain); ok {
		t.Fatalf("a call that finally worked fired: %+v", got)
	}
	msgs[6] = result("3", true)
	if got, ok := Detect(msgs, plain); !ok || got.Kind != KindRepeat {
		t.Fatalf("three failures in a row did not fire: %+v %v", got, ok)
	}
}

func TestTextBetweenCallsStartsANewThread(t *testing.T) {
	msgs := turns("r:{}", "r:{}")
	msgs = append(msgs, user("try the other file"))
	msgs = append(msgs, turns("r:{}")[1:]...)
	if got, ok := Detect(msgs, plain); ok {
		t.Fatalf("a user turn did not end the run: %+v", got)
	}
	msgs = turns("r:{}", "r:{}")
	msgs = append(msgs, translate.Message{Role: translate.RoleAssistant, Content: translate.TextPart("thinking")})
	msgs = append(msgs, turns("r:{}")[1:]...)
	if got, ok := Detect(msgs, plain); ok {
		t.Fatalf("an assistant text turn did not end the run: %+v", got)
	}
}

func TestParallelCallsInOneTurnAreOneSignature(t *testing.T) {
	both := translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{
		{ID: "a", Name: "r", Arguments: "1"}, {ID: "b", Name: "r", Arguments: "2"},
	}}
	if got, ok := Detect([]translate.Message{user("x"), both, result("a", false), result("b", false)}, plain); ok {
		t.Fatalf("one turn with two calls fired: %+v", got)
	}
	var msgs []translate.Message
	msgs = append(msgs, user("x"))
	for range 3 {
		msgs = append(msgs, both, result("a", false), result("b", false))
	}
	if got, ok := Detect(msgs, plain); !ok || got.Kind != KindRepeat {
		t.Fatalf("three identical parallel turns: %+v %v", got, ok)
	}
}

func TestAResultIsMatchedToItsCallByIDThenByPosition(t *testing.T) {
	two := translate.Message{Role: translate.RoleAssistant, ToolCalls: []translate.ToolCall{
		{ID: "a", Name: "r", Arguments: "1"}, {ID: "b", Name: "r", Arguments: "2"},
	}}
	// The second call's result comes first: it must still mark the second call.
	got := results([]translate.Message{result("b", true), result("a", false)}, two.ToolCalls)
	if got[0] || !got[1] {
		t.Fatalf("by id: %v", got)
	}
	// No ids anywhere: by position.
	got = results([]translate.Message{{Role: translate.RoleTool, Error: true}, {Role: translate.RoleTool}}, two.ToolCalls)
	if !got[0] || got[1] {
		t.Fatalf("by position: %v", got)
	}
	// A result with no call and a call with no result do not panic or shift.
	got = results([]translate.Message{result("zzz", true), result("zzz", true), result("zzz", true)}, two.ToolCalls)
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if got := results(nil, two.ToolCalls); got[0] || got[1] {
		t.Fatalf("no results: %v", got)
	}
}

// A loop is read from the latest Window messages only: a long run of one call
// counts the turns the window holds, not every turn the conversation has.
func TestOnlyTheLatestWindowIsRead(t *testing.T) {
	var long []translate.Message
	for i := range Window/2 + 5 {
		id := "l" + strconv.Itoa(i)
		long = append(long, call(id, "r", "{}"), result(id, false))
	}
	got, ok := Detect(long, plain)
	if !ok || got.Kind != KindRepeat {
		t.Fatalf("a long loop: %+v %v", got, ok)
	}
	if got.Count != Window/2 {
		t.Fatalf("counted %d turns, want the %d the window holds", got.Count, Window/2)
	}
}

func TestACallWithUnreadableArgumentsEndsTheRun(t *testing.T) {
	msgs := turns("r:{}", "r:{}", "r:bad", "r:{}")
	if got, ok := Detect(msgs, plain); ok {
		t.Fatalf("%+v", got)
	}
	if _, ok := Detect(turns("r:{}", "r:{}", "r:{}"), nil); ok {
		t.Fatal("a nil signer fired")
	}
	if _, ok := Detect(nil, plain); ok {
		t.Fatal("no messages fired")
	}
}

func TestACycleNeedsTwoDifferentTurns(t *testing.T) {
	got, ok := Detect(turns("a:1", "a:1", "a:1", "a:1"), plain)
	if !ok || got.Kind != KindRepeat || got.Count != 4 {
		t.Fatalf("four equal turns are a repeat, not a cycle: %+v %v", got, ok)
	}
}

func BenchmarkDetect(b *testing.B) {
	msgs := turns("a:1", "b:2", "c:3", "a:1", "b:2", "c:3", "d:4", "e:5", "f:6", "g:7")
	b.ReportAllocs()
	for b.Loop() {
		Detect(msgs, plain)
	}
}
