package bridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/config"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/guard"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/protocol"
	"github.com/PetarPetrushev/RobloxWebClientConnectionFixer/relay/internal/wtclient"
)

const Version = "1.0.0"

// Handler implements the HTTP/HTTPS/WebSocket relay endpoints and status UI.
type Handler struct {
	cfg       *config.Config
	resolver  guard.Resolver
	startTime time.Time

	activeSessions atomic.Int64
	httpSessions   sync.Map // string -> *httpSession
	mux            *http.ServeMux
}

// NewHandler constructs a Handler wired with all relay routes.
func NewHandler(cfg *config.Config, resolver guard.Resolver) *Handler {
	h := &Handler{
		cfg:       cfg,
		resolver:  resolver,
		startTime: time.Now(),
		mux:       http.NewServeMux(),
	}
	h.mux.HandleFunc("/", h.handleStatusPage)
	h.mux.HandleFunc("/health", h.handleHealth)
	h.mux.HandleFunc("/v1/wt", h.handleWebSocket)
	h.mux.HandleFunc("/v1/wt/http/open", h.handleHTTPOpen)
	h.mux.HandleFunc("/v1/wt/http/down", h.handleHTTPDown)
	h.mux.HandleFunc("/v1/wt/http/up", h.handleHTTPUp)
	h.mux.HandleFunc("/v1/wt/http/close", h.handleHTTPClose)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("recovered panic in relay handler", "panic", rec, "path", r.URL.Path, "stack", string(debug.Stack()))
		}
	}()
	// Skip CORS wrapper for WebSocket upgrade requests to avoid interfering with hijacking.
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		h.mux.ServeHTTP(w, r)
		return
	}
	setCORSHeaders(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.mux.ServeHTTP(w, r)
}

// CloseAll shuts down any active HTTP fallback sessions during graceful shutdown.
func (h *Handler) CloseAll() {
	h.httpSessions.Range(func(key, val any) bool {
		if hs, ok := val.(*httpSession); ok {
			hs.close(0, "relay shutting down")
		}
		h.httpSessions.Delete(key)
		return true
	})
}

func setCORSHeaders(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Set("Access-Control-Allow-Origin", "*")
	hdr.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	hdr.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Relay-Token")
	hdr.Set("Access-Control-Max-Age", "86400")
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"version":        Version,
		"activeSessions": h.activeSessions.Load(),
		"uptimeSeconds":  int64(time.Since(h.startTime).Seconds()),
		"authRequired":   h.cfg.AuthToken != "",
	})
}

func (h *Handler) checkToken(candidate string, r *http.Request) bool {
	if h.cfg.AuthToken == "" {
		return true
	}
	expected := []byte(h.cfg.AuthToken)
	tokens := []string{
		candidate,
		r.URL.Query().Get("token"),
		r.Header.Get("X-Relay-Token"),
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		tokens = append(tokens, strings.TrimSpace(auth[7:]))
	}
	for _, tok := range tokens {
		if tok != "" && subtle.ConstantTimeCompare([]byte(tok), expected) == 1 {
			return true
		}
	}
	return false
}

func (h *Handler) tryAcquireSession() bool {
	for {
		cur := h.activeSessions.Load()
		if cur >= int64(h.cfg.MaxSessions) {
			return false
		}
		if h.activeSessions.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (h *Handler) releaseSession() {
	h.activeSessions.Add(-1)
}

func (h *Handler) dialUpstream(ctx context.Context, req protocol.OpenRequest) (*wtclient.Session, *protocol.ErrorPayload) {
	targetURL, dialAddr, err := guard.ValidateAndResolve(ctx, req.URL, h.cfg, h.resolver)
	if err != nil {
		name := "WebTransportError"
		if errors.Is(err, guard.ErrHostNotAllowed) || errors.Is(err, guard.ErrBlockedIP) {
			name = "SecurityError"
		} else if errors.Is(err, guard.ErrInvalidURL) {
			name = "SyntaxError"
		}
		return nil, &protocol.ErrorPayload{
			Name:    name,
			Message: err.Error(),
			Source:  "session",
		}
	}

	dialCtx, cancel := context.WithTimeout(ctx, h.cfg.DialTimeout)
	defer cancel()

	sess, err := wtclient.Dial(dialCtx, wtclient.DialOptions{
		TargetURL:               targetURL,
		DialAddr:                dialAddr,
		Origin:                  req.Origin,
		ServerCertificateHashes: req.ServerCertificateHashes,
		AllowPooling:            req.AllowPooling,
		RequireUnreliable:       req.RequireUnreliable,
		SkipUpstreamCertVerify:  h.cfg.SkipUpstreamCertVerify,
		IdleTimeout:             h.cfg.IdleTimeout,
	})
	if err != nil {
		var ce *wtclient.ConnectError
		if errors.As(err, &ce) {
			return nil, &protocol.ErrorPayload{
				Name:            ce.Name,
				Message:         ce.Message,
				Source:          ce.Source,
				StreamErrorCode: ce.StreamErrorCode,
			}
		}
		return nil, &protocol.ErrorPayload{
			Name:    "WebTransportError",
			Message: err.Error(),
			Source:  "session",
		}
	}
	return sess, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
