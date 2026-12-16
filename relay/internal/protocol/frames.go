package protocol

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// RBXWT v1 frame types.
const (
	FrameOpen              byte = 0x01
	FrameOpenOK            byte = 0x02
	FrameOpenErr           byte = 0x03
	FrameClose             byte = 0x04
	FrameDatagram          byte = 0x10
	FrameStreamOpen        byte = 0x20
	FrameStreamData        byte = 0x21
	FrameStreamFin         byte = 0x22
	FrameStreamReset       byte = 0x23
	FrameStreamStopSending byte = 0x24
	FramePing              byte = 0x30
	FramePong              byte = 0x31
)

// Stream kinds encoded in FrameStreamOpen payload.
const (
	StreamKindUni  byte = 0x00
	StreamKindBidi byte = 0x01
)

// Protocol limits.
const (
	HeaderSize       = 5
	MaxFramePayload  = 1 << 20 // 1 MiB
	MaxStreamChunk   = 32 * 1024
	MaxCloseReason   = 1024
)

var (
	ErrFrameTooShort = errors.New("protocol: frame shorter than 5-byte header")
	ErrFrameTooLarge = errors.New("protocol: frame exceeds max allowed size")
)

// Frame represents a single multiplexed RBXWT v1 packet.
type Frame struct {
	Type     byte
	StreamID uint32
	Payload  []byte
}

// OpenRequest is sent as JSON in FrameOpen (or POST /v1/wt/http/open).
type OpenRequest struct {
	URL                     string   `json:"url"`
	Origin                  string   `json:"origin,omitempty"`
	Token                   string   `json:"token,omitempty"`
	ServerCertificateHashes []string `json:"serverCertificateHashes,omitempty"`
	AllowPooling            bool     `json:"allowPooling,omitempty"`
	RequireUnreliable       bool     `json:"requireUnreliable,omitempty"`
}

// OpenResponse is sent as JSON in FrameOpenOK (or POST /v1/wt/http/open response).
type OpenResponse struct {
	SessionID          string `json:"sessionId,omitempty"`
	MaxDatagramSize    int    `json:"maxDatagramSize"`
	NegotiatedProtocol string `json:"negotiatedProtocol,omitempty"`
}

// ErrorPayload is sent as JSON in FrameOpenErr (or HTTP error response).
type ErrorPayload struct {
	Name            string  `json:"name"`
	Message         string  `json:"message"`
	Source          string  `json:"source"`
	StreamErrorCode *uint32 `json:"streamErrorCode,omitempty"`
}

// EncodeRaw encodes f into [1B type][4B streamId BE][payload].
func (f Frame) EncodeRaw() ([]byte, error) {
	if len(f.Payload) > MaxFramePayload {
		return nil, ErrFrameTooLarge
	}
	buf := make([]byte, HeaderSize+len(f.Payload))
	buf[0] = f.Type
	binary.BigEndian.PutUint32(buf[1:5], f.StreamID)
	copy(buf[5:], f.Payload)
	return buf, nil
}

// DecodeRaw decodes a WebSocket binary frame from data.
func DecodeRaw(data []byte) (Frame, error) {
	if len(data) < HeaderSize {
		return Frame{}, ErrFrameTooShort
	}
	if len(data)-HeaderSize > MaxFramePayload {
		return Frame{}, ErrFrameTooLarge
	}
	payload := make([]byte, len(data)-HeaderSize)
	copy(payload, data[HeaderSize:])
	return Frame{
		Type:     data[0],
		StreamID: binary.BigEndian.Uint32(data[1:5]),
		Payload:  payload,
	}, nil
}

// EncodeLengthPrefixed encodes f into [4B totalLen BE][1B type][4B streamId BE][payload].
func (f Frame) EncodeLengthPrefixed() ([]byte, error) {
	if len(f.Payload) > MaxFramePayload {
		return nil, ErrFrameTooLarge
	}
	rawLen := HeaderSize + len(f.Payload)
	buf := make([]byte, 4+rawLen)
	binary.BigEndian.PutUint32(buf[0:4], uint32(rawLen))
	buf[4] = f.Type
	binary.BigEndian.PutUint32(buf[5:9], f.StreamID)
	copy(buf[9:], f.Payload)
	return buf, nil
}

// ReadLengthPrefixed reads a single length-prefixed frame from r.
func ReadLengthPrefixed(r io.Reader) (Frame, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return Frame{}, err
	}
	rawLen := binary.BigEndian.Uint32(lenBuf[:])
	if rawLen < HeaderSize {
		return Frame{}, ErrFrameTooShort
	}
	if rawLen > HeaderSize+MaxFramePayload {
		return Frame{}, ErrFrameTooLarge
	}
	raw := make([]byte, rawLen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return Frame{}, err
	}
	return Frame{
		Type:     raw[0],
		StreamID: binary.BigEndian.Uint32(raw[1:5]),
		Payload:  raw[5:],
	}, nil
}

// EncodeClosePayload serializes a closeCode and UTF-8 reason string.
func EncodeClosePayload(code uint32, reason string) []byte {
	rb := []byte(reason)
	if len(rb) > MaxCloseReason {
		rb = rb[:MaxCloseReason]
	}
	buf := make([]byte, 4+len(rb))
	binary.BigEndian.PutUint32(buf[0:4], code)
	copy(buf[4:], rb)
	return buf
}

// DecodeClosePayload parses a FrameClose payload. Empty payloads default to code 0, "".
func DecodeClosePayload(payload []byte) (uint32, string, error) {
	if len(payload) == 0 {
		return 0, "", nil
	}
	if len(payload) < 4 {
		return 0, "", fmt.Errorf("invalid close payload length %d", len(payload))
	}
	code := binary.BigEndian.Uint32(payload[0:4])
	reason := string(payload[4:])
	return code, reason, nil
}

// EncodeUint32 serializes a big-endian uint32.
func EncodeUint32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

// DecodeUint32 parses a big-endian uint32 (empty payload returns 0).
func DecodeUint32(payload []byte) uint32 {
	if len(payload) < 4 {
		return 0
	}
	return binary.BigEndian.Uint32(payload[0:4])
}

// JSONFrame builds a Frame whose Payload is JSON-marshaled v.
func JSONFrame(typ byte, streamID uint32, v any) (Frame, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return Frame{}, err
	}
	return Frame{
		Type:     typ,
		StreamID: streamID,
		Payload:  b,
	}, nil
}
