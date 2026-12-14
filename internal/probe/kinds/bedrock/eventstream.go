package bedrock

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// The AWS event stream is a sequence of binary messages:
//
//	total length (4) | headers length (4) | prelude CRC (4)
//	headers          | payload            | message CRC (4)
//
// All integers are big-endian; both CRCs are CRC-32 (IEEE).
const (
	preludeLen = 12
	crcLen     = 4
	// maxMessage bounds one message. ConverseStream frames are a few hundred
	// bytes; anything near this size is not a frame we want to buffer.
	maxMessage = 1 << 20
)

var errFrame = errors.New("bedrock: malformed event stream frame")

// message is one decoded event. Only string headers are kept: they are the
// ones that say what the event is.
type message struct {
	headers map[string]string
	payload []byte
}

// readMessage decodes the next message. It returns io.EOF at a clean end of
// stream.
func readMessage(r io.Reader) (message, error) {
	var prelude [preludeLen]byte

	if _, err := io.ReadFull(r, prelude[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return message{}, errFrame
		}

		return message{}, err
	}

	total := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])

	if crc32.ChecksumIEEE(prelude[:8]) != binary.BigEndian.Uint32(prelude[8:12]) {
		return message{}, fmt.Errorf("%w: prelude checksum", errFrame)
	}

	if total < preludeLen+crcLen || total > maxMessage || headersLen > total-preludeLen-crcLen {
		return message{}, fmt.Errorf("%w: lengths %d/%d", errFrame, total, headersLen)
	}

	rest := make([]byte, total-preludeLen)
	if _, err := io.ReadFull(r, rest); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return message{}, errFrame
		}

		return message{}, err
	}

	body, sum := rest[:len(rest)-crcLen], binary.BigEndian.Uint32(rest[len(rest)-crcLen:])

	crc := crc32.Update(crc32.ChecksumIEEE(prelude[:]), crc32.IEEETable, body)
	if crc != sum {
		return message{}, fmt.Errorf("%w: message checksum", errFrame)
	}

	headers, err := parseHeaders(body[:headersLen])
	if err != nil {
		return message{}, err
	}

	return message{headers: headers, payload: body[headersLen:]}, nil
}

// Header value types, from the event stream encoding.
const (
	typeTrue = iota
	typeFalse
	typeByte
	typeShort
	typeInt
	typeLong
	typeBytes
	typeString
	typeTimestamp
	typeUUID
)

func parseHeaders(b []byte) (map[string]string, error) {
	out := map[string]string{}

	for len(b) > 0 {
		nameLen := int(b[0])
		if len(b) < 1+nameLen+1 {
			return nil, fmt.Errorf("%w: header name", errFrame)
		}

		name := string(b[1 : 1+nameLen])
		kind := b[1+nameLen]
		b = b[1+nameLen+1:]

		var size int

		switch kind {
		case typeTrue, typeFalse:
		case typeByte:
			size = 1
		case typeShort:
			size = 2
		case typeInt:
			size = 4
		case typeLong, typeTimestamp:
			size = 8
		case typeUUID:
			size = 16
		case typeBytes, typeString:
			if len(b) < 2 {
				return nil, fmt.Errorf("%w: header value length", errFrame)
			}

			size = int(binary.BigEndian.Uint16(b))
			b = b[2:]
		default:
			return nil, fmt.Errorf("%w: header type %d", errFrame, kind)
		}

		if len(b) < size {
			return nil, fmt.Errorf("%w: header value", errFrame)
		}

		if kind == typeString {
			out[name] = string(b[:size])
		}

		b = b[size:]
	}

	return out, nil
}
