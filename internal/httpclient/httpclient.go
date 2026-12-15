package httpclient

import (
	"net"
	"net/http"
	"time"
)

// SharedTransport is a single tuned keepalive HTTP transport reused across Pantheon packages
// to eliminate per-request socket churn and TLS handshake overhead.
var SharedTransport = &http.Transport{
	Proxy: http.ProxyFromEnvironment,
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          100,
	MaxIdleConnsPerHost:   20,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// New returns an *http.Client backed by SharedTransport with the specified timeout.
func New(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: SharedTransport,
	}
}

// Stream returns an *http.Client suitable for long-running streaming HTTP/SSE/NDJSON turns
// (no hard whole-request timeout; bounded dial + TLS + response-header timeouts).
func Stream(responseHeaderTimeout time.Duration) *http.Client {
	tr := SharedTransport.Clone()
	tr.ResponseHeaderTimeout = responseHeaderTimeout
	return &http.Client{
		Timeout:   0,
		Transport: tr,
	}
}
