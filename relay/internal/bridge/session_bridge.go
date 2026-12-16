package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtclient"
	"github.com/quic-go/quic-go"
)

const (
	outDatagramQueueCap = 64
	outStreamQueueCap   = 64
)

// SessionBridge multiplexes a single wtclient.Session over RBXWT v1 frames.
type SessionBridge struct {
	sess       *wtclient.Session
	maxStreams int
	sink       func(protocol.Frame) error

	ctx    context.Context
	cancel context.CancelFunc

	dgramOut chan []byte
	ctrlOut  chan protocol.Frame
	termCh   chan protocol.Frame
	sinkMu   sync.Mutex

	mu         sync.Mutex
	outStreams map[uint32]*outboundStream
	inUni      map[uint32]*quic.ReceiveStream
	inBidi     map[uint32]*quic.Stream
	nextSrvID  atomic.Uint32

	closeOnce sync.Once
	doneCh    chan struct{}
}

type outboundStream struct {
	id        uint32
	bidi      bool
	dataCh    chan []byte
	finOnce   sync.Once
	finCh     chan struct{}
	abortOnce sync.Once
	abortCode atomic.Uint32
	aborted   atomic.Bool

	// populated asynchronously on open
	sendStr *quic.SendStream
	bidiStr *quic.Stream
}

// NewSessionBridge creates and starts bridging sess to sink.
// The caller must wait on Done() while feeding HandleClientFrame.
func NewSessionBridge(sess *wtclient.Session, maxStreams int, sink func(protocol.Frame) error) *SessionBridge {
	if maxStreams <= 0 {
		maxStreams = 256
	}
	ctx, cancel := context.WithCancel(sess.Context())
	b := &SessionBridge{
		sess:       sess,
		maxStreams: maxStreams,
		sink:       sink,
		ctx:        ctx,
		cancel:     cancel,
		dgramOut:   make(chan []byte, outDatagramQueueCap),
		ctrlOut:    make(chan protocol.Frame, 256),
		termCh:     make(chan protocol.Frame, 1),
		outStreams: make(map[uint32]*outboundStream),
		inUni:      make(map[uint32]*quic.ReceiveStream),
		inBidi:     make(map[uint32]*quic.Stream),
		doneCh:     make(chan struct{}),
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

	// 1. Writer pump: drains control/stream frames and bounded datagrams sequentially.
	go func() {
		defer wg.Done()
		flushCtrl := func() bool {
			for {
				select {
				case f := <-b.ctrlOut:
					if err := b.writeSink(f); err != nil {
						return false
					}
				default:
					return true
				}
			}
		}
		for {
			// Prioritize control/stream frames over droppable datagrams, then terminal frame.
			select {
			case <-b.ctx.Done():
				return
			case f := <-b.ctrlOut:
				if err := b.writeSink(f); err != nil {
					b.cancel()
					return
				}
			default:
				select {
				case <-b.ctx.Done():
					return
				case f := <-b.ctrlOut:
					if err := b.writeSink(f); err != nil {
						b.cancel()
						return
					}
				case d := <-b.dgramOut:
					if err := b.writeSink(protocol.Frame{Type: protocol.FrameDatagram, StreamID: 0, Payload: d}); err != nil {
						b.cancel()
						return
					}
				case tf := <-b.termCh:
					if flushCtrl() {
						_ = b.writeSink(tf)
					}
					b.cancel()
					return
				}
			}
		}
	}()

	// 2. Upstream datagram receiver -> bounded drop-on-congestion queue.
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
				// Drop oldest packet or incoming packet when congested to avoid TCP lag buildup.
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
			if err != nil {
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

			b.enqueueCtrl(protocol.Frame{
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
			if err != nil {
				return
			}
			id := b.allocServerStreamID()
			os := &outboundStream{
				id:      id,
				bidi:    true,
				bidiStr: str,
				dataCh:  make(chan []byte, outStreamQueueCap),
				finCh:   make(chan struct{}),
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

			b.enqueueCtrl(protocol.Frame{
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

func (b *SessionBridge) enqueueCtrl(f protocol.Frame) {
	select {
	case b.ctrlOut <- f:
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
			b.enqueueCtrl(protocol.Frame{
				Type:     protocol.FrameStreamData,
				StreamID: id,
				Payload:  chunk,
			})
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.enqueueCtrl(protocol.Frame{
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
			b.enqueueCtrl(protocol.Frame{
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
		b.mu.Lock()
		delete(b.outStreams, os.id)
		b.mu.Unlock()
	}()

	var w io.WriteCloser
	var cancelW func(quic.StreamErrorCode)
	if !alreadyOpen {
		if os.bidi {
			str, err := b.sess.OpenBidiStream(b.ctx)
			if err != nil {
				b.enqueueCtrl(protocol.Frame{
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
				b.enqueueCtrl(protocol.Frame{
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
			b.enqueueCtrl(protocol.Frame{
				Type:     protocol.FrameStreamStopSending,
				StreamID: os.id,
				Payload:  protocol.EncodeUint32(code),
			})
			return false
		}
		return true
	}

	for {
		if os.aborted.Load() {
			cancelW(quic.StreamErrorCode(os.abortCode.Load()))
			return
		}
		select {
		case <-b.ctx.Done():
			cancelW(0)
			return
		case data := <-os.dataCh:
			if !writeChunk(data) {
				return
			}
		case <-os.finCh:
			// Drain any queued data frames sent before FIN.
			for {
				select {
				case data := <-os.dataCh:
					if !writeChunk(data) {
						return
					}
				default:
					if os.aborted.Load() {
						cancelW(quic.StreamErrorCode(os.abortCode.Load()))
						return
					}
					_ = w.Close()
					return
				}
			}
		}
	}
}

// HandleClientFrame applies an incoming frame from the browser client to the WebTransport session.
func (b *SessionBridge) HandleClientFrame(f protocol.Frame) error {
	switch f.Type {
	case protocol.FramePing:
		b.enqueueCtrl(protocol.Frame{
			Type:     protocol.FramePong,
			StreamID: 0,
			Payload:  f.Payload,
		})
		return nil

	case protocol.FrameDatagram:
		// Best-effort unreliable datagram send; ignore transient drops.
		_ = b.sess.SendDatagram(f.Payload)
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
			dataCh: make(chan []byte, outStreamQueueCap),
			finCh:  make(chan struct{}),
		}
		b.mu.Lock()
		if _, exists := b.outStreams[f.StreamID]; exists {
			b.mu.Unlock()
			return nil
		}
		if len(b.inUni)+len(b.inBidi)+len(b.outStreams) >= b.maxStreams {
			b.mu.Unlock()
			b.enqueueCtrl(protocol.Frame{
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
		if os == nil || os.aborted.Load() {
			return nil
		}
		cp := make([]byte, len(f.Payload))
		copy(cp, f.Payload)
		select {
		case os.dataCh <- cp:
		case <-b.ctx.Done():
		}
		return nil

	case protocol.FrameStreamFin:
		b.mu.Lock()
		os := b.outStreams[f.StreamID]
		b.mu.Unlock()
		if os != nil {
			os.finOnce.Do(func() { close(os.finCh) })
		}
		return nil

	case protocol.FrameStreamReset:
		code := protocol.DecodeUint32(f.Payload)
		b.mu.Lock()
		os := b.outStreams[f.StreamID]
		b.mu.Unlock()
		if os != nil {
			os.abortCode.Store(code)
			os.aborted.Store(true)
			os.finOnce.Do(func() { close(os.finCh) })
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
