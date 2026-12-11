package claude

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The C form is a protobuf envelope: a version, a container, and in the
// container a channel block that carries the model's signature. Version 4 and
// later (CAQS) signs a block kind instead of a model name.
const (
	caqsVersion     = 4
	wireVarint      = 0
	wireFixed64     = 1
	wireBytes       = 2
	wireFixed32     = 5
	modelTextPrefix = "claude-"
)

var contextUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var errEnvelope = errors.New("claude: malformed signature envelope")

// claudeEnvelope reports a C-form signature: strict base64 (no padding to add,
// no stray character to skip) and every field the way Anthropic writes it. The
// marker byte 0x08 is the tag of the version field, so the walk checks it.
func claudeEnvelope(sig string) bool {
	b, err := base64.StdEncoding.DecodeString(sig)
	// The decoder skips a newline, so the round trip is what proves nothing was
	// skipped.
	if err != nil || len(b) == 0 || base64.StdEncoding.EncodeToString(b) != sig {
		return false
	}
	return inspectEnvelope(b) == nil
}

func inspectEnvelope(b []byte) error {
	var version uint64
	var container []byte
	err := walkFields(b, func(num uint64, wire int, v uint64, raw []byte) error {
		switch num {
		case 1:
			if wire != wireVarint {
				return errEnvelope
			}
			version = v
		case 2:
			if wire != wireBytes {
				return errEnvelope
			}
			container = raw
		case 3:
			if wire != wireVarint {
				return errEnvelope
			}
		}
		return nil
	})
	if err != nil || container == nil {
		return errEnvelope
	}
	var channel []byte
	outer := 0
	err = walkFields(container, func(num uint64, wire int, _ uint64, raw []byte) error {
		switch num {
		case 1:
			if wire != wireBytes {
				return errEnvelope
			}
			channel = raw
		case 5:
			if wire != wireBytes {
				return errEnvelope
			}
			outer = len(raw)
		}
		return nil
	})
	if err != nil || channel == nil {
		return errEnvelope
	}
	return inspectChannel(channel, version >= caqsVersion, outer > 0)
}

func inspectChannel(b []byte, caqs, outerSignature bool) error {
	var haveID, haveSig, haveModel bool
	var kind string
	err := walkFields(b, func(num uint64, wire int, _ uint64, raw []byte) error {
		switch num {
		case 1:
			if wire != wireVarint {
				return errEnvelope
			}
			haveID = true
		case 2, 3, 7:
			if wire != wireVarint {
				return errEnvelope
			}
		case 5:
			if wire != wireBytes || len(raw) == 0 {
				return errEnvelope
			}
			haveSig = true
		case 6:
			if wire != wireBytes || !utf8.Valid(raw) || !strings.HasPrefix(string(raw), modelTextPrefix) {
				return errEnvelope
			}
			haveModel = true
		case 8:
			if wire != wireBytes || !utf8.Valid(raw) {
				return errEnvelope
			}
			kind = string(raw)
		case 11:
			if wire != wireBytes || !utf8.Valid(raw) || !contextUUID.Match(raw) {
				return errEnvelope
			}
		}
		return nil
	})
	if err != nil || !haveID {
		return errEnvelope
	}
	if caqs {
		if kind != "thinking" && kind != "narration" {
			return errEnvelope
		}
		return orSignature(haveSig || outerSignature)
	}
	if !haveModel {
		return errEnvelope
	}
	return orSignature(haveSig)
}

func orSignature(ok bool) error {
	if !ok {
		return errEnvelope
	}
	return nil
}

// walkFields reads the top-level fields of one protobuf message. It is strict
// the way a real decoder is: a truncated length, a field number of zero or a
// wire type this format never uses ends the walk with an error.
func walkFields(b []byte, visit func(num uint64, wire int, v uint64, raw []byte) error) error {
	for off := 0; off < len(b); {
		tag, n := uvarint(b[off:])
		if n == 0 || tag>>3 == 0 {
			return errEnvelope
		}
		off += n
		num, wire := tag>>3, int(tag&7)
		switch wire {
		case wireVarint:
			v, n := uvarint(b[off:])
			if n == 0 {
				return errEnvelope
			}
			off += n
			if err := visit(num, wire, v, nil); err != nil {
				return err
			}
		case wireBytes:
			size, n := uvarint(b[off:])
			off += n
			if n == 0 || size > uint64(len(b)-off) {
				return errEnvelope
			}
			if err := visit(num, wire, 0, b[off:off+int(size)]); err != nil {
				return err
			}
			off += int(size)
		case wireFixed64, wireFixed32:
			size := 8
			if wire == wireFixed32 {
				size = 4
			}
			if len(b)-off < size {
				return errEnvelope
			}
			off += size
			if err := visit(num, wire, 0, nil); err != nil {
				return err
			}
		default:
			return errEnvelope
		}
	}
	return nil
}

// uvarint reads one varint; n is 0 when it is truncated or does not fit 64 bits.
func uvarint(b []byte) (v uint64, n int) {
	v, n = binary.Uvarint(b)
	if n <= 0 {
		return 0, 0
	}
	return v, n
}
