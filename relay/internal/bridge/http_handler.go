package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtclient"
)

type httpSession struct {
	id         string
	handler    *Handler
	sess       *wtclient.Session
	bridge     *SessionBridge
	downCh     chan protocol.Frame
	doneCh     chan struct{}
	attached   atomic.Bool
	closeOnce  sync.Once
}

func (hs *httpSession) close(code uint32, reason string) {
	hs.closeOnce.Do(func() {
		hs.handler.httpSessions.Delete(hs.id)
		if hs.bridge != nil {
			hs.bridge.Close()
		}
		if hs.sess != nil {
			_ = hs.sess.CloseWithError(code, reason)
		}
		close(hs.doneCh)
		hs.handler.releaseSession()
	})
}

func (h *Handler) handleHTTPOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 128*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorPayload{Name: "SyntaxError", Message: "failed to read request body", Source: "session"})
		return
	}

	var openReq protocol.OpenRequest
	if err := json.Unmarshal(body, &openReq); err != nil {
		writeJSON(w, http.StatusBadRequest, protocol.ErrorPayload{Name: "SyntaxError", Message: "invalid OPEN JSON payload", Source: "session"})
		return
	}

	if !h.checkToken(openReq.Token, r) {
		writeJSON(w, http.StatusUnauthorized, protocol.ErrorPayload{Name: "SecurityError", Message: "invalid or missing relay auth token", Source: "session"})
		return
	}

	if !h.tryAcquireSession() {
		writeJSON(w, http.StatusTooManyRequests, protocol.ErrorPayload{Name: "WebTransportError", Message: "relay max concurrent sessions reached", Source: "session"})
		return
	}

	sess, errPayload := h.dialUpstream(r.Context(), openReq)
	if errPayload != nil {
		h.releaseSession()
		status := http.StatusBadGateway
		if errPayload.Name == "SecurityError" {
			status = http.StatusForbidden
		} else if errPayload.Name == "SyntaxError" {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, errPayload)
		return
	}

	var rawID [16]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		_ = sess.CloseWithError(0, "")
		h.releaseSession()
		writeJSON(w, http.StatusInternalServerError, protocol.ErrorPayload{Name: "WebTransportError", Message: "failed to generate session ID", Source: "session"})
		return
	}
	sid := hex.EncodeToString(rawID[:])

	hs := &httpSession{
		id:      sid,
		handler: h,
		sess:    sess,
		downCh:  make(chan protocol.Frame, 128),
		doneCh:  make(chan struct{}),
	}

	hs.bridge = NewSessionBridge(sess, h.cfg.MaxStreamsPerSession, func(f protocol.Frame) error {
		if f.Type == protocol.FrameDatagram && len(hs.downCh) >= 32 {
			return nil
		}
		select {
		case hs.downCh <- f:
			return nil
		case <-hs.doneCh:
			return io.ErrClosedPipe
		}
	})

	h.httpSessions.Store(sid, hs)

	// Reap orphaned sessions if /down stream isn't opened within 20s, or once SessionBridge finishes.
	go func() {
		attachTimer := time.NewTimer(20 * time.Second)
		defer attachTimer.Stop()
		for {
			select {
			case <-hs.bridge.Done():
				// Give /down a moment to drain buffered terminal frames before closing doneCh.
				select {
				case <-hs.doneCh:
				case <-time.After(2 * time.Second):
					hs.close(0, "")
				}
				return
			case <-attachTimer.C:
				if !hs.attached.Load() {
					hs.close(0, "http down stream attach timeout")
					return
				}
			case <-hs.doneCh:
				return
			}
		}
	}()

	writeJSON(w, http.StatusOK, protocol.OpenResponse{
		SessionID:       sid,
		MaxDatagramSize: sess.MaxDatagramSize(),
	})
}

func (h *Handler) handleHTTPDown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.checkToken("", r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sid := r.URL.Query().Get("sid")
	val, ok := h.httpSessions.Load(sid)
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	hs := val.(*httpSession)
	if !hs.attached.CompareAndSwap(false, true) {
		http.Error(w, "downstream already attached", http.StatusConflict)
		return
	}
	defer hs.close(0, "")

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	writeFrame := func(f protocol.Frame) bool {
		b, err := f.EncodeLengthPrefixed()
		if err != nil {
			return false
		}
		if _, err := w.Write(b); err != nil {
			return false
		}
		return true
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-hs.doneCh:
			// Drain remaining queued frames.
			for {
				select {
				case f := <-hs.downCh:
					if !writeFrame(f) {
						return
					}
				default:
					if flusher != nil {
						flusher.Flush()
					}
					return
				}
			}
		case f := <-hs.downCh:
			if !writeFrame(f) {
				return
			}
			// Drain up to 16 immediately available frames in one flush batch.
			for i := 0; i < 16; i++ {
				select {
				case f2 := <-hs.downCh:
					if !writeFrame(f2) {
						return
					}
				default:
					i = 16
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
		case <-hs.bridge.Done():
			for {
				select {
				case f := <-hs.downCh:
					if !writeFrame(f) {
						return
					}
				default:
					if flusher != nil {
						flusher.Flush()
					}
					return
				}
			}
		case <-keepalive.C:
			// Keep proxies from dropping idle streaming HTTP GET connections.
			if !writeFrame(protocol.Frame{Type: protocol.FramePong, StreamID: 0, Payload: protocol.EncodeUint32(0)}) {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (h *Handler) handleHTTPUp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.checkToken("", r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sid := r.URL.Query().Get("sid")
	val, ok := h.httpSessions.Load(sid)
	if !ok {
		http.Error(w, "session not found", http.StatusNotFound)
		return
	}
	hs := val.(*httpSession)

	limited := io.LimitReader(r.Body, 4<<20)
	for {
		f, err := protocol.ReadLengthPrefixed(limited)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if herr := hs.bridge.HandleClientFrame(f); herr != nil {
			if errors.Is(herr, io.EOF) {
				hs.close(0, "")
				break
			}
			http.Error(w, herr.Error(), http.StatusBadRequest)
			return
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleHTTPClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !h.checkToken("", r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sid := r.URL.Query().Get("sid")
	val, ok := h.httpSessions.Load(sid)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hs := val.(*httpSession)

	var closeReq struct {
		CloseCode uint32 `json:"closeCode"`
		Reason    string `json:"reason"`
	}
	if body, err := io.ReadAll(io.LimitReader(r.Body, 4096)); err == nil && len(body) > 0 {
		_ = json.Unmarshal(body, &closeReq)
	}
	hs.close(closeReq.CloseCode, closeReq.Reason)
	w.WriteHeader(http.StatusNoContent)
}
