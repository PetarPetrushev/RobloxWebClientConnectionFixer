package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtmock"
	"github.com/coder/websocket"
)

type staticResolver map[string][]net.IPAddr

func (r staticResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if ips, ok := r[host]; ok {
		return ips, nil
	}
	return nil, fmt.Errorf("no entry for %s", host)
}

func newTestServer(t *testing.T, token string) (*httptest.Server, *wtmock.Server) {
	t.Helper()
	mockWT, err := wtmock.Start()
	if err != nil {
		t.Fatalf("wtmock.Start: %v", err)
	}
	cfg := config.Default()
	cfg.AuthToken = token
	cfg.AllowPrivateIPs = true
	cfg.DialTimeout = 8 * time.Second

	res := staticResolver{
		"mock.qdmux.roblox.com": {{IP: net.ParseIP("127.0.0.1")}},
	}
	h := NewHandler(cfg, res)
	ts := httptest.NewServer(h)
	t.Cleanup(func() {
		h.CloseAll()
		ts.Close()
		mockWT.Close()
	})
	return ts, mockWT
}

func TestHealthAndStatusPageNoTokenLeak(t *testing.T) {
	const secret = "super-secret-token-xyz"
	ts, _ := newTestServer(t, secret)

	// /health returns CORS headers & ok=true
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected /health status %d", resp.StatusCode)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS header on /health")
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /health: %v", err)
	}
	if health["ok"] != true {
		t.Fatalf("expected ok=true, got %+v", health)
	}

	// GET / without ?token MUST NOT leak secret
	unauthResp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	unauthBody, _ := io.ReadAll(unauthResp.Body)
	unauthResp.Body.Close()
	if strings.Contains(string(unauthBody), secret) {
		t.Fatalf("GET / leaked auth token without ?token= param")
	}

	// GET /?token=<secret> includes ?token=<secret> in copyable URL
	authResp, err := http.Get(ts.URL + "/?token=" + secret)
	if err != nil {
		t.Fatalf("GET /?token=: %v", err)
	}
	authBody, _ := io.ReadAll(authResp.Body)
	authResp.Body.Close()
	if !strings.Contains(string(authBody), "?token="+secret) {
		t.Fatalf("expected authenticated status page to contain ?token=%s", secret)
	}
}

func TestWebSocketRelayEndToEnd(t *testing.T) {
	const secret = "ws-secret-123"
	ts, mockWT := newTestServer(t, secret)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/wt"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 1. Bad token returns FrameOpenErr
	{
		c, _, err := websocket.Dial(ctx, wsURL, nil)
		if err != nil {
			t.Fatalf("ws dial (bad token): %v", err)
		}
		openFrame, _ := protocol.JSONFrame(protocol.FrameOpen, 0, protocol.OpenRequest{
			URL:   fmt.Sprintf("https://mock.qdmux.roblox.com:%d/wt", mockWT.Port),
			Token: "wrong",
		})
		raw, _ := openFrame.EncodeRaw()
		_ = c.Write(ctx, websocket.MessageBinary, raw)
		_, respBytes, err := c.Read(ctx)
		_ = c.CloseNow()
		if err != nil {
			t.Fatalf("read err frame: %v", err)
		}
		f, _ := protocol.DecodeRaw(respBytes)
		if f.Type != protocol.FrameOpenErr {
			t.Fatalf("expected FrameOpenErr, got 0x%02x", f.Type)
		}
	}

	// 2. Full valid session: OpenOK, Ping/Pong, Datagram, Uni + Bidi streams, Close capsule
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.CloseNow()

	openFrame, _ := protocol.JSONFrame(protocol.FrameOpen, 0, protocol.OpenRequest{
		URL:                     fmt.Sprintf("https://mock.qdmux.roblox.com:%d/wt?X%%2DRbx%%2DCapabilities=abc", mockWT.Port),
		Origin:                  "https://play.roblox.com",
		Token:                   secret,
		ServerCertificateHashes: []string{mockWT.CertHashB64},
	})
	rawOpen, _ := openFrame.EncodeRaw()
	if err := conn.Write(ctx, websocket.MessageBinary, rawOpen); err != nil {
		t.Fatalf("write FrameOpen: %v", err)
	}

	readFrame := func() protocol.Frame {
		_, b, rerr := conn.Read(ctx)
		if rerr != nil {
			t.Fatalf("conn.Read: %v", rerr)
		}
		f, derr := protocol.DecodeRaw(b)
		if derr != nil {
			t.Fatalf("DecodeRaw: %v", derr)
		}
		return f
	}
	sendFrame := func(f protocol.Frame) {
		b, eerr := f.EncodeRaw()
		if eerr != nil {
			t.Fatalf("EncodeRaw: %v", eerr)
		}
		if werr := conn.Write(ctx, websocket.MessageBinary, b); werr != nil {
			t.Fatalf("conn.Write: %v", werr)
		}
	}

	okF := readFrame()
	if okF.Type != protocol.FrameOpenOK {
		t.Fatalf("expected FrameOpenOK, got 0x%02x: %s", okF.Type, string(okF.Payload))
	}

	// Ping / Pong
	sendFrame(protocol.Frame{Type: protocol.FramePing, Payload: []byte{0, 0, 0, 0, 0, 0, 0, 42}})
	pongF := readFrame()
	if pongF.Type != protocol.FramePong || len(pongF.Payload) != 8 || pongF.Payload[7] != 42 {
		t.Fatalf("unexpected pong: %+v", pongF)
	}

	// Datagram echo
	sendFrame(protocol.Frame{Type: protocol.FrameDatagram, Payload: []byte("ws-dgram")})
	dgF := readFrame()
	if dgF.Type != protocol.FrameDatagram || string(dgF.Payload) != "ws-dgram" {
		t.Fatalf("unexpected datagram echo: %+v", dgF)
	}

	// Uni stream echo (client sends streamId=0, mock echoes on server uni streamId=1)
	sendFrame(protocol.Frame{Type: protocol.FrameStreamOpen, StreamID: 0, Payload: []byte{protocol.StreamKindUni}})
	sendFrame(protocol.Frame{Type: protocol.FrameStreamData, StreamID: 0, Payload: []byte("ws-uni-payload")})
	sendFrame(protocol.Frame{Type: protocol.FrameStreamFin, StreamID: 0})

	var srvStreamID uint32
	var uniBuf bytes.Buffer
	for {
		f := readFrame()
		if f.Type == protocol.FrameStreamOpen {
			srvStreamID = f.StreamID
			continue
		}
		if f.Type == protocol.FrameStreamData && f.StreamID == srvStreamID {
			uniBuf.Write(f.Payload)
			continue
		}
		if f.Type == protocol.FrameStreamFin && f.StreamID == srvStreamID {
			break
		}
	}
	if uniBuf.String() != "ws-uni-payload" {
		t.Fatalf("uni stream echo mismatch: %q", uniBuf.String())
	}

	// Bidi stream echo (client sends streamId=2)
	sendFrame(protocol.Frame{Type: protocol.FrameStreamOpen, StreamID: 2, Payload: []byte{protocol.StreamKindBidi}})
	sendFrame(protocol.Frame{Type: protocol.FrameStreamData, StreamID: 2, Payload: []byte("ws-bidi-payload")})
	sendFrame(protocol.Frame{Type: protocol.FrameStreamFin, StreamID: 2})

	var bidiBuf bytes.Buffer
	for {
		f := readFrame()
		if f.Type == protocol.FrameStreamData && f.StreamID == 2 {
			bidiBuf.Write(f.Payload)
			continue
		}
		if f.Type == protocol.FrameStreamFin && f.StreamID == 2 {
			break
		}
	}
	if bidiBuf.String() != "ws-bidi-payload" {
		t.Fatalf("bidi stream echo mismatch: %q", bidiBuf.String())
	}

	// Close with Roblox RBX1 reason
	sendFrame(protocol.Frame{Type: protocol.FrameClose, Payload: protocol.EncodeClosePayload(279, "RBX1:00000117")})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _, _ := mockWT.CloseCapsule(); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	gotCap, code, reason := mockWT.CloseCapsule()
	if !gotCap || code != 279 || reason != "RBX1:00000117" {
		t.Fatalf("expected close capsule (true, 279, RBX1:00000117), got (%v, %d, %q)", gotCap, code, reason)
	}
}

func TestPureHTTPSFallbackEndToEnd(t *testing.T) {
	const secret = "http-secret-456"
	ts, mockWT := newTestServer(t, secret)

	openBody, _ := json.Marshal(protocol.OpenRequest{
		URL:                     fmt.Sprintf("https://mock.qdmux.roblox.com:%d/wt", mockWT.Port),
		Origin:                  "https://play.roblox.com",
		Token:                   secret,
		ServerCertificateHashes: []string{mockWT.CertHashB64},
	})

	// Test CORS simple text/plain request (no preflight needed in browser)
	openResp, err := http.Post(ts.URL+"/v1/wt/http/open", "text/plain", bytes.NewReader(openBody))
	if err != nil {
		t.Fatalf("POST /open: %v", err)
	}
	defer openResp.Body.Close()
	if openResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(openResp.Body)
		t.Fatalf("POST /open status %d: %s", openResp.StatusCode, string(b))
	}
	var openRes protocol.OpenResponse
	if err := json.NewDecoder(openResp.Body).Decode(&openRes); err != nil {
		t.Fatalf("decode openRes: %v", err)
	}
	if openRes.SessionID == "" || openRes.MaxDatagramSize <= 0 {
		t.Fatalf("unexpected openRes: %+v", openRes)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Start GET /down stream
	downReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/wt/http/down?sid="+openRes.SessionID+"&token="+secret, nil)
	downResp, err := http.DefaultClient.Do(downReq)
	if err != nil {
		t.Fatalf("GET /down: %v", err)
	}
	defer downResp.Body.Close()
	if downResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /down status %d", downResp.StatusCode)
	}

	// Send batched frames over POST /up using text/plain
	var upBuf bytes.Buffer
	for _, f := range []protocol.Frame{
		{Type: protocol.FramePing, Payload: []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{Type: protocol.FrameDatagram, Payload: []byte("http-dgram")},
		{Type: protocol.FrameStreamOpen, StreamID: 0, Payload: []byte{protocol.StreamKindUni}},
		{Type: protocol.FrameStreamData, StreamID: 0, Payload: []byte("http-uni")},
		{Type: protocol.FrameStreamFin, StreamID: 0},
	} {
		b, _ := f.EncodeLengthPrefixed()
		upBuf.Write(b)
	}
	upResp, err := http.Post(ts.URL+"/v1/wt/http/up?sid="+openRes.SessionID+"&token="+secret, "text/plain", &upBuf)
	if err != nil {
		t.Fatalf("POST /up: %v", err)
	}
	upResp.Body.Close()
	if upResp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /up status %d", upResp.StatusCode)
	}

	// Verify Pong, Datagram, and echoed Uni stream arrive on /down
	var gotPong, gotDgram bool
	var uniEcho bytes.Buffer
	var uniID uint32
	for !(gotPong && gotDgram && uniEcho.String() == "http-uni") {
		f, rerr := protocol.ReadLengthPrefixed(downResp.Body)
		if rerr != nil {
			t.Fatalf("ReadLengthPrefixed(/down): %v", rerr)
		}
		switch f.Type {
		case protocol.FramePong:
			gotPong = true
		case protocol.FrameDatagram:
			if string(f.Payload) == "http-dgram" {
				gotDgram = true
			}
		case protocol.FrameStreamOpen:
			uniID = f.StreamID
		case protocol.FrameStreamData:
			if f.StreamID == uniID {
				uniEcho.Write(f.Payload)
			}
		}
	}

	// Close with RBX1 reason via POST /close
	closeBody, _ := json.Marshal(map[string]any{"closeCode": 256, "reason": "RBX1:deadbeef"})
	clResp, err := http.Post(ts.URL+"/v1/wt/http/close?sid="+openRes.SessionID+"&token="+secret, "text/plain", bytes.NewReader(closeBody))
	if err != nil {
		t.Fatalf("POST /close: %v", err)
	}
	clResp.Body.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _, _ := mockWT.CloseCapsule(); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	gotCap, code, reason := mockWT.CloseCapsule()
	if !gotCap || code != 256 || reason != "RBX1:deadbeef" {
		t.Fatalf("expected close capsule (true, 256, RBX1:deadbeef), got (%v, %d, %q)", gotCap, code, reason)
	}
}

func TestWebSocketRelay_NoDeadlockOrStarvationUnderBurst(t *testing.T) {
	const secret = "burst-secret-789"
	ts, mockWT := newTestServer(t, secret)

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/wt"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	conn.SetReadLimit(protocol.MaxFramePayload + protocol.HeaderSize)
	defer conn.CloseNow()

	sendFrame := func(f protocol.Frame) {
		b, eerr := f.EncodeRaw()
		if eerr != nil {
			t.Fatalf("EncodeRaw: %v", eerr)
		}
		if werr := conn.Write(ctx, websocket.MessageBinary, b); werr != nil {
			t.Fatalf("conn.Write: %v", werr)
		}
	}
	readFrame := func() protocol.Frame {
		_, b, rerr := conn.Read(ctx)
		if rerr != nil {
			t.Fatalf("conn.Read: %v", rerr)
		}
		f, derr := protocol.DecodeRaw(b)
		if derr != nil {
			t.Fatalf("DecodeRaw: %v", derr)
		}
		return f
	}

	openFrame, _ := protocol.JSONFrame(protocol.FrameOpen, 0, protocol.OpenRequest{
		URL:                     fmt.Sprintf("https://mock.qdmux.roblox.com:%d/wt", mockWT.Port),
		Origin:                  "https://play.roblox.com",
		Token:                   secret,
		ServerCertificateHashes: []string{mockWT.CertHashB64},
	})
	sendFrame(openFrame)
	if okF := readFrame(); okF.Type != protocol.FrameOpenOK {
		t.Fatalf("expected FrameOpenOK, got 0x%02x: %s", okF.Type, string(okF.Payload))
	}

	type readSummary struct {
		pongs      int
		dgrams     int
		bidiBytes  int
		bidiClosed bool
		err        error
	}
	doneCh := make(chan readSummary, 1)
	chunk16K := bytes.Repeat([]byte("R"), 16*1024)
	wantBidiBytes := 100 * len(chunk16K)

	go func() {
		var sum readSummary
		for !(sum.pongs >= 5 && sum.dgrams >= 1 && sum.bidiClosed && sum.bidiBytes == wantBidiBytes) {
			_, b, rerr := conn.Read(ctx)
			if rerr != nil {
				sum.err = rerr
				doneCh <- sum
				return
			}
			f, derr := protocol.DecodeRaw(b)
			if derr != nil {
				sum.err = derr
				doneCh <- sum
				return
			}
			switch f.Type {
			case protocol.FramePong:
				sum.pongs++
			case protocol.FrameDatagram:
				sum.dgrams++
			case protocol.FrameStreamData:
				if f.StreamID == 2 {
					sum.bidiBytes += len(f.Payload)
				}
			case protocol.FrameStreamFin, protocol.FrameStreamReset:
				if f.StreamID == 2 {
					sum.bidiClosed = true
				}
			}
		}
		doneCh <- sum
	}()

	// Stream 0: reset mid-burst while still sending trailing StreamData frames
	// (would deadlock HandleClientFrame if outbound queue blocked on closed/slow stream).
	sendFrame(protocol.Frame{Type: protocol.FrameStreamOpen, StreamID: 0, Payload: []byte{protocol.StreamKindUni}})
	for i := 0; i < 10; i++ {
		sendFrame(protocol.Frame{Type: protocol.FrameStreamData, StreamID: 0, Payload: chunk16K})
	}
	sendFrame(protocol.Frame{Type: protocol.FrameStreamReset, StreamID: 0, Payload: protocol.EncodeUint32(1)})
	for i := 0; i < 40; i++ {
		sendFrame(protocol.Frame{Type: protocol.FrameStreamData, StreamID: 0, Payload: chunk16K})
	}

	// Stream 2: burst 100 x 16 KiB bidi echo frames interleaved with Pings & Datagrams.
	sendFrame(protocol.Frame{Type: protocol.FrameStreamOpen, StreamID: 2, Payload: []byte{protocol.StreamKindBidi}})
	for i := 0; i < 100; i++ {
		sendFrame(protocol.Frame{Type: protocol.FrameStreamData, StreamID: 2, Payload: chunk16K})
		if i%20 == 0 {
			sendFrame(protocol.Frame{Type: protocol.FramePing, Payload: []byte{0, 0, 0, 0, 0, 0, 0, byte(i)}})
		}
		if i%5 == 0 {
			sendFrame(protocol.Frame{Type: protocol.FrameDatagram, Payload: []byte(fmt.Sprintf("dg-%d", i))})
		}
	}
	sendFrame(protocol.Frame{Type: protocol.FrameStreamFin, StreamID: 2})

	select {
	case sum := <-doneCh:
		if sum.err != nil {
			t.Fatalf("reader failed: %v (partial=%+v)", sum.err, sum)
		}
		if sum.pongs < 5 || sum.dgrams < 1 || !sum.bidiClosed || sum.bidiBytes != wantBidiBytes {
			t.Fatalf("incomplete burst result: %+v", sum)
		}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for burst completion: %v", ctx.Err())
	}
}
