package wtclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtmock"
)

func TestDial_CertPinningDatagramsStreamsAndCapsules(t *testing.T) {
	srv, err := wtmock.Start()
	if err != nil {
		t.Fatalf("wtmock.Start: %v", err)
	}
	defer srv.Close()

	rawURL := fmt.Sprintf(
		"https://mock.qdmux.roblox.com:%d/wt?X%%2DRbx%%2DCapabilities=102dc9c750f0188c&X-Rbx-Close-Reason=utf8-v1",
		srv.Port,
	)
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}

	// 1. Mismatched cert hash MUST fail.
	badSum := sha256.Sum256([]byte("wrong-cert"))
	badHash := base64.StdEncoding.EncodeToString(badSum[:])
	ctxBad, cancelBad := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelBad()
	if _, err := Dial(ctxBad, DialOptions{
		TargetURL:               u,
		DialAddr:                srv.Addr,
		ServerCertificateHashes: []string{badHash},
	}); err == nil {
		t.Fatalf("expected Dial with mismatched cert hash to fail")
	}

	// 2. Matching cert hash MUST succeed and preserve exact RawQuery + Origin.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Dial(ctx, DialOptions{
		TargetURL:               u,
		DialAddr:                srv.Addr,
		Origin:                  "https://play.roblox.com",
		ServerCertificateHashes: []string{srv.CertHashB64},
	})
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer sess.CloseWithError(0, "")

	rawQuery, origin := srv.LastRequestMeta()
	if rawQuery != "X%2DRbx%2DCapabilities=102dc9c750f0188c&X-Rbx-Close-Reason=utf8-v1" {
		t.Fatalf("RawQuery mismatch: %q", rawQuery)
	}
	if origin != "https://play.roblox.com" {
		t.Fatalf("Origin mismatch: %q", origin)
	}

	// 3. Datagram echo.
	dPayload := []byte("rbx-datagram-ping")
	if err := sess.SendDatagram(dPayload); err != nil {
		t.Fatalf("SendDatagram: %v", err)
	}
	dEcho, err := sess.ReceiveDatagram(ctx)
	if err != nil {
		t.Fatalf("ReceiveDatagram: %v", err)
	}
	if !bytes.Equal(dEcho, dPayload) {
		t.Fatalf("datagram mismatch: got %q want %q", dEcho, dPayload)
	}

	// 4. Unidirectional stream client->server and server->client echo.
	uniOut, err := sess.OpenUniStream(ctx)
	if err != nil {
		t.Fatalf("OpenUniStream: %v", err)
	}
	uniMsg := []byte("hello-uni-stream")
	if _, err := uniOut.Write(uniMsg); err != nil {
		t.Fatalf("uniOut.Write: %v", err)
	}
	_ = uniOut.Close()

	uniIn, err := sess.AcceptUniStream(ctx)
	if err != nil {
		t.Fatalf("AcceptUniStream: %v", err)
	}
	uniGot, err := io.ReadAll(uniIn)
	if err != nil {
		t.Fatalf("uniIn.ReadAll: %v", err)
	}
	if !bytes.Equal(uniGot, uniMsg) {
		t.Fatalf("uni echo mismatch: got %q want %q", uniGot, uniMsg)
	}

	// 5. Bidirectional stream echo.
	bidi, err := sess.OpenBidiStream(ctx)
	if err != nil {
		t.Fatalf("OpenBidiStream: %v", err)
	}
	bidiMsg := []byte("hello-bidi-stream")
	if _, err := bidi.Write(bidiMsg); err != nil {
		t.Fatalf("bidi.Write: %v", err)
	}
	_ = bidi.Close()
	bidiGot, err := io.ReadAll(bidi)
	if err != nil {
		t.Fatalf("bidi.ReadAll: %v", err)
	}
	if !bytes.Equal(bidiGot, bidiMsg) {
		t.Fatalf("bidi echo mismatch: got %q want %q", bidiGot, bidiMsg)
	}

	// 6. Client close with Roblox RBX1 reason capsule propagates to server.
	if err := sess.CloseWithError(279, "RBX1:00000117"); err != nil && !strings.Contains(err.Error(), "Application error") {
		t.Logf("CloseWithError returned: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _, _ := srv.CloseCapsule(); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	received, code, reason := srv.CloseCapsule()
	if !received || code != 279 || reason != "RBX1:00000117" {
		t.Fatalf("server did not observe close capsule: got=(%v, %d, %q)", received, code, reason)
	}
}

func TestDial_ServerCloseCapsulePropagatesToClient(t *testing.T) {
	srv, err := wtmock.Start()
	if err != nil {
		t.Fatalf("wtmock.Start: %v", err)
	}
	defer srv.Close()

	u, _ := url.Parse(fmt.Sprintf("https://mock.qdmux.roblox.com:%d/wt", srv.Port))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sess, err := Dial(ctx, DialOptions{
		TargetURL:               u,
		DialAddr:                srv.Addr,
		ServerCertificateHashes: []string{srv.CertHashB64},
	})
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer sess.CloseWithError(0, "")

	uni, err := sess.OpenUniStream(ctx)
	if err != nil {
		t.Fatalf("OpenUniStream: %v", err)
	}
	_, _ = uni.Write([]byte("PUSH_CLOSE:279:RBX1:00000117"))
	_ = uni.Close()

	info, err := sess.WaitClosed(ctx)
	if err != nil {
		t.Fatalf("WaitClosed: %v", err)
	}
	if info.CloseCode != 279 || info.Reason != "RBX1:00000117" {
		t.Fatalf("unexpected close info: %+v", info)
	}
}
