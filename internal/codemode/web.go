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
	SearchURL        string
	BraveAPIKey      string
	AllowPrivateForT bool
	lookupIPAddr     func(ctx context.Context, host string) ([]net.IPAddr, error)
	dialContext      func(ctx context.Context, network, addr string) (net.Conn, error)
}

type WebFetchResult struct {
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Title       string `json:"title,omitempty"`
	Text        string `json:"text"`
	Truncated   bool   `json:"truncated,omitempty"`
}

type WebSearchHit struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet,omitempty"`
}

func NewWebClient(searchURL string) *WebClient {
	if strings.TrimSpace(searchURL) == "" {
		searchURL = strings.TrimSpace(os.Getenv("PANTHEON_SEARCH_URL"))
	}
	w := &WebClient{SearchURL: searchURL, BraveAPIKey: strings.TrimSpace(os.Getenv("PANTHEON_BRAVE_API_KEY"))}
	w.HTTPClient = w.buildClient()
	return w
}

func (w *WebClient) client() *http.Client {
	if w.HTTPClient != nil {
		return w.HTTPClient
	}
	return w.buildClient()
}

func (w *WebClient) buildClient() *http.Client {
	rawDial := w.dialContext
	if rawDial == nil {
		rawDial = (&net.Dialer{Timeout: 8 * time.Second}).DialContext
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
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
		},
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

func ValidatePublicURL(ctx context.Context, rawURL string) error {
	return (&WebClient{}).validatePublicURL(ctx, rawURL)
}

func isBlockedHostname(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || h == "localhost" {
		return true
	}
	for _, sfx := range []string{".localhost", ".local", ".internal", ".svc", ".cluster.local"} {
		if strings.HasSuffix(h, sfx) {
			return true
		}
	}
	return false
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
	_, err = w.resolveSafeIPs(ctx, host)
	return err
}

// ResolvePublicIPs returns vetted addresses for callers that pin their connection to the result.
func ResolvePublicIPs(ctx context.Context, host string) ([]net.IP, error) {
	return (&WebClient{}).resolveSafeIPs(ctx, host)
}

func (w *WebClient) resolveSafeIPs(ctx context.Context, host string) ([]net.IP, error) {
	if isBlockedHostname(host) {
		return nil, fmt.Errorf("blocked internal host %q", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("blocked private or non-routable IP %s", ip)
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
	for _, a := range ips {
		if isBlockedIP(a.IP) {
			return nil, fmt.Errorf("host %s resolves to blocked IP %s", host, a.IP)
		}
		safe = append(safe, a.IP)
	}
	return safe, nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		return (ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127) || ip4[0] == 0 || ip4[0] >= 224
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

func (w *WebClient) doGet(ctx context.Context, rawURL string, validate bool, headers map[string]string) (*http.Response, []byte, error) {
	if validate && !w.AllowPrivateForT {
		if err := w.validatePublicURL(ctx, rawURL); err != nil {
			return nil, nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := w.client().Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	return resp, raw, err
}

func (w *WebClient) Fetch(ctx context.Context, rawURL string, maxChars int) (*WebFetchResult, error) {
	if maxChars <= 0 {
		maxChars = 12000
	}
	maxChars = min(maxChars, 64000)
	resp, rawBytes, err := w.doGet(ctx, rawURL, true, map[string]string{
		"User-Agent": "Pantheon-CodeMode/1.0 (+https://github.com/janpuc/pantheon)",
		"Accept":     "text/html,application/xhtml+xml,application/json,text/plain;q=0.9",
	})
	if err != nil {
		return nil, err
	}
	ctype, bodyStr := resp.Header.Get("Content-Type"), string(rawBytes)
	title, text := "", bodyStr
	if strings.Contains(strings.ToLower(ctype), "html") || strings.Contains(strings.ToLower(bodyStr[:min(len(bodyStr), 256)]), "<html") {
		if m := reTitle.FindStringSubmatch(bodyStr); len(m) > 1 {
			title = strings.TrimSpace(html.UnescapeString(reTags.ReplaceAllString(m[1], "")))
		}
		text = stripHTMLToText(bodyStr)
	}
	truncated := false
	if runes := []rune(text); len(runes) > maxChars {
		text, truncated = string(runes[:maxChars]), true
	}
	return &WebFetchResult{URL: resp.Request.URL.String(), Status: resp.StatusCode, ContentType: ctype, Title: title, Text: strings.TrimSpace(text), Truncated: truncated}, nil
}

func (w *WebClient) Search(ctx context.Context, query string, limit int) ([]WebSearchHit, error) {
	if query = strings.TrimSpace(query); query == "" {
		return nil, fmt.Errorf("search query is required")
	}
	if limit <= 0 {
		limit = 5
	}
	limit = min(limit, 15)

	if strings.TrimSpace(w.SearchURL) != "" || strings.TrimSpace(w.BraveAPIKey) != "" {
		var u, label string
		var validate bool
		var headers map[string]string
		if strings.TrimSpace(w.SearchURL) != "" {
			u, label = strings.TrimRight(w.SearchURL, "/")+"?q="+url.QueryEscape(query)+"&format=json", "search"
			headers = map[string]string{"User-Agent": "Pantheon-CodeMode/1.0"}
		} else {
			u, label, validate = fmt.Sprintf("https://api.search.brave.com/res/v1/web/search?q=%s&count=%d", url.QueryEscape(query), limit), "brave search", true
			headers = map[string]string{"Accept": "application/json", "X-Subscription-Token": w.BraveAPIKey}
		}
		resp, raw, err := w.doGet(ctx, u, validate, headers)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("%s HTTP %d", label, resp.StatusCode)
		}
		type rawHit struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Content     string `json:"content"`
			Description string `json:"description"`
		}
		var parsed struct {
			Results []rawHit `json:"results"`
			Web     struct {
				Results []rawHit `json:"results"`
			} `json:"web"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("decode %s JSON: %w", label, err)
		}
		src := parsed.Results
		if len(src) == 0 {
			src = parsed.Web.Results
		}
		hits := make([]WebSearchHit, 0, min(limit, len(src)))
		for _, r := range src {
			if r.URL == "" || len(hits) >= limit {
				continue
			}
			snip := r.Content
			if snip == "" {
				snip = r.Description
			}
			hits = append(hits, WebSearchHit{Title: r.Title, URL: r.URL, Snippet: snip})
		}
		return hits, nil
	}

	resp, raw, err := w.doGet(ctx, "https://html.duckduckgo.com/html/?q="+url.QueryEscape(query), true, map[string]string{"User-Agent": "Mozilla/5.0 (compatible; Pantheon/1.0)"})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("duckduckgo search HTTP %d", resp.StatusCode)
	}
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
		hits = append(hits, WebSearchHit{Title: strings.TrimSpace(html.UnescapeString(reTags.ReplaceAllString(m[2], ""))), URL: href})
	}
	return hits, nil
}

func stripHTMLToText(raw string) string {
	s := html.UnescapeString(reTags.ReplaceAllString(reScript.ReplaceAllString(raw, " "), "\n"))
	var cleaned []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(reSpace.ReplaceAllString(l, " ")); l != "" {
			cleaned = append(cleaned, l)
		}
	}
	return reLines.ReplaceAllString(strings.Join(cleaned, "\n"), "\n\n")
}
