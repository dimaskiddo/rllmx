package stt

import (
	"encoding/binary"
	"testing"
)

func TestAMonoWavAtTheRateComesBackAsItsSamples(t *testing.T) {
	for _, rate := range []int{16000, 24000} {
		pcm, ok := wavPCM(wavBytes(rate, 1), rate)
		if !ok || len(pcm) != 2400 {
			t.Fatalf("%d Hz: ok=%v, %d bytes", rate, ok, len(pcm))
		}
	}
}

func TestAWavAtAnotherRateOrShapeIsRefused(t *testing.T) {
	for name, b := range map[string][]byte{
		"another rate":  wavBytes(24000, 1),
		"stereo":        wavBytes(16000, 2),
		"a short file":  wavBytes(16000, 1)[:20],
		"not a wav":     []byte("audio"),
		"an empty file": nil,
		"8 bit": func() []byte {
			b := wavBytes(16000, 1)
			binary.LittleEndian.PutUint16(b[34:], 8)
			return b
		}(),
		"float samples": func() []byte {
			b := wavBytes(16000, 1)
			binary.LittleEndian.PutUint16(b[20:], 3)
			return b
		}(),
		"a data chunk that claims more than the file holds": func() []byte {
			b := wavBytes(16000, 1)
			binary.LittleEndian.PutUint32(b[40:], 1<<30)
			return b
		}(),
	} {
		if _, ok := wavPCM(b, 16000); ok {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAWavLongerThanTheLimitIsRefused(t *testing.T) {
	const rate = 16000
	over := make([]byte, 44+120*rate*2+2)
	copy(over, wavBytes(rate, 1)[:44])
	binary.LittleEndian.PutUint32(over[40:], uint32(120*rate*2+2))
	if _, ok := wavPCM(over, rate); ok {
		t.Fatal("a file past 120 seconds was accepted")
	}
	exact := make([]byte, 44+120*rate*2)
	copy(exact, wavBytes(rate, 1)[:44])
	binary.LittleEndian.PutUint32(exact[40:], uint32(120*rate*2))
	if pcm, ok := wavPCM(exact, rate); !ok || len(pcm) != 120*rate*2 {
		t.Fatalf("a file of exactly 120 seconds was refused: %v %d", ok, len(pcm))
	}
}

func TestTheCodexCheckIsTheSameRuleAt24kHz(t *testing.T) {
	if !wav24kMono(wavBytes(24000, 1)) || wav24kMono(wavBytes(16000, 1)) {
		t.Fatal("the Codex rule changed")
	}
}

// Chunks may precede the data chunk, a data chunk may follow an odd-sized one, and
// trailing bytes after the samples are not samples.
func TestAWavWithExtraChunksIsReadByItsChunks(t *testing.T) {
	base := wavBytes(16000, 1)
	list := append([]byte("LIST"), 5, 0, 0, 0, 'a', 'b', 'c', 'd', 'e', 0) // an odd-sized chunk plus its pad byte
	b := append(append(append([]byte{}, base[:36]...), list...), base[36:]...)
	b = append(b, []byte("trailer")...)
	pcm, ok := wavPCM(b, 16000)
	if !ok || len(pcm) != 2400 {
		t.Fatalf("ok=%v, %d bytes", ok, len(pcm))
	}
}

func TestAWavThatIsNotTheRiffAndWaveItNamesIsRefused(t *testing.T) {
	for name, b := range map[string][]byte{
		"RIFX":     append([]byte("RIFX"), wavBytes(16000, 1)[4:]...),
		"not WAVE": func() []byte { b := wavBytes(16000, 1); copy(b[8:], "AVI "); return b }(),
	} {
		if _, ok := wavPCM(b, 16000); ok {
			t.Errorf("%s was accepted", name)
		}
	}
}

// A chunk that claims to run past the end of the file ends the read: the data
// chunk after it is not looked for in bytes that are not there.
func TestAChunkThatRunsPastTheEndOfTheFileIsRefusedNotSkipped(t *testing.T) {
	b := wavBytes(16000, 1)
	truncated := append([]byte{}, b[:36]...)
	truncated = append(truncated, []byte("junk")...)
	truncated = append(truncated, 0xff, 0xff, 0, 0) // claims 65535 bytes
	truncated = append(truncated, b[36:]...)
	if _, ok := wavPCM(truncated, 16000); ok {
		t.Fatal("a chunk past the end of the file was skipped over")
	}
}

// A data chunk that claims more samples than the file holds, yet fewer than the
// duration limit, must be refused rather than read past the end of the bytes.
func TestADataChunkThatClaimsMoreThanTheFileHoldsIsRefusedNotSliced(t *testing.T) {
	b := wavBytes(16000, 1) // holds 2400 bytes of samples
	binary.LittleEndian.PutUint32(b[40:], 50000)
	if pcm, ok := wavPCM(b, 16000); ok {
		t.Fatalf("a chunk longer than its file was returned: %d bytes", len(pcm))
	}
}
