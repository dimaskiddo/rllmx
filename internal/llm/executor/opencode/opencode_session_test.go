package opencode

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// opencodeTimeBits is the width of the time field the upstream decodes.
const opencodeTimeBits = 1 << 36

var opencodeSessionForm = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)

// sessionTime decodes the twelve hex digits after "ses_" back to the field the
// upstream reads: the time the session was minted and its counter.
func sessionTime(t *testing.T, id string) (int64, uint64) {
	t.Helper()
	if !opencodeSessionForm.MatchString(id) {
		t.Fatalf("%q does not match the shape", id)
	}
	var v uint64
	for _, c := range []byte(id[4:16]) {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint64(c - '0')
		default:
			v |= uint64(c-'a') + 10
		}
	}
	// The field is the complement of the value the CLI sends.
	v = ^v & (1<<48 - 1)
	return int64(v>>12) & (opencodeTimeBits - 1), v & 0xfff
}

func TestAnOpencodeSessionCarriesTheTimeItWasMinted(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_123)
	for i := 0; i < 3; i++ {
		got, counter := sessionTime(t, NewSessionID(now))
		if want := now.UnixMilli() & (opencodeTimeBits - 1); got != want {
			t.Errorf("time field %d, want %d", got, want)
		}
		if counter != 1 {
			t.Errorf("counter %d, want the one the CLI pins", counter)
		}
	}
}

func TestOneConversationKeepsOneSessionAndAnotherGetsItsOwn(t *testing.T) {
	var m sessionMemo
	now := time.UnixMilli(1_700_000_000_000)
	first := m.get("c1", now)
	if again := m.get("c1", now.Add(time.Hour)); again != first {
		t.Fatal("one conversation got two ids")
	}
	if m.get("c2", now) == first {
		t.Fatal("two conversations share an id")
	}
}

func TestARejectedSessionIsForgotten(t *testing.T) {
	var m sessionMemo
	now := time.UnixMilli(1_700_000_000_000)
	first := m.get("c1", now)
	m.forget("c1", first)
	if m.get("c1", now) == first {
		t.Fatal("the refused id came back")
	}
}

func TestALateRefusalKeepsTheNewerSession(t *testing.T) {
	var m sessionMemo
	now := time.UnixMilli(1_700_000_000_000)
	old := m.get("c1", now)
	m.forget("c1", old)
	fresh := m.get("c1", now)
	m.forget("c1", old)
	if m.get("c1", now) != fresh {
		t.Fatal("a refusal of an older id removed the newer one")
	}
}

func TestTheSessionMemoIsBoundedAndExpires(t *testing.T) {
	var m sessionMemo
	now := time.UnixMilli(1_700_000_000_000)
	first := m.get("a", now)
	if got := m.get("a", now.Add(sessionTTL+time.Minute)); got == first {
		t.Fatal("an expired id was kept")
	}
	for i := 0; i <= sessionSeedsMax; i++ {
		m.get(strings.Repeat("x", 8)+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)), now)
	}
	if len(m.entries) > sessionSeedsMax {
		t.Fatalf("the map grew to %d", len(m.entries))
	}
}

func TestTheOpencodeRequestIdIsShapedLikeTheClients(t *testing.T) {
	if got := opencodeRequestID(1_700_000_000_000); !regexp.MustCompile(`^msg_[0-9a-f]{12}[0-9A-Za-z]{14}$`).MatchString(got) {
		t.Fatalf("%q", got)
	}
}
