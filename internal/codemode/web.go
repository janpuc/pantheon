package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// WebClient provides SSRF-hardened web.fetch and web.search helpers inside QuickJS Code Mode.
type WebClient struct {
	HTTPClient       *http.Client
	SearchURL        string // Optional JSON search endpoint (e.g. SearXNG)
	BraveAPIKey      string // Optional Brave Search API key (PANTHEON_BRAVE_API_KEY)
	AllowPrivateForT bool   // Strictly for local unit tests against httptest.Server
	lookupIPAddr     func(ctx context.Context, host string) ([]net.IPAddr, error)
	dialContext      func(ctx context.Context, network, addr string) (net.Conn, error)
}

// WebFetchResult is returned by web.fetch(url, maxChars?).
type WebFetchResult struct {
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Title       string `json:"title,omitempty"`
	Text        string `json:"text"`
	Truncated   bool   `json:"truncated,omitempty"`
}

// WebSearchHit is one search result returned by web.search(query, limit?).
type WebSearchHit struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

// NewWebClient builds an SSRF-hardened web helper client.
func NewWebClient(searchURL string) *WebClient {
	if strings.TrimSpace(searchURL) == "" {
		searchURL = strings.TrimSpace(os.Getenv("PANTHEON_SEARCH_URL"))
	}
	w := &WebClient{
		SearchURL:   searchURL,
		BraveAPIKey: strings.TrimSpace(os.Getenv("PANTHEON_BRAVE_API_KEY")),
	}
	w.HTTPClient = w.buildClient()
	return w
}

func (w *WebClient) buildClient() *http.Client {
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	rawDial := w.dialContext
	if rawDial == nil {
		rawDial = dialer.DialContext
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if w.AllowPrivateForT {
				return rawDial(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := w.resolveSafeIPs(ctx, host)
			if err != nil {
				return nil, err
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := rawDial(ctx, network, net.JoinHostPort(ip.String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if !w.AllowPrivateForT {
				return w.validatePublicURL(req.Context(), req.URL.String())
			}
			return nil
		},
	}
}

// ValidatePublicURL rejects non-HTTP(S), localhost, metadata endpoints, and RFC1918/private IPs.
func ValidatePublicURL(ctx context.Context, rawURL string) error {
	return validatePublicURL(ctx, rawURL)
}

func isBlockedHostname(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "" ||
		h == "localhost" ||
		strings.HasSuffix(h, ".localhost") ||
		strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") ||
		strings.HasSuffix(h, ".svc") ||
		strings.HasSuffix(h, ".cluster.local")
}

func validatePublicURL(ctx context.Context, rawURL string) error {
	return (&WebClient{}).validatePublicURL(ctx, rawURL)
}

func (w *WebClient) validatePublicURL(ctx context.Context, rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported url scheme %q (only http/https allowed)", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return fmt.Errorf("url host is required")
	}
	if isBlockedHostname(host) {
		return fmt.Errorf("blocked internal host %q", host)
	}
	_, err = w.resolveSafeIPs(ctx, host)
	return err
}

func (w *WebClient) resolveSafeIPs(ctx context.Context, host string) ([]net.IP, error) {
	if isBlockedHostname(host) {
		return nil, fmt.Errorf("blocked internal host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("blocked private or non-routable IP %s", ip.String())
		}
		return []net.IP{ip}, nil
	}
	lookup := w.lookupIPAddr
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, err := lookup(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %s", host)
	}
	safe := make([]net.IP, 0, len(ips))
	for _, ipAddr := range ips {
		if isBlockedIP(ipAddr.IP) {
			return nil, fmt.Errorf("host %s resolves to blocked IP %s", host, ipAddr.IP.String())
		}
		safe = append(safe, ipAddr.IP)
	}
	return safe, nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// Block CGNAT 100.64.0.0/10 (Tailscale/shared address space) and cloud metadata 169.254.169.254.
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		if ip4[0] == 0 || ip4[0] >= 224 {
			return true
		}
	}
	return false
}

var (
	reScript = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)
	reTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reTags   = regexp.MustCompile(`(?s)<[^>]+>`)
	reSpace  = regexp.MustCompile(`[ \t\r\f\v]+`)
	reLines  = regexp.MustCompile(`\n{3,}`)
	reDDG    = regexp.MustCompile(`(?is)<a[^>]+class="[^"]*result__a[^"]*"[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
)

// Fetch downloads a public URL safely and extracts clean readable text bounded by maxChars.
func (w *WebClient) Fetch(ctx context.Context, rawURL string, maxChars int) (*WebFetchResult, error) {
	if !w.AllowPrivateForT {
		if err := w.validatePublicURL(ctx, rawURL); err != nil {
			return nil, err
		}
	}
	if maxChars <= 0 {
		maxChars = 12000
	}
	if maxChars > 64000 {
		maxChars = 64000
	}
	client := w.HTTPClient
	if client == nil {
		client = w.buildClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Pantheon-CodeMode/1.0 (+https://github.com/janpuc/pantheon)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain;q=0.9")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	ctype := resp.Header.Get("Content-Type")
	bodyStr := string(rawBytes)
	title := ""
	text := bodyStr
	if strings.Contains(strings.ToLower(ctype), "html") || strings.Contains(strings.ToLower(bodyStr[:min(len(bodyStr), 256)]), "<html") {
		if m := reTitle.FindStringSubmatch(bodyStr); len(m) > 1 {
			title = strings.TrimSpace(html.UnescapeString(reTags.ReplaceAllString(m[1], "")))
		}
		text = stripHTMLToText(bodyStr)
	}
	truncated := false
	if runes := []rune(text); len(runes) > maxChars {
		text = string(runes[:maxChars])
		truncated = true
	}
	return &WebFetchResult{
		URL:         resp.Request.URL.String(),
		Status:      resp.StatusCode,
		ContentType: ctype,
		Title:       title,
		Text:        strings.TrimSpace(text),
		Truncated:   truncated,
	}, nil
}

// Search queries PANTHEON_SEARCH_URL (SearXNG JSON API) or falls back to DuckDuckGo HTML search.
func (w *WebClient) Search(ctx context.Context, query string, limit int) ([]WebSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("search query is required")
	}
	if limit <= 0 {
		limit = 5
	}
	if limit > 15 {
		limit = 15
	}
	client := w.HTTPClient
	if client == nil {
		client = w.buildClient()
	}

	if strings.TrimSpace(w.SearchURL) != "" {
		u := strings.TrimRight(w.SearchURL, "/") + "?q=" + url.QueryEscape(query) + "&format=json"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Pantheon-CodeMode/1.0")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("search HTTP %d", resp.StatusCode)
		}
		var parsed struct {
			Results []struct {
				Title   string `json:"title"`
				URL     string `json:"url"`
				Content string `json:"content"`
			} `json:"results"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&parsed); err != nil {
			return nil, fmt.Errorf("decode search JSON: %w", err)
		}
		hits := make([]WebSearchHit, 0, min(limit, len(parsed.Results)))
		for _, r := range parsed.Results {
			if r.URL == "" {
				continue
			}
			hits = append(hits, WebSearchHit{Title: r.Title, URL: r.URL, Snippet: r.Content})
			if len(hits) >= limit {
				break
			}
		}
		return hits, nil
	}

	if strings.TrimSpace(w.BraveAPIKey) != "" {
		u := fmt.Sprintf("https://api.search.brave.com/res/v1/web/search?q=%s&count=%d", url.QueryEscape(query), limit)
		if !w.AllowPrivateForT {
			if err := validatePublicURL(ctx, u); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Subscription-Token", w.BraveAPIKey)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("brave search HTTP %d", resp.StatusCode)
		}
		var parsed struct {
			Web struct {
				Results []struct {
					Title       string `json:"title"`
					URL         string `json:"url"`
					Description string `json:"description"`
				} `json:"results"`
			} `json:"web"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 512*1024)).Decode(&parsed); err != nil {
			return nil, fmt.Errorf("decode brave search JSON: %w", err)
		}
		hits := make([]WebSearchHit, 0, min(limit, len(parsed.Web.Results)))
		for _, r := range parsed.Web.Results {
			if r.URL == "" {
				continue
			}
			hits = append(hits, WebSearchHit{Title: r.Title, URL: r.URL, Snippet: r.Description})
			if len(hits) >= limit {
				break
			}
		}
		return hits, nil
	}

	// Default public HTML search fallback via DuckDuckGo lite/html.
	ddgURL := "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	if !w.AllowPrivateForT {
		if err := validatePublicURL(ctx, ddgURL); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ddgURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Pantheon/1.0)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("duckduckgo search HTTP %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	matches := reDDG.FindAllStringSubmatch(string(raw), limit)
	hits := make([]WebSearchHit, 0, len(matches))
	for _, m := range matches {
		if len(m) < 3 {
			continue
		}
		href := html.UnescapeString(strings.TrimSpace(m[1]))
		if parsedHref, perr := url.Parse(href); perr == nil {
			if uddg := parsedHref.Query().Get("uddg"); uddg != "" {
				href = uddg
			}
		}
		title := strings.TrimSpace(html.UnescapeString(reTags.ReplaceAllString(m[2], "")))
		hits = append(hits, WebSearchHit{Title: title, URL: href})
	}
	return hits, nil
}

func stripHTMLToText(raw string) string {
	s := reScript.ReplaceAllString(raw, " ")
	s = reTags.ReplaceAllString(s, "\n")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(reSpace.ReplaceAllString(l, " "))
		if l != "" {
			cleaned = append(cleaned, l)
		}
	}
	return reLines.ReplaceAllString(strings.Join(cleaned, "\n"), "\n\n")
}
