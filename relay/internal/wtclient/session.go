package wtclient

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"
)

const (
	webTransportFrameType     uint64 = 0x41
	webTransportUniStreamType uint64 = 0x54

	capsuleCloseSession http3.CapsuleType = 0x2843

	settingsEnableWebtransport   uint64 = 0x2b603742 // draft-02
	settingsH3DatagramDraft04    uint64 = 0xffd277   // Chromium sends this
	settingsEnableConnect        uint64 = 0x08       // Extended CONNECT
	settingsWTEnabledDraft15     uint64 = 0x2c7cf000 // draft-15+
	settingsWTMaxSessionsDraft07 uint64 = 0xc671706a // draft-07+

	wtDraftOfferHeaderKey = "Sec-Webtransport-Http3-Draft02"
	wtDraftRespHeaderKey  = "Sec-Webtransport-Http3-Draft"

	maxCloseReasonBytes = 1024
	defaultMaxDatagram  = 1140
)

// ConnectError mirrors browser WebTransportError metadata across the relay.
type ConnectError struct {
	Name            string  `json:"name"`
	Message         string  `json:"message"`
	Source          string  `json:"source"`
	StreamErrorCode *uint32 `json:"streamErrorCode,omitempty"`
}

func (e *ConnectError) Error() string {
	return fmt.Sprintf("%s (%s): %s", e.Name, e.Source, e.Message)
}

// CloseInfo captures the WebTransport close code and UTF-8 reason (e.g. RBX1:...).
type CloseInfo struct {
	CloseCode uint32
	Reason    string
	Err       error
}

// UniStream wraps an incoming or outgoing WebTransport unidirectional stream.
type UniStream struct {
	qstr *quic.ReceiveStream
	wstr *quic.SendStream
}

// BidiStream wraps a WebTransport bidirectional stream.
type BidiStream struct {
	*quic.Stream
}

// Session represents a single active WebTransport-over-HTTP/3 session.
type Session struct {
	ctx        context.Context
	cancel     context.CancelCauseFunc
	qconn      *quic.Conn
	rawConn    *http3.RawClientConn
	reqStr     *http3.RequestStream
	sessID     uint64
	respHeader http.Header

	incomingUni  chan *quic.ReceiveStream
	incomingBidi chan *quic.Stream

	closeOnce sync.Once
	closedCh  chan struct{}
	closeMu   sync.Mutex
	closeInfo CloseInfo

	closedLocal atomic.Bool
}

func newSession(
	parentCtx context.Context,
	qconn *quic.Conn,
	rawConn *http3.RawClientConn,
	reqStr *http3.RequestStream,
	sessID uint64,
	respHeader http.Header,
	incomingUni chan *quic.ReceiveStream,
	incomingBidi chan *quic.Stream,
) *Session {
	ctx, cancel := context.WithCancelCause(parentCtx)
	s := &Session{
		ctx:          ctx,
		cancel:       cancel,
		qconn:        qconn,
		rawConn:      rawConn,
		reqStr:       reqStr,
		sessID:       sessID,
		respHeader:   respHeader,
		incomingUni:  incomingUni,
		incomingBidi: incomingBidi,
		closedCh:     make(chan struct{}),
	}
	go s.watchConnectStream()
	go s.watchConnContext()
	return s
}

func (s *Session) Context() context.Context {
	return s.ctx
}

func (s *Session) ResponseHeader() http.Header {
	return s.respHeader
}

// MaxDatagramSize returns a conservative QUIC datagram payload ceiling for the session.
func (s *Session) MaxDatagramSize() int {
	return defaultMaxDatagram
}

// SendDatagram sends an unreliable HTTP/3 datagram scoped to this WebTransport session.
func (s *Session) SendDatagram(data []byte) error {
	return s.reqStr.SendDatagram(data)
}

// ReceiveDatagram waits for the next unreliable HTTP/3 datagram on this session.
func (s *Session) ReceiveDatagram(ctx context.Context) ([]byte, error) {
	return s.reqStr.ReceiveDatagram(ctx)
}

// OpenUniStream opens an outgoing unidirectional WebTransport stream and writes its header.
func (s *Session) OpenUniStream(ctx context.Context) (*quic.SendStream, error) {
	str, err := s.qconn.OpenUniStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, 0, 16)
	hdr = quicvarint.Append(hdr, webTransportUniStreamType)
	hdr = quicvarint.Append(hdr, s.sessID)
	if _, err := str.Write(hdr); err != nil {
		str.CancelWrite(0)
		return nil, err
	}
	return str, nil
}

// OpenBidiStream opens an outgoing bidirectional WebTransport stream and writes its header.
func (s *Session) OpenBidiStream(ctx context.Context) (*quic.Stream, error) {
	str, err := s.qconn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, 0, 16)
	hdr = quicvarint.Append(hdr, webTransportFrameType)
	hdr = quicvarint.Append(hdr, s.sessID)
	if _, err := str.Write(hdr); err != nil {
		str.CancelWrite(0)
		str.CancelRead(0)
		return nil, err
	}
	return str, nil
}

func (s *Session) closedErr() error {
	if err := s.ClosedInfo().Err; err != nil {
		return err
	}
	return context.Canceled
}

// AcceptUniStream waits for the next server-initiated unidirectional stream.
func (s *Session) AcceptUniStream(ctx context.Context) (*quic.ReceiveStream, error) {
	select {
	case str, ok := <-s.incomingUni:
		if !ok || str == nil {
			return nil, s.closedErr()
		}
		return str, nil
	case <-s.closedCh:
		return nil, s.closedErr()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// AcceptBidiStream waits for the next server-initiated bidirectional stream.
func (s *Session) AcceptBidiStream(ctx context.Context) (*quic.Stream, error) {
	select {
	case str, ok := <-s.incomingBidi:
		if !ok || str == nil {
			return nil, s.closedErr()
		}
		return str, nil
	case <-s.closedCh:
		return nil, s.closedErr()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// CloseWithError sends CLOSE_WEBTRANSPORT_SESSION on the CONNECT stream and closes the connection.
func (s *Session) CloseWithError(code uint32, reason string) error {
	s.closedLocal.Store(true)

	rb := []byte(reason)
	if len(rb) > maxCloseReasonBytes {
		rb = rb[:maxCloseReasonBytes]
	}
	payload := make([]byte, 4+len(rb))
	binary.BigEndian.PutUint32(payload[0:4], code)
	copy(payload[4:], rb)

	var buf bytes.Buffer
	_ = http3.WriteCapsule(&buf, capsuleCloseSession, payload)

	_ = s.reqStr.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	_, _ = s.reqStr.Write(buf.Bytes())
	_ = s.reqStr.Close()

	// Give QUIC a brief window to deliver the CLOSE_WEBTRANSPORT_SESSION capsule
	// before sending CONNECTION_CLOSE.
	select {
	case <-s.qconn.Context().Done():
	case <-time.After(100 * time.Millisecond):
	}

	s.finishClose(CloseInfo{
		CloseCode: code,
		Reason:    string(rb),
	})
	return s.qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
}

// WaitClosed blocks until the session terminates and returns its close info.
func (s *Session) WaitClosed(ctx context.Context) (CloseInfo, error) {
	select {
	case <-s.closedCh:
		return s.ClosedInfo(), nil
	case <-ctx.Done():
		return CloseInfo{}, ctx.Err()
	}
}

// ClosedInfo returns the terminal CloseInfo once closed.
func (s *Session) ClosedInfo() CloseInfo {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	info := s.closeInfo
	if info.Err == nil && len(s.closedCh) == 0 {
		// keep nil when clean close
	}
	return info
}

func (s *Session) finishClose(info CloseInfo) {
	s.closeOnce.Do(func() {
		s.closeMu.Lock()
		s.closeInfo = info
		s.closeMu.Unlock()
		cause := info.Err
		if cause == nil {
			cause = context.Canceled
		}
		s.cancel(cause)
		close(s.closedCh)
	})
}

func (s *Session) watchConnContext() {
	<-s.qconn.Context().Done()
	err := context.Cause(s.qconn.Context())
	var appErr *quic.ApplicationError
	if errors.As(err, &appErr) && appErr.ErrorCode == quic.ApplicationErrorCode(http3.ErrCodeNoError) {
		s.finishClose(CloseInfo{CloseCode: 0, Reason: ""})
		return
	}
	if s.closedLocal.Load() {
		s.finishClose(CloseInfo{CloseCode: 0, Reason: ""})
		return
	}
	s.finishClose(CloseInfo{Err: err})
}

func (s *Session) watchConnectStream() {
	r := quicvarint.NewReader(s.reqStr)
	for {
		ct, cr, err := http3.ParseCapsule(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				s.finishClose(CloseInfo{CloseCode: 0, Reason: ""})
				_ = s.qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
				return
			}
			// Connection shutdown or reset; watchConnContext also handles errors.
			if s.closedLocal.Load() {
				s.finishClose(CloseInfo{CloseCode: 0, Reason: ""})
				return
			}
			s.finishClose(CloseInfo{Err: err})
			_ = s.qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
			return
		}
		val, readErr := io.ReadAll(io.LimitReader(cr, 4096))
		if readErr != nil {
			continue
		}
		if ct == capsuleCloseSession {
			var code uint32
			var reason string
			if len(val) >= 4 {
				code = binary.BigEndian.Uint32(val[0:4])
				reason = string(val[4:])
			}
			s.finishClose(CloseInfo{
				CloseCode: code,
				Reason:    reason,
			})
			_ = s.qconn.CloseWithError(quic.ApplicationErrorCode(http3.ErrCodeNoError), "")
			return
		}
	}
}
