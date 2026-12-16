package wtmock

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/quic-go/quic-go/quicvarint"
)

const (
	frameTypeBidi          uint64            = 0x41
	streamTypeUni          uint64            = 0x54
	capsuleCloseSession    http3.CapsuleType = 0x2843
	settingsEnableWT       uint64            = 0x2b603742
	draftOfferHeaderKey                      = "Sec-Webtransport-Http3-Draft02"
	draftResponseHeaderKey                   = "Sec-Webtransport-Http3-Draft"
)

type ctxKey struct{}

var quicConnCtxKey = &ctxKey{}

// Server is a loopback WebTransport-over-HTTP/3 draft-02 echo server for integration tests.
type Server struct {
	Addr        string
	Port        int
	CertHashB64 string

	ln     *quic.Listener
	h3     *http3.Server
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu               sync.Mutex
	lastRawQuery     string
	lastOrigin       string
	lastCloseCode    uint32
	lastCloseReason  string
	receivedCloseCap bool
}

// Start launches an ephemeral-cert WebTransport draft-02 echo server on 127.0.0.1:0.
func Start() (*Server, error) {
	cert, hashB64, err := generateSelfSignedCert()
	if err != nil {
		return nil, err
	}

	tlsConf := http3.ConfigureTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})
	quicConf := &quic.Config{
		EnableDatagrams:                  true,
		EnableStreamResetPartialDelivery: true,
		MaxIncomingStreams:               256,
		MaxIncomingUniStreams:            256,
	}

	ln, err := quic.ListenAddr("127.0.0.1:0", tlsConf, quicConf)
	if err != nil {
		return nil, err
	}

	udpAddr := ln.Addr().(*net.UDPAddr)
	ctx, cancel := context.WithCancel(context.Background())

	srv := &Server{
		Addr:        ln.Addr().String(),
		Port:        udpAddr.Port,
		CertHashB64: hashB64,
		ln:          ln,
		ctx:         ctx,
		cancel:      cancel,
	}

	type connState struct {
		qconn   *quic.Conn
		rawSrv  *http3.RawServerConn
		sessMu  sync.Mutex
		httpStr *http3.Stream
		sessID  uint64
		ready   chan struct{}
	}

	var connsMu sync.Mutex
	conns := make(map[*quic.Conn]*connState)

	mux := http.NewServeMux()
	srv.h3 = &http3.Server{
		EnableDatagrams: true,
		AdditionalSettings: map[uint64]uint64{
			settingsEnableWT: 1,
		},
		ConnContext: func(cctx context.Context, c *quic.Conn) context.Context {
			return context.WithValue(cctx, quicConnCtxKey, c)
		},
		Handler: mux,
	}

	mux.HandleFunc("/wt", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Proto != "webtransport" {
			http.Error(w, "expected WebTransport CONNECT", http.StatusBadRequest)
			return
		}
		if r.Header.Get(draftOfferHeaderKey) != "1" {
			http.Error(w, "missing draft02 offer header", http.StatusBadRequest)
			return
		}

		srv.mu.Lock()
		srv.lastRawQuery = r.URL.RawQuery
		srv.lastOrigin = r.Header.Get("Origin")
		srv.mu.Unlock()

		w.Header().Set(draftResponseHeaderKey, "draft02")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}

		streamer, ok := w.(http3.HTTPStreamer)
		if !ok {
			return
		}
		httpStr := streamer.HTTPStream()
		sessID := uint64(httpStr.StreamID())

		qconn, _ := r.Context().Value(quicConnCtxKey).(*quic.Conn)
		connsMu.Lock()
		st := conns[qconn]
		connsMu.Unlock()
		if st == nil {
			return
		}

		st.sessMu.Lock()
		st.httpStr = httpStr
		st.sessID = sessID
		close(st.ready)
		st.sessMu.Unlock()

		// Datagram echo loop
		go func() {
			for {
				d, derr := httpStr.ReceiveDatagram(r.Context())
				if derr != nil {
					return
				}
				_ = httpStr.SendDatagram(d)
			}
		}()

		// Capsule reader loop on CONNECT stream
		cr := quicvarint.NewReader(httpStr)
		for {
			ct, bodyR, cerr := http3.ParseCapsule(cr)
			if cerr != nil {
				return
			}
			val, _ := io.ReadAll(io.LimitReader(bodyR, 4096))
			if ct == capsuleCloseSession && len(val) >= 4 {
				code := binary.BigEndian.Uint32(val[0:4])
				reason := string(val[4:])
				srv.mu.Lock()
				srv.lastCloseCode = code
				srv.lastCloseReason = reason
				srv.receivedCloseCap = true
				srv.mu.Unlock()
				return
			}
		}
	})

	srv.wg.Add(1)
	go func() {
		defer srv.wg.Done()
		for {
			qconn, aerr := ln.Accept(ctx)
			if aerr != nil {
				return
			}
			rawSrv, serr := srv.h3.NewRawServerConn(qconn)
			if serr != nil {
				_ = qconn.CloseWithError(0, "")
				continue
			}
			st := &connState{
				qconn:  qconn,
				rawSrv: rawSrv,
				ready:  make(chan struct{}),
			}
			connsMu.Lock()
			conns[qconn] = st
			connsMu.Unlock()

			srv.wg.Add(1)
			go func() {
				defer srv.wg.Done()
				defer func() {
					connsMu.Lock()
					delete(conns, qconn)
					connsMu.Unlock()
				}()

				// Uni stream loop
				go func() {
					for {
						str, uerr := qconn.AcceptUniStream(context.Background())
						if uerr != nil {
							return
						}
						go func(s *quic.ReceiveStream) {
							typ, perr := quicvarint.Peek(s)
							if perr != nil {
								return
							}
							if typ != streamTypeUni {
								rawSrv.HandleUnidirectionalStream(s)
								return
							}
							r := quicvarint.NewReader(s)
							_, _ = quicvarint.Read(r)
							id, rerr := quicvarint.Read(r)
							if rerr != nil {
								return
							}
							select {
							case <-st.ready:
							case <-qconn.Context().Done():
								return
							}
							if id != st.sessID {
								return
							}
							data, _ := io.ReadAll(s)
							text := string(data)
							if strings.HasPrefix(text, "PUSH_CLOSE:") {
								parts := strings.SplitN(strings.TrimPrefix(text, "PUSH_CLOSE:"), ":", 2)
								var code uint32 = 279
								reason := "RBX1:00000117"
								if len(parts) == 2 {
									if parsed, err := strconv.ParseUint(parts[0], 10, 32); err == nil {
										code = uint32(parsed)
									}
									reason = parts[1]
								}
								payload := make([]byte, 4+len(reason))
								binary.BigEndian.PutUint32(payload[0:4], code)
								copy(payload[4:], reason)
								var cbuf bytes.Buffer
								_ = http3.WriteCapsule(&cbuf, capsuleCloseSession, payload)
								_, _ = st.httpStr.Write(cbuf.Bytes())
								return
							}

							// Echo back on a server-initiated unidirectional stream!
							outStr, oerr := qconn.OpenUniStreamSync(context.Background())
							if oerr != nil {
								return
							}
							hdr := make([]byte, 0, 16)
							hdr = quicvarint.Append(hdr, streamTypeUni)
							hdr = quicvarint.Append(hdr, st.sessID)
							_, _ = outStr.Write(hdr)
							_, _ = outStr.Write(data)
							_ = outStr.Close()
						}(str)
					}
				}()

				// Bidi / Request stream loop
				for {
					str, berr := qconn.AcceptStream(ctx)
					if berr != nil {
						return
					}
					go func(s *quic.Stream) {
						typ, perr := quicvarint.Peek(s)
						if perr != nil {
							return
						}
						if typ != frameTypeBidi {
							rawSrv.HandleRequestStream(s)
							return
						}
						r := quicvarint.NewReader(s)
						_, _ = quicvarint.Read(r)
						id, rerr := quicvarint.Read(r)
						if rerr != nil {
							return
						}
						select {
						case <-st.ready:
						case <-qconn.Context().Done():
							return
						}
						if id != st.sessID {
							return
						}
						_, _ = io.Copy(s, s)
						_ = s.Close()
					}(str)
				}
			}()
		}
	}()

	return srv, nil
}

// LastRequestMeta returns the last CONNECT RawQuery and Origin observed.
func (s *Server) LastRequestMeta() (rawQuery, origin string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRawQuery, s.lastOrigin
}

// CloseCapsule returns whether a client CLOSE_WEBTRANSPORT_SESSION capsule arrived and its values.
func (s *Server) CloseCapsule() (received bool, code uint32, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.receivedCloseCap, s.lastCloseCode, s.lastCloseReason
}

// Close shuts down the mock server.
func (s *Server) Close() {
	s.cancel()
	if s.ln != nil {
		_ = s.ln.Close()
	}
	if s.h3 != nil {
		_ = s.h3.Close()
	}
	s.wg.Wait()
}

func generateSelfSignedCert() (tls.Certificate, string, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	now := time.Now().Add(-1 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "mock.qdmux.roblox.com"},
		NotBefore:    now,
		NotAfter:     now.Add(10 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", "mock.qdmux.roblox.com", "*.qdmux.roblox.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	sum := sha256.Sum256(der)
	hashB64 := base64.StdEncoding.EncodeToString(sum[:])

	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
	return cert, hashB64, nil
}
