package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtclient"
	"github.com/quic-go/quic-go"
)

const (
	outDatagramQueueCap    = 64
	outHighCtrlQueueCap    = 128
	outStreamFrameQueueCap = 256
	maxOutboundStreamBytes = 2 << 20 // 2 MiB per outbound stream before aborting cleanly
)

// SessionBridge multiplexes a single wtclient.Session over RBXWT v1 frames.
type SessionBridge struct {
	sess       *wtclient.Session
	maxStreams int
	sink       func(protocol.Frame) error

	ctx    context.Context
	cancel context.CancelFunc

	dgramOut    chan []byte
	highCtrlOut chan protocol.Frame
	streamOut   chan protocol.Frame
	termCh      chan protocol.Frame
	sinkMu      sync.Mutex

	loggedDgramTooLarge atomic.Bool

	mu         sync.Mutex
	outStreams map[uint32]*outboundStream
	inUni      map[uint32]*quic.ReceiveStream
	inBidi     map[uint32]*quic.Stream
	nextSrvID  atomic.Uint32

	closeOnce sync.Once
	doneCh    chan struct{}
}

type outboundStream struct {
	id   uint32
	bidi bool

	mu          sync.Mutex
	chunks      [][]byte
	queuedBytes int
	fin         bool
	aborted     bool
	abortCode   uint32
	closed      bool
	notify      chan struct{}

	// populated only inside pumpOutboundWrite or before publishing
	sendStr *quic.SendStream
	bidiStr *quic.Stream
}

func (os *outboundStream) signal() {
	select {
	case os.notify <- struct{}{}:
	default:
	}
}

func (os *outboundStream) pushData(payload []byte) (ok bool, overflow bool) {
	os.mu.Lock()
	if os.aborted || os.closed || os.fin {
		os.mu.Unlock()
		return false, false
	}
	if os.queuedBytes+len(payload) > maxOutboundStreamBytes {
		os.aborted = true
		os.abortCode = 0
		for i := range os.chunks {
			os.chunks[i] = nil
		}
		os.chunks = nil
		os.queuedBytes = 0
		os.mu.Unlock()
		os.signal()
		return false, true
	}
	cp := make([]byte, len(payload))
	copy(cp, payload)
	os.chunks = append(os.chunks, cp)
	os.queuedBytes += len(cp)
	os.mu.Unlock()
	os.signal()
	return true, false
}

func (os *outboundStream) markFin() {
	os.mu.Lock()
	if !os.closed && !os.fin {
		os.fin = true
	}
	os.mu.Unlock()
	os.signal()
}

func (os *outboundStream) markAbort(code uint32) {
	os.mu.Lock()
	if !os.closed && !os.aborted {
		os.aborted = true
		os.abortCode = code
		for i := range os.chunks {
			os.chunks[i] = nil
		}
		os.chunks = nil
		os.queuedBytes = 0
	}
	os.mu.Unlock()
	os.signal()
}

func (os *outboundStream) markClosed() {
	os.mu.Lock()
	os.closed = true
	for i := range os.chunks {
		os.chunks[i] = nil
	}
	os.chunks = nil
	os.queuedBytes = 0
	os.mu.Unlock()
}

func (os *outboundStream) isAborted() (bool, uint32) {
	os.mu.Lock()
	defer os.mu.Unlock()
	return os.aborted, os.abortCode
}

func (os *outboundStream) popNext() (data []byte, fin bool, aborted bool, abortCode uint32, hasWork bool) {
	os.mu.Lock()
	defer os.mu.Unlock()
	if os.aborted {
		return nil, false, true, os.abortCode, true
	}
	if len(os.chunks) > 0 {
		data = os.chunks[0]
		os.chunks[0] = nil
		os.chunks = os.chunks[1:]
		if len(os.chunks) == 0 {
			os.chunks = nil
		}
		os.queuedBytes -= len(data)
		return data, false, false, 0, true
	}
	if os.fin {
		return nil, true, false, 0, true
	}
	return nil, false, false, 0, false
}

// NewSessionBridge creates and starts bridging sess to sink.
// The caller must wait on Done() while feeding HandleClientFrame.
func NewSessionBridge(sess *wtclient.Session, maxStreams int, sink func(protocol.Frame) error) *SessionBridge {
	if maxStreams <= 0 {
		maxStreams = 1024
	}
	ctx, cancel := context.WithCancel(sess.Context())
	b := &SessionBridge{
		sess:        sess,
		maxStreams:  maxStreams,
		sink:        sink,
		ctx:         ctx,
		cancel:      cancel,
		dgramOut:    make(chan []byte, outDatagramQueueCap),
		highCtrlOut: make(chan protocol.Frame, outHighCtrlQueueCap),
		streamOut:   make(chan protocol.Frame, outStreamFrameQueueCap),
		termCh:      make(chan protocol.Frame, 1),
		outStreams:  make(map[uint32]*outboundStream),
		inUni:       make(map[uint32]*quic.ReceiveStream),
		inBidi:      make(map[uint32]*quic.Stream),
		doneCh:      make(chan struct{}),
	}
	// Server-initiated stream IDs are odd (1, 3, 5, ...).
	b.nextSrvID.Store(1)
	go b.run()
	return b
}

func (b *SessionBridge) writeSink(f protocol.Frame) error {
	b.sinkMu.Lock()
	defer b.sinkMu.Unlock()
	return b.sink(f)
}

func (b *SessionBridge) Done() <-chan struct{} {
	return b.doneCh
}

func (b *SessionBridge) Close() {
	b.closeOnce.Do(func() {
		b.cancel()
		close(b.doneCh)
	})
}

func (b *SessionBridge) run() {
	defer b.Close()

	var wg sync.WaitGroup
	wg.Add(5)

	// 1. Writer pump: prioritizes high-priority control frames (Pong, StopSending),
	//    fairly interleaves datagrams and reliable stream frames, then drains on close.
	go func() {
		defer wg.Done()
		flushHighAndStream := func() bool {
			for {
				select {
				case f := <-b.highCtrlOut:
					if err := b.writeSink(f); err != nil {
						return false
					}
					continue
				default:
				}
				select {
				case f := <-b.streamOut:
					if err := b.writeSink(f); err != nil {
						return false
					}
					continue
				default:
					return true
				}
			}
		}

		dgramBurst := 0
		for {
			if b.ctx.Err() != nil {
				return
			}

			// Always drain high-priority control frames first.
			select {
			case f := <-b.highCtrlOut:
				if err := b.writeSink(f); err != nil {
					b.cancel()
					return
				}
				continue
			default:
			}

			// Fairly interleave datagrams and reliable stream frames (2:1 bias to datagrams).
			if dgramBurst < 2 {
				select {
				case d := <-b.dgramOut:
					dgramBurst++
					if err := b.writeSink(protocol.Frame{Type: protocol.FrameDatagram, StreamID: 0, Payload: d}); err != nil {
						b.cancel()
						return
					}
					continue
				default:
				}
				select {
				case f := <-b.streamOut:
					dgramBurst = 0
					if err := b.writeSink(f); err != nil {
						b.cancel()
						return
					}
					continue
				default:
				}
			} else {
				select {
				case f := <-b.streamOut:
					dgramBurst = 0
					if err := b.writeSink(f); err != nil {
						b.cancel()
						return
					}
					continue
				default:
				}
				dgramBurst = 0
				select {
				case d := <-b.dgramOut:
					dgramBurst = 1
					if err := b.writeSink(protocol.Frame{Type: protocol.FrameDatagram, StreamID: 0, Payload: d}); err != nil {
						b.cancel()
						return
					}
					continue
				default:
				}
			}

			select {
			case <-b.ctx.Done():
				return
			case f := <-b.highCtrlOut:
				if err := b.writeSink(f); err != nil {
					b.cancel()
					return
				}
			case d := <-b.dgramOut:
				dgramBurst++
				if err := b.writeSink(protocol.Frame{Type: protocol.FrameDatagram, StreamID: 0, Payload: d}); err != nil {
					b.cancel()
					return
				}
			case f := <-b.streamOut:
				dgramBurst = 0
				if err := b.writeSink(f); err != nil {
					b.cancel()
					return
				}
			case tf := <-b.termCh:
				if flushHighAndStream() {
					_ = b.writeSink(tf)
				}
				b.cancel()
				return
			}
		}
	}()

	// 2. Upstream datagram receiver -> bounded drop-oldest-on-congestion queue.
	go func() {
		defer wg.Done()
		for {
			d, err := b.sess.ReceiveDatagram(b.ctx)
			if err != nil {
				return
			}
			select {
			case b.dgramOut <- d:
			default:
				// Drop oldest packet when congested to avoid TCP lag buildup.
				select {
				case <-b.dgramOut:
				default:
				}
				select {
				case b.dgramOut <- d:
				default:
				}
			}
		}
	}()

	// 3. Upstream incoming unidirectional streams.
	go func() {
		defer wg.Done()
		for {
			str, err := b.sess.AcceptUniStream(b.ctx)
			if err != nil || str == nil {
				return
			}
			id := b.allocServerStreamID()
			b.mu.Lock()
			if len(b.inUni)+len(b.inBidi)+len(b.outStreams) >= b.maxStreams {
				b.mu.Unlock()
				str.CancelRead(0)
				continue
			}
			b.inUni[id] = str
			b.mu.Unlock()

			b.enqueueStream(protocol.Frame{
				Type:     protocol.FrameStreamOpen,
				StreamID: id,
				Payload:  []byte{protocol.StreamKindUni},
			})
			go b.pumpIncomingRead(id, str, func() {
				b.mu.Lock()
				delete(b.inUni, id)
				b.mu.Unlock()
			})
		}
	}()

	// 4. Upstream incoming bidirectional streams.
	go func() {
		defer wg.Done()
		for {
			str, err := b.sess.AcceptBidiStream(b.ctx)
			if err != nil || str == nil {
				return
			}
			id := b.allocServerStreamID()
			os := &outboundStream{
				id:      id,
				bidi:    true,
				bidiStr: str,
				notify:  make(chan struct{}, 1),
			}
			b.mu.Lock()
			if len(b.inUni)+len(b.inBidi)+len(b.outStreams) >= b.maxStreams {
				b.mu.Unlock()
				str.CancelRead(0)
				str.CancelWrite(0)
				continue
			}
			b.inBidi[id] = str
			b.outStreams[id] = os
			b.mu.Unlock()

			b.enqueueStream(protocol.Frame{
				Type:     protocol.FrameStreamOpen,
				StreamID: id,
				Payload:  []byte{protocol.StreamKindBidi},
			})
			go b.pumpIncomingRead(id, str, func() {
				b.mu.Lock()
				delete(b.inBidi, id)
				b.mu.Unlock()
			})
			go b.pumpOutboundWrite(os, true)
		}
	}()

	// 5. Upstream session close observer -> forward close capsule or error to writer pump.
	go func() {
		defer wg.Done()
		info, err := b.sess.WaitClosed(b.ctx)
		if err != nil {
			return
		}
		var tf protocol.Frame
		if info.Err != nil {
			payload, _ := json.Marshal(protocol.ErrorPayload{
				Name:    "WebTransportError",
				Message: info.Err.Error(),
				Source:  "session",
			})
			tf = protocol.Frame{Type: protocol.FrameOpenErr, StreamID: 0, Payload: payload}
		} else {
			tf = protocol.Frame{
				Type:     protocol.FrameClose,
				StreamID: 0,
				Payload:  protocol.EncodeClosePayload(info.CloseCode, info.Reason),
			}
		}
		select {
		case b.termCh <- tf:
		case <-b.ctx.Done():
		}
	}()

	wg.Wait()
}

func (b *SessionBridge) allocServerStreamID() uint32 {
	for {
		cur := b.nextSrvID.Load()
		if b.nextSrvID.CompareAndSwap(cur, cur+2) {
			return cur
		}
	}
}

func (b *SessionBridge) enqueueHighCtrl(f protocol.Frame) {
	select {
	case b.highCtrlOut <- f:
	case <-b.ctx.Done():
	}
}

func (b *SessionBridge) enqueueHighCtrlNonBlocking(f protocol.Frame) {
	select {
	case b.highCtrlOut <- f:
	default:
	}
}

func (b *SessionBridge) enqueueStream(f protocol.Frame) {
	select {
	case b.streamOut <- f:
	case <-b.ctx.Done():
	}
}

func (b *SessionBridge) pumpIncomingRead(id uint32, r io.Reader, onDone func()) {
	defer onDone()
	buf := make([]byte, protocol.MaxStreamChunk)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			b.enqueueStream(protocol.Frame{
				Type:     protocol.FrameStreamData,
				StreamID: id,
				Payload:  chunk,
			})
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.enqueueStream(protocol.Frame{
					Type:     protocol.FrameStreamFin,
					StreamID: id,
				})
				return
			}
			var se *quic.StreamError
			var code uint32
			if errors.As(err, &se) {
				code = uint32(se.ErrorCode)
			}
			b.enqueueStream(protocol.Frame{
				Type:     protocol.FrameStreamReset,
				StreamID: id,
				Payload:  protocol.EncodeUint32(code),
			})
			return
		}
	}
}

func (b *SessionBridge) pumpOutboundWrite(os *outboundStream, alreadyOpen bool) {
	defer func() {
		os.markClosed()
		b.mu.Lock()
		delete(b.outStreams, os.id)
		b.mu.Unlock()
	}()

	var w io.WriteCloser
	var cancelW func(quic.StreamErrorCode)
	if !alreadyOpen {
		if aborted, _ := os.isAborted(); aborted {
			return
		}
		if os.bidi {
			str, err := b.sess.OpenBidiStream(b.ctx)
			if err != nil {
				b.enqueueHighCtrl(protocol.Frame{
					Type:     protocol.FrameStreamStopSending,
					StreamID: os.id,
					Payload:  protocol.EncodeUint32(0),
				})
				return
			}
			b.mu.Lock()
			b.inBidi[os.id] = str
			b.mu.Unlock()
			os.bidiStr = str
			w = str
			cancelW = str.CancelWrite
			go b.pumpIncomingRead(os.id, str, func() {
				b.mu.Lock()
				delete(b.inBidi, os.id)
				b.mu.Unlock()
			})
		} else {
			str, err := b.sess.OpenUniStream(b.ctx)
			if err != nil {
				b.enqueueHighCtrl(protocol.Frame{
					Type:     protocol.FrameStreamStopSending,
					StreamID: os.id,
					Payload:  protocol.EncodeUint32(0),
				})
				return
			}
			os.sendStr = str
			w = str
			cancelW = str.CancelWrite
		}
	} else {
		w = os.bidiStr
		cancelW = os.bidiStr.CancelWrite
	}

	writeChunk := func(data []byte) bool {
		if len(data) == 0 {
			return true
		}
		if _, err := w.Write(data); err != nil {
			var se *quic.StreamError
			var code uint32
			if errors.As(err, &se) {
				code = uint32(se.ErrorCode)
			}
			b.enqueueHighCtrl(protocol.Frame{
				Type:     protocol.FrameStreamStopSending,
				StreamID: os.id,
				Payload:  protocol.EncodeUint32(code),
			})
			return false
		}
		return true
	}

	for {
		data, fin, aborted, abortCode, hasWork := os.popNext()
		if !hasWork {
			if b.ctx.Err() != nil {
				cancelW(0)
				return
			}
			select {
			case <-b.ctx.Done():
				cancelW(0)
				return
			case <-os.notify:
				continue
			}
		}
		if aborted {
			cancelW(quic.StreamErrorCode(abortCode))
			return
		}
		if data != nil {
			if !writeChunk(data) {
				return
			}
			continue
		}
		if fin {
			_ = w.Close()
			return
		}
	}
}

// HandleClientFrame applies an incoming frame from the browser client to the WebTransport session.
func (b *SessionBridge) HandleClientFrame(f protocol.Frame) error {
	switch f.Type {
	case protocol.FramePing:
		b.enqueueHighCtrlNonBlocking(protocol.Frame{
			Type:     protocol.FramePong,
			StreamID: 0,
			Payload:  f.Payload,
		})
		return nil

	case protocol.FrameDatagram:
		// Best-effort unreliable datagram send; ignore transient drops.
		if err := b.sess.SendDatagram(f.Payload); err != nil {
			var dtle *quic.DatagramTooLargeError
			if errors.As(err, &dtle) && b.loggedDgramTooLarge.CompareAndSwap(false, true) {
				slog.Warn("upstream QUIC dropped oversized datagram",
					"payloadLen", len(f.Payload),
					"maxPayloadSize", dtle.MaxDatagramPayloadSize,
				)
			}
		}
		return nil

	case protocol.FrameClose:
		code, reason, err := protocol.DecodeClosePayload(f.Payload)
		if err != nil {
			code = 0
			reason = ""
		}
		_ = b.sess.CloseWithError(code, reason)
		b.Close()
		return io.EOF

	case protocol.FrameStreamOpen:
		kind := protocol.StreamKindUni
		if len(f.Payload) > 0 {
			kind = f.Payload[0]
		}
		os := &outboundStream{
			id:     f.StreamID,
			bidi:   kind == protocol.StreamKindBidi,
			notify: make(chan struct{}, 1),
		}
		b.mu.Lock()
		if _, exists := b.outStreams[f.StreamID]; exists {
			b.mu.Unlock()
			return nil
		}
		if len(b.inUni)+len(b.inBidi)+len(b.outStreams) >= b.maxStreams {
			b.mu.Unlock()
			b.enqueueHighCtrlNonBlocking(protocol.Frame{
				Type:     protocol.FrameStreamStopSending,
				StreamID: f.StreamID,
				Payload:  protocol.EncodeUint32(0),
			})
			return nil
		}
		b.outStreams[f.StreamID] = os
		b.mu.Unlock()
		go b.pumpOutboundWrite(os, false)
		return nil

	case protocol.FrameStreamData:
		b.mu.Lock()
		os := b.outStreams[f.StreamID]
		b.mu.Unlock()
		if os == nil {
			return nil
		}
		if _, overflow := os.pushData(f.Payload); overflow {
			b.enqueueHighCtrlNonBlocking(protocol.Frame{
				Type:     protocol.FrameStreamStopSending,
				StreamID: f.StreamID,
				Payload:  protocol.EncodeUint32(0),
			})
		}
		return nil

	case protocol.FrameStreamFin:
		b.mu.Lock()
		os := b.outStreams[f.StreamID]
		b.mu.Unlock()
		if os != nil {
			os.markFin()
		}
		return nil

	case protocol.FrameStreamReset:
		code := protocol.DecodeUint32(f.Payload)
		b.mu.Lock()
		os := b.outStreams[f.StreamID]
		b.mu.Unlock()
		if os != nil {
			os.markAbort(code)
		}
		return nil

	case protocol.FrameStreamStopSending:
		code := protocol.DecodeUint32(f.Payload)
		b.mu.Lock()
		uni := b.inUni[f.StreamID]
		bidi := b.inBidi[f.StreamID]
		b.mu.Unlock()
		if uni != nil {
			uni.CancelRead(quic.StreamErrorCode(code))
		}
		if bidi != nil {
			bidi.CancelRead(quic.StreamErrorCode(code))
		}
		return nil

	default:
		return fmt.Errorf("unknown RBXWT frame type 0x%02x", f.Type)
	}
}
