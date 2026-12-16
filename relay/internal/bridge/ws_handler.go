package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/coder/websocket"
)

func (h *Handler) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		slog.Debug("websocket accept failed", "err", err)
		return
	}
	conn.SetReadLimit(int64(protocol.MaxFramePayload + protocol.HeaderSize))
	defer conn.CloseNow()

	sendFrame := func(ctx context.Context, f protocol.Frame) error {
		raw, err := f.EncodeRaw()
		if err != nil {
			return err
		}
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return conn.Write(wctx, websocket.MessageBinary, raw)
	}

	sendOpenErr := func(errPayload *protocol.ErrorPayload) {
		f, _ := protocol.JSONFrame(protocol.FrameOpenErr, 0, errPayload)
		_ = sendFrame(context.Background(), f)
		_ = conn.Close(websocket.StatusNormalClosure, "open failed")
	}

	openCtx, openCancel := context.WithTimeout(r.Context(), h.cfg.DialTimeout+5*time.Second)
	defer openCancel()

	msgType, rawOpen, err := conn.Read(openCtx)
	if err != nil {
		return
	}
	if msgType != websocket.MessageBinary {
		sendOpenErr(&protocol.ErrorPayload{Name: "SyntaxError", Message: "expected binary OPEN frame", Source: "session"})
		return
	}
	openFrame, err := protocol.DecodeRaw(rawOpen)
	if err != nil || openFrame.Type != protocol.FrameOpen {
		sendOpenErr(&protocol.ErrorPayload{Name: "SyntaxError", Message: "first frame must be RBXWT OPEN", Source: "session"})
		return
	}

	var openReq protocol.OpenRequest
	if err := json.Unmarshal(openFrame.Payload, &openReq); err != nil {
		sendOpenErr(&protocol.ErrorPayload{Name: "SyntaxError", Message: "invalid OPEN JSON payload", Source: "session"})
		return
	}

	if !h.checkToken(openReq.Token, r) {
		sendOpenErr(&protocol.ErrorPayload{Name: "SecurityError", Message: "invalid or missing relay auth token", Source: "session"})
		return
	}

	if !h.tryAcquireSession() {
		sendOpenErr(&protocol.ErrorPayload{Name: "WebTransportError", Message: "relay max concurrent sessions reached", Source: "session"})
		return
	}
	defer h.releaseSession()

	sess, errPayload := h.dialUpstream(r.Context(), openReq)
	if errPayload != nil {
		sendOpenErr(errPayload)
		return
	}
	defer sess.CloseWithError(0, "")

	okFrame, err := protocol.JSONFrame(protocol.FrameOpenOK, 0, protocol.OpenResponse{
		MaxDatagramSize: sess.MaxDatagramSize(),
	})
	if err != nil {
		return
	}
	if err := sendFrame(r.Context(), okFrame); err != nil {
		return
	}

	bridgeCtx, bridgeCancel := context.WithCancel(r.Context())
	defer bridgeCancel()

	sb := NewSessionBridge(sess, h.cfg.MaxStreamsPerSession, func(f protocol.Frame) error {
		return sendFrame(bridgeCtx, f)
	})
	defer sb.Close()

	// Pump incoming WebSocket frames from browser into SessionBridge.
	readErrCh := make(chan error, 1)
	go func() {
		for {
			mtyp, data, rerr := conn.Read(bridgeCtx)
			if rerr != nil {
				readErrCh <- rerr
				return
			}
			if mtyp != websocket.MessageBinary {
				continue
			}
			f, derr := protocol.DecodeRaw(data)
			if derr != nil {
				readErrCh <- derr
				return
			}
			if herr := sb.HandleClientFrame(f); herr != nil {
				readErrCh <- herr
				return
			}
		}
	}()

	select {
	case <-sb.Done():
	case rerr := <-readErrCh:
		if !errors.Is(rerr, io.EOF) {
			slog.Debug("websocket read ended", "err", rerr)
		}
		sb.Close()
	case <-r.Context().Done():
		sb.Close()
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}
