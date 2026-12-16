package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestRawRoundTripAllFrameTypes(t *testing.T) {
	frames := []Frame{
		{Type: FrameOpen, StreamID: 0, Payload: []byte(`{"url":"https://a.qdmux.roblox.com:60451/wt"}`)},
		{Type: FrameOpenOK, StreamID: 0, Payload: []byte(`{"maxDatagramSize":1200}`)},
		{Type: FrameOpenErr, StreamID: 0, Payload: []byte(`{"name":"WebTransportError","message":"boom","source":"session"}`)},
		{Type: FrameClose, StreamID: 0, Payload: EncodeClosePayload(279, "RBX1:00000117")},
		{Type: FrameDatagram, StreamID: 0, Payload: []byte{1, 2, 3, 4, 255}},
		{Type: FrameStreamOpen, StreamID: 2, Payload: []byte{StreamKindUni}},
		{Type: FrameStreamData, StreamID: 2, Payload: []byte("hello roblox")},
		{Type: FrameStreamFin, StreamID: 2, Payload: nil},
		{Type: FrameStreamReset, StreamID: 4, Payload: EncodeUint32(42)},
		{Type: FrameStreamStopSending, StreamID: 5, Payload: EncodeUint32(99)},
		{Type: FramePing, StreamID: 0, Payload: []byte{0, 0, 0, 0, 0, 1, 2, 3}},
		{Type: FramePong, StreamID: 0, Payload: []byte{0, 0, 0, 0, 0, 1, 2, 3}},
	}

	for _, f := range frames {
		raw, err := f.EncodeRaw()
		if err != nil {
			t.Fatalf("EncodeRaw(%x): %v", f.Type, err)
		}
		got, err := DecodeRaw(raw)
		if err != nil {
			t.Fatalf("DecodeRaw(%x): %v", f.Type, err)
		}
		if got.Type != f.Type || got.StreamID != f.StreamID || !bytes.Equal(got.Payload, f.Payload) {
			t.Fatalf("roundtrip mismatch for type %x: got=%+v want=%+v", f.Type, got, f)
		}
	}
}

func TestLengthPrefixedStreamRoundTrip(t *testing.T) {
	in := []Frame{
		{Type: FrameDatagram, StreamID: 0, Payload: []byte("dgram-1")},
		{Type: FrameStreamOpen, StreamID: 1, Payload: []byte{StreamKindBidi}},
		{Type: FrameStreamData, StreamID: 1, Payload: bytes.Repeat([]byte("A"), 4096)},
		{Type: FrameClose, StreamID: 0, Payload: EncodeClosePayload(0, "RBX1:deadbeef")},
	}

	var buf bytes.Buffer
	for _, f := range in {
		b, err := f.EncodeLengthPrefixed()
		if err != nil {
			t.Fatalf("EncodeLengthPrefixed: %v", err)
		}
		buf.Write(b)
	}

	for i, want := range in {
		got, err := ReadLengthPrefixed(&buf)
		if err != nil {
			t.Fatalf("ReadLengthPrefixed[%d]: %v", i, err)
		}
		if got.Type != want.Type || got.StreamID != want.StreamID || !bytes.Equal(got.Payload, want.Payload) {
			t.Fatalf("stream mismatch[%d]: got=%+v want=%+v", i, got, want)
		}
	}
}

func TestBoundsAndCloseCodec(t *testing.T) {
	if _, err := DecodeRaw([]byte{1, 2}); !errors.Is(err, ErrFrameTooShort) {
		t.Fatalf("expected ErrFrameTooShort, got %v", err)
	}
	tooBig := Frame{Type: FrameStreamData, StreamID: 1, Payload: make([]byte, MaxFramePayload+1)}
	if _, err := tooBig.EncodeRaw(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("expected ErrFrameTooLarge, got %v", err)
	}

	code, reason, err := DecodeClosePayload(EncodeClosePayload(512, "RBX1:00000117"))
	if err != nil {
		t.Fatalf("DecodeClosePayload: %v", err)
	}
	if code != 512 || reason != "RBX1:00000117" {
		t.Fatalf("got (%d, %q)", code, reason)
	}

	jf, err := JSONFrame(FrameOpenOK, 0, OpenResponse{MaxDatagramSize: 1200})
	if err != nil {
		t.Fatalf("JSONFrame: %v", err)
	}
	var resp OpenResponse
	if err := json.Unmarshal(jf.Payload, &resp); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if resp.MaxDatagramSize != 1200 {
		t.Fatalf("unexpected MaxDatagramSize %d", resp.MaxDatagramSize)
	}
}
