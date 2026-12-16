package fabric

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/quic-go/quic-go/http3"
)

// HTTP3Config configures the optional HTTP/3 (QUIC) listener and Alt-Svc advertisement.
type HTTP3Config struct {
	Addr       string
	CertFile   string
	KeyFile    string
	AltSvcPort string
}

// HTTP3Server wraps a running quic-go http3.Server over a bound UDP PacketConn.
type HTTP3Server struct {
	cfg   HTTP3Config
	srv   *http3.Server
	conn  net.PacketConn
	errCh chan error

	closeOnce sync.Once
	closeErr  error
}

// TSNetConfig configures an optional embedded Tailscale node (enabled with -tags tsnet).
type TSNetConfig struct {
	Hostname string
	AuthKey  string
	StateDir string
}

// TSNetStatus reports whether embedded Tailscale support is compiled in and configured.
type TSNetStatus struct {
	Enabled  bool   `json:"enabled"`
	Compiled bool   `json:"compiled"`
	Hostname string `json:"hostname,omitempty"`
	Note     string `json:"note,omitempty"`
}

// FabricStatus summarizes the active Zero-Drop Fabric subsystem configuration and health.
type FabricStatus struct {
	BlobsDir     string      `json:"blobs_dir"`
	HTTP3Enabled bool        `json:"http3_enabled"`
	Iroh         IrohStatus  `json:"iroh"`
	TSNet        TSNetStatus `json:"tsnet"`
}

// StartHTTP3 binds the configured UDP address, loads TLS credentials, and starts serving HTTP/3 over QUIC.
func StartHTTP3(cfg HTTP3Config, handler http.Handler) (*HTTP3Server, error) {
	addr := strings.TrimSpace(cfg.Addr)
	certFile := strings.TrimSpace(cfg.CertFile)
	keyFile := strings.TrimSpace(cfg.KeyFile)
	if addr == "" {
		return nil, errors.New("http3 listen addr is required")
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("http3 cert_file and key_file are required")
	}
	if handler == nil {
		handler = http.DefaultServeMux
	}

	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load http3 tls keypair: %w", err)
	}

	conn, err := net.ListenPacket("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen udp %s for http3: %w", addr, err)
	}

	tlsCfg := http3.ConfigureTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})

	srv := &http3.Server{
		Addr:      conn.LocalAddr().String(),
		Handler:   handler,
		TLSConfig: tlsCfg,
	}

	h3s := &HTTP3Server{
		cfg:   cfg,
		srv:   srv,
		conn:  conn,
		errCh: make(chan error, 1),
	}

	go func() {
		err := srv.Serve(conn)
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			h3s.errCh <- err
		}
		close(h3s.errCh)
	}()

	return h3s, nil
}

// Addr returns the bound UDP address of the HTTP/3 server.
func (s *HTTP3Server) Addr() string {
	if s == nil || s.conn == nil {
		return ""
	}
	return s.conn.LocalAddr().String()
}

// Close shuts down the HTTP/3 server and closes its underlying UDP socket.
func (s *HTTP3Server) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		var errSrv, errConn error
		if s.srv != nil {
			errSrv = s.srv.Close()
		}
		if s.conn != nil {
			errConn = s.conn.Close()
			if errors.Is(errConn, net.ErrClosed) {
				errConn = nil
			}
		}
		s.closeErr = errors.Join(errSrv, errConn)
	})
	return s.closeErr
}

// AltSvcMiddleware adds the HTTP/3 Alt-Svc advertisement header when port is non-empty.
func AltSvcMiddleware(port string, next http.Handler) http.Handler {
	cleanPort := strings.TrimPrefix(strings.TrimSpace(port), ":")
	if cleanPort == "" {
		return next
	}
	headerVal := fmt.Sprintf(`h3=":%s"; ma=86400`, cleanPort)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Alt-Svc", headerVal)
		if next != nil {
			next.ServeHTTP(w, r)
		}
	})
}
