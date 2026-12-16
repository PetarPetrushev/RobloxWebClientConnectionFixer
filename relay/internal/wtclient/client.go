package wtclient

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"
)

// DialOptions configures an outbound Chromium-compatible WebTransport-over-HTTP/3 draft-02 dial.
type DialOptions struct {
	TargetURL               *url.URL
	DialAddr                string // Validated IP:port from SSRF guard
	Origin                  string
	ServerCertificateHashes []string
	AllowPooling            bool
	RequireUnreliable       bool
	SkipUpstreamCertVerify  bool
	IdleTimeout             time.Duration
}

// Dial connects to an upstream WebTransport-over-HTTP/3 server using Chromium's draft-02 handshake.
func Dial(ctx context.Context, opts DialOptions) (*Session, error) {
	if opts.TargetURL == nil {
		return nil, &ConnectError{Name: "TypeError", Message: "missing TargetURL", Source: "session"}
	}
	dialTarget := opts.DialAddr
	if dialTarget == "" {
		dialTarget = opts.TargetURL.Host
	}

	hashes, err := decodeCertHashes(opts.ServerCertificateHashes)
	if err != nil {
		return nil, &ConnectError{Name: "TypeError", Message: err.Error(), Source: "session"}
	}

	tlsCfg := &tls.Config{
		ServerName: opts.TargetURL.Hostname(),
		NextProtos: []string{http3.NextProtoH3},
		MinVersion: tls.VersionTLS13,
	}
	if len(hashes) > 0 {
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			if len(rawCerts) == 0 {
				return errors.New("server presented no TLS certificates")
			}
			sum := sha256.Sum256(rawCerts[0])
			for _, h := range hashes {
				if subtle.ConstantTimeCompare(sum[:], h) == 1 {
					return nil
				}
			}
			return errors.New("server certificate SHA-256 fingerprint does not match serverCertificateHashes")
		}
	} else if opts.SkipUpstreamCertVerify {
		tlsCfg.InsecureSkipVerify = true
	}

	idleTimeout := opts.IdleTimeout
	if idleTimeout < 30*time.Second {
		idleTimeout = 60 * time.Second
	}
	quicCfg := &quic.Config{
		EnableDatagrams:                  true,
		EnableStreamResetPartialDelivery: true,
		HandshakeIdleTimeout:             10 * time.Second,
		MaxIdleTimeout:                   idleTimeout,
		KeepAlivePeriod:                  15 * time.Second,
		MaxIncomingStreams:               256,
		MaxIncomingUniStreams:            256,
	}

	qconn, err := quic.DialAddr(ctx, dialTarget, tlsCfg, quicCfg)
	if err != nil {
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("Opening handshake failed: %v", err),
			Source:  "session",
		}
	}

	// Do NOT include 0x33 (SETTINGS_H3_DATAGRAM) here because EnableDatagrams: true emits it automatically.
	tr := &http3.Transport{
		EnableDatagrams:    true,
		DisableCompression: true,
		AdditionalSettings: map[uint64]uint64{
			settingsEnableWebtransport: 1,
			settingsH3DatagramDraft04:  1,
		},
	}

	rawConn := tr.NewRawClientConn(qconn)

	// Start stream dispatchers BEFORE waiting on ReceivedSettings so the server's
	// HTTP/3 control stream (containing SETTINGS) is processed by rawConn.HandleUnidirectionalStream.
	var sessID atomic.Uint64
	sessReady := make(chan struct{})
	incomingUni := make(chan *quic.ReceiveStream, 64)
	incomingBidi := make(chan *quic.Stream, 64)
	startStreamDispatchers(qconn, rawConn, &sessID, sessReady, incomingUni, incomingBidi)

	// Wait for the server's HTTP/3 SETTINGS before opening the WebTransport session.
	select {
	case <-rawConn.ReceivedSettings():
	case <-qconn.Context().Done():
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("Opening handshake failed before HTTP/3 SETTINGS: %v", context.Cause(qconn.Context())),
			Source:  "session",
		}
	case <-ctx.Done():
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("Opening handshake timed out waiting for HTTP/3 SETTINGS: %v", ctx.Err()),
			Source:  "session",
		}
	}

	settings := rawConn.Settings()
	if !settings.EnableExtendedConnect {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeSettingsError), "Extended CONNECT required")
		return nil, &ConnectError{Name: "WebTransportError", Message: "server did not enable Extended CONNECT", Source: "session"}
	}
	if !settings.EnableDatagrams {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeSettingsError), "HTTP/3 datagrams required")
		return nil, &ConnectError{Name: "WebTransportError", Message: "server did not enable HTTP/3 datagrams", Source: "session"}
	}
	if !serverSupportsWebTransport(settings) {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeSettingsError), "WebTransport not enabled")
		return nil, &ConnectError{Name: "WebTransportError", Message: "server did not advertise WebTransport support", Source: "session"}
	}

	reqStr, err := rawConn.OpenRequestStream(ctx)
	if err != nil {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeInternalError), "")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("failed to open HTTP/3 CONNECT stream: %v", err),
			Source:  "session",
		}
	}
	id := uint64(reqStr.StreamID())
	sessID.Store(id)
	close(sessReady)

	origin := strings.TrimSpace(opts.Origin)
	if origin == "" {
		origin = "https://play.roblox.com"
	}
	reqHdr := http.Header{}
	reqHdr.Set(wtDraftOfferHeaderKey, "1")
	reqHdr.Set("Origin", origin)

	// Shallow copy URL to preserve RawQuery verbatim (e.g. X%2DRbx%2DCapabilities).
	urlCopy := *opts.TargetURL
	req := (&http.Request{
		Method: http.MethodConnect,
		Proto:  "webtransport",
		Host:   opts.TargetURL.Host,
		URL:    &urlCopy,
		Header: reqHdr,
	}).WithContext(context.Background())

	if err := reqStr.SendRequestHeader(req); err != nil {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeInternalError), "")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("failed to send CONNECT request: %v", err),
			Source:  "session",
		}
	}

	type rspResult struct {
		rsp *http.Response
		err error
	}
	rspCh := make(chan rspResult, 1)
	go func() {
		rsp, rerr := reqStr.ReadResponse()
		rspCh <- rspResult{rsp: rsp, err: rerr}
	}()

	var rsp *http.Response
	select {
	case res := <-rspCh:
		if res.err != nil {
			_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeInternalError), "")
			return nil, &ConnectError{
				Name:    "WebTransportError",
				Message: fmt.Sprintf("Opening handshake failed: %v", res.err),
				Source:  "session",
			}
		}
		rsp = res.rsp
	case <-ctx.Done():
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeRequestRejected), "handshake timeout")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("Opening handshake timed out: %v", ctx.Err()),
			Source:  "session",
		}
	}

	if rsp.StatusCode < 200 || rsp.StatusCode >= 300 {
		_ = qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
		return nil, &ConnectError{
			Name:    "WebTransportError",
			Message: fmt.Sprintf("Opening handshake rejected with HTTP %d", rsp.StatusCode),
			Source:  "session",
		}
	}

	return newSession(context.Background(), qconn, rawConn, reqStr, id, rsp.Header, incomingUni, incomingBidi), nil
}

func startStreamDispatchers(
	qconn *quic.Conn,
	rawConn *http3.RawClientConn,
	sessID *atomic.Uint64,
	sessReady <-chan struct{},
	incomingUni chan<- *quic.ReceiveStream,
	incomingBidi chan<- *quic.Stream,
) {
	var uniMu sync.Mutex
	uniClosed := false
	closeUni := func() {
		uniMu.Lock()
		defer uniMu.Unlock()
		if !uniClosed {
			uniClosed = true
			close(incomingUni)
		}
	}

	var bidiMu sync.Mutex
	bidiClosed := false
	closeBidi := func() {
		bidiMu.Lock()
		defer bidiMu.Unlock()
		if !bidiClosed {
			bidiClosed = true
			close(incomingBidi)
		}
	}

	go func() {
		defer closeUni()
		for {
			str, err := qconn.AcceptUniStream(context.Background())
			if err != nil {
				return
			}
			go func(s *quic.ReceiveStream) {
				typ, perr := quicvarint.Peek(s)
				if perr != nil {
					return
				}
				if typ != webTransportUniStreamType {
					rawConn.HandleUnidirectionalStream(s)
					return
				}
				r := quicvarint.NewReader(s)
				if _, rerr := quicvarint.Read(r); rerr != nil {
					return
				}
				id, rerr := quicvarint.Read(r)
				if rerr != nil {
					s.CancelRead(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					return
				}
				select {
				case <-sessReady:
				case <-qconn.Context().Done():
					s.CancelRead(0)
					return
				}
				if id != sessID.Load() {
					s.CancelRead(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					return
				}
				select {
				case incomingUni <- s:
				case <-qconn.Context().Done():
					s.CancelRead(0)
				}
			}(str)
		}
	}()

	go func() {
		defer closeBidi()
		for {
			str, err := qconn.AcceptStream(context.Background())
			if err != nil {
				return
			}
			go func(s *quic.Stream) {
				typ, perr := quicvarint.Peek(s)
				if perr != nil {
					return
				}
				if typ != webTransportFrameType {
					rawConn.HandleBidirectionalStream(s)
					return
				}
				r := quicvarint.NewReader(s)
				if _, rerr := quicvarint.Read(r); rerr != nil {
					return
				}
				id, rerr := quicvarint.Read(r)
				if rerr != nil {
					s.CancelRead(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					s.CancelWrite(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					return
				}
				select {
				case <-sessReady:
				case <-qconn.Context().Done():
					s.CancelRead(0)
					s.CancelWrite(0)
					return
				}
				if id != sessID.Load() {
					s.CancelRead(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					s.CancelWrite(quic.StreamErrorCode(http3.ErrCodeGeneralProtocolError))
					return
				}
				select {
				case incomingBidi <- s:
				case <-qconn.Context().Done():
					s.CancelRead(0)
					s.CancelWrite(0)
				}
			}(str)
		}
	}()
}

func serverSupportsWebTransport(s *http3.Settings) bool {
	if s == nil || s.Other == nil {
		return false
	}
	if s.Other[settingsEnableWebtransport] == 1 {
		return true
	}
	if s.Other[settingsWTMaxSessionsDraft07] > 0 {
		return true
	}
	if s.Other[settingsWTEnabledDraft15] > 0 {
		return true
	}
	return false
}

func decodeCertHashes(raw []string) ([][]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([][]byte, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		var b []byte
		var err error
		for _, enc := range []*base64.Encoding{
			base64.StdEncoding,
			base64.RawStdEncoding,
			base64.URLEncoding,
			base64.RawURLEncoding,
		} {
			b, err = enc.DecodeString(s)
			if err == nil {
				break
			}
		}
		if err != nil {
			return nil, fmt.Errorf("invalid base64 serverCertificateHash: %w", err)
		}
		if len(b) != sha256.Size {
			return nil, fmt.Errorf("invalid serverCertificateHash length %d (expected 32)", len(b))
		}
		out = append(out, b)
	}
	return out, nil
}
