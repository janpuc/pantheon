package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// webSuiteTimeout leaves room for the clean up inside five minutes.
	webSuiteTimeout    = 4*time.Minute + 45*time.Second
	chromeStartTimeout = 30 * time.Second
	cdpCallTimeout     = 30 * time.Second
	loadTimeout        = 15 * time.Second
	viewTimeout        = 10 * time.Second
	domQuiet           = 600 * time.Millisecond
	domSettleLimit     = 5 * time.Second
	domPoll            = 100 * time.Millisecond

	desktopWidth, desktopHeight = 1280, 800
	mobileWidth, mobileHeight   = 390, 844
	mobileScale                 = 3

	// webTokenKey is TOKEN_KEY of web/src/api.ts, a unit test keeps them equal.
	webTokenKey = "pantheon_bearer_token"
	// profileMarker tags a browser profile as ours, so no other one is removed.
	profileMarker = ".rsi-profile"
)

// primarySurfaces are the only top level destinations the product law allows. The Stream
// is the one pane, everything else opens over it.
var primarySurfaces = []string{"Stream"}

// webCheckNames is the report order of the checks.
var webCheckNames = []string{"load", "console", "views", "blocked", "one-surface", "copy-law", "mobile"}

var webHints = map[string]string{
	"load":        "Check the app boot and sign in path in web/src (main.tsx, App.tsx, api.ts)",
	"console":     "Fix the errors the browser logs, start at web/src (App.tsx, api.ts)",
	"views":       "Check the view switch and lazy views in web/src (App.tsx, components)",
	"blocked":     "Render the Blocked banner only when blocked items exist in web/src (BlockedBanner, App)",
	"one-surface": "Open other destinations as overlays over the Stream in web/src (App.tsx)",
	"copy-law":    "Replace the forbidden characters in the UI strings of web/src",
	"mobile":      "Fix the narrow layout in web/src (App.tsx, index.css, components)",
}

// cdpConn is the part of a websocket connection the client needs.
type cdpConn interface {
	ReadMessage() (int, []byte, error)
	WriteMessage(int, []byte) error
	Close() error
}

type cdpRequest struct {
	ID        int64  `json:"id"`
	SessionID string `json:"sessionId,omitempty"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
}

// cdpMessage is either the reply to a request, with an id, or an event.
type cdpMessage struct {
	ID        int64           `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// cdpClient speaks the Chrome DevTools Protocol over one connection.
type cdpClient struct {
	conn    cdpConn
	onEvent func(method string, params json.RawMessage)
	done    chan struct{} // closed once readErr is set
	readErr error

	mu      sync.Mutex // guards nextID and pending
	nextID  int64
	pending map[int64]chan cdpMessage
	writeMu sync.Mutex
}

// newCDPClient starts reading. The event handler runs on the read loop, so it
// must not call back into the client.
func newCDPClient(conn cdpConn, onEvent func(string, json.RawMessage)) *cdpClient {
	c := &cdpClient{conn: conn, onEvent: onEvent, done: make(chan struct{}), pending: map[int64]chan cdpMessage{}}
	go c.readLoop()
	return c
}

func (c *cdpClient) readLoop() {
	defer close(c.done)
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			c.readErr = err
			return
		}
		var msg cdpMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.ID == 0 {
			if msg.Method != "" && c.onEvent != nil {
				c.onEvent(msg.Method, msg.Params)
			}
			continue
		}
		c.mu.Lock()
		reply := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if reply != nil {
			reply <- msg
		}
	}
}

// call sends one request and decodes the reply with the same id into result.
func (c *cdpClient) call(ctx context.Context, session, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, cdpCallTimeout)
	defer cancel()

	reply := make(chan cdpMessage, 1)
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.pending[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	data, err := json.Marshal(cdpRequest{ID: id, SessionID: session, Method: method, Params: params})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	err = c.conn.WriteMessage(websocket.TextMessage, data)
	c.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}

	var msg cdpMessage
	select {
	case msg = <-reply:
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	case <-c.done:
		select {
		case msg = <-reply:
		default:
			return fmt.Errorf("%s: connection closed: %v", method, c.readErr)
		}
	}
	if msg.Error != nil {
		return fmt.Errorf("%s: %s (code %d)", method, msg.Error.Message, msg.Error.Code)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(msg.Result, result)
}

func (c *cdpClient) close() {
	_ = c.conn.Close()
	<-c.done
}

type remoteObject struct {
	Value       any    `json:"value"`
	Description string `json:"description"`
}

// consoleError returns the report line of an event that is an error.
func consoleError(method string, params json.RawMessage) (string, bool) {
	var p struct {
		Type             string         `json:"type"`
		Args             []remoteObject `json:"args"`
		ExceptionDetails struct {
			Text      string       `json:"text"`
			URL       string       `json:"url"`
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
		Entry struct {
			Level  string `json:"level"`
			Source string `json:"source"`
			Text   string `json:"text"`
			URL    string `json:"url"`
		} `json:"entry"`
	}
	if json.Unmarshal(params, &p) != nil {
		return "", false
	}
	var line string
	switch {
	case method == "Runtime.exceptionThrown":
		d := p.ExceptionDetails
		line = strings.Join([]string{"exception:", d.Text, d.Exception.Description, d.URL}, " ")
	case method == "Runtime.consoleAPICalled" && (p.Type == "error" || p.Type == "assert"):
		parts := []string{"console." + p.Type + ":"}
		for _, arg := range p.Args {
			switch {
			case arg.Description != "":
				parts = append(parts, arg.Description)
			case arg.Value != nil:
				parts = append(parts, fmt.Sprint(arg.Value))
			}
		}
		line = strings.Join(parts, " ")
	case method == "Log.entryAdded" && p.Entry.Level == "error":
		line = strings.Join([]string{"log " + p.Entry.Source + ":", p.Entry.Text, p.Entry.URL}, " ")
	default:
		return "", false
	}
	return clipRunes(strings.Join(strings.Fields(line), " "), 300), true
}

// consoleLog collects browser errors in order of first appearance.
type consoleLog struct {
	mu    sync.Mutex
	lines []string
	count map[string]int
}

func (l *consoleLog) handle(method string, params json.RawMessage) {
	line, ok := consoleError(method, params)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.count == nil {
		l.count = map[string]int{}
	}
	if l.count[line] == 0 {
		l.lines = append(l.lines, line)
	}
	l.count[line]++
}

func (l *consoleLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines, l.count = nil, nil
}

func (l *consoleLog) errors() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if n := l.count[line]; n > 1 {
			line += " (" + strconv.Itoa(n) + " times)"
		}
		out = append(out, line)
	}
	return out
}

// findChromium returns $CHROME_BIN or the first known browser name on PATH.
func findChromium() (string, error) {
	for _, name := range []string{os.Getenv("CHROME_BIN"), "chromium-browser", "chromium", "google-chrome"} {
		if name == "" {
			continue
		}
		if path, err := exec.LookPath(name); err == nil {
			return filepath.Abs(path)
		}
	}
	return "", errors.New("no Chromium found in $CHROME_BIN or as chromium-browser, chromium or google-chrome on PATH")
}

// navItem is one visible control of the navigation, as the page reports it.
type navItem struct {
	Text  string `json:"text"`
	Aria  string `json:"aria"`
	Title string `json:"title"`
	Href  string `json:"href"`
}

var (
	badgeRE    = regexp.MustCompile(`^\d+\+?$`)
	shortcutRE = regexp.MustCompile(`^(?:Cmd|Ctrl)\b.*\+`)
	parenRE    = regexp.MustCompile(`\s*\([^()]*\)\s*$`)
)

// label is the name of a control without badges and key hints.
func (n navItem) label() string {
	for _, line := range strings.Split(n.Text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !badgeRE.MatchString(line) && !shortcutRE.MatchString(line) {
			return line
		}
	}
	for _, s := range []string{n.Aria, n.Title} {
		if s = strings.TrimSpace(parenRE.ReplaceAllString(s, "")); s != "" {
			return s
		}
	}
	return "(unlabelled)"
}

func isPrimary(label string) bool {
	return slices.ContainsFunc(primarySurfaces, func(p string) bool { return strings.EqualFold(p, label) })
}

func labelIndex(items []navItem, label string) int {
	return slices.IndexFunc(items, func(n navItem) bool { return strings.EqualFold(n.label(), label) })
}

// navProbe records what using one navigation control did. A control that
// replaces the view is a destination. One that only opens an overlay is a tool.
type navProbe struct {
	Label       string
	ChangesView bool
}

// extraDestinations lists the destinations beyond the primary surfaces.
func extraDestinations(probes []navProbe) []string {
	var extra []string
	for _, p := range probes {
		if p.ChangesView && !isPrimary(p.Label) && !slices.Contains(extra, p.Label) {
			extra = append(extra, p.Label)
		}
	}
	return extra
}

// viewText is the visible text of one visited view.
type viewText struct{ view, text string }

// textViolations lists the lines of every view that break the copy law.
func textViolations(views []viewText) []string {
	var found []string
	for _, v := range views {
		for _, line := range copyLawViolations(v.text) {
			if entry := v.view + ": " + line; !slices.Contains(found, entry) {
				found = append(found, entry)
			}
		}
	}
	return found
}

type blockedProbe struct {
	Count int `json:"count"`
}

func parseBlockedProbe(data []byte) (blockedProbe, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return blockedProbe{}, fmt.Errorf("blocked banner result: %w", err)
	}
	value, ok := raw["count"]
	if !ok {
		return blockedProbe{}, fmt.Errorf("blocked banner result has no count: %s", data)
	}
	var p blockedProbe
	if err := json.Unmarshal(value, &p.Count); err != nil || p.Count < 0 {
		return blockedProbe{}, fmt.Errorf("blocked banner result has an invalid count: %s", data)
	}
	return p, nil
}

func blockedBannerError(p blockedProbe) error {
	if p.Count > 0 {
		return fmt.Errorf("the Blocked banner is rendered with %d item(s) while no Blocked items are open", p.Count)
	}
	return nil
}

type overflowResult struct {
	ScrollWidth int `json:"scrollWidth"`
	InnerWidth  int `json:"innerWidth"`
}

func parseOverflow(data []byte) (overflowResult, error) {
	var r overflowResult
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("overflow result: %w", err)
	}
	if r.ScrollWidth <= 0 || r.InnerWidth <= 0 {
		return r, fmt.Errorf("overflow result has no widths: %s", data)
	}
	return r, nil
}

// overflows also compares with the device width, because a mobile browser may
// zoom out and grow innerWidth together with the content.
func (r overflowResult) overflows(device int) bool { return r.ScrollWidth > min(r.InnerWidth, device) }

// Page scripts. The navigation is every visible control of a nav or aside
// outside of the main content and of dialogs.
const (
	navElements         = `Array.from(document.querySelectorAll("nav button, nav a, aside button, aside a, [role=navigation] button, [role=navigation] a")).filter((el) => !el.closest("main, [role=dialog]") && el.getClientRects().length > 0 && getComputedStyle(el).visibility !== "hidden")`
	navScript           = navElements + `.map((el) => ({text: el.innerText || "", aria: el.getAttribute("aria-label") || "", title: el.getAttribute("title") || "", href: el.getAttribute("href") || ""}))`
	blockedBannerScript = `(() => { const el = document.querySelector("[data-blocked-banner]"); if (!el) return { count: 0 }; const items = el.querySelectorAll("[data-blocked-item]").length; return { count: Math.max(1, items) }; })()`
	bodyText            = `document.body ? document.body.innerText : ""`
	viewTitle           = `(() => { const h = document.querySelector("header h1, header h2"); return h ? h.innerText.trim() : location.pathname + " " + document.title })()`
	viewContent         = `(() => { const m = document.querySelector("main"); return !!m && (m.innerText.trim() !== "" || m.querySelector("input, textarea, button") !== null) })()`
	shellReady          = `!window.rsiStale && document.readyState === "complete" && document.body.innerText.trim() !== "" && (` + navElements + `).length > 0`
	overflowJS          = `({scrollWidth: document.documentElement.scrollWidth, innerWidth: window.innerWidth})`
)

// page is one attached browser tab.
type page struct {
	client  *cdpClient
	session string
}

func (p page) call(ctx context.Context, method string, params, result any) error {
	return p.client.call(ctx, p.session, method, params, result)
}

// eval runs a script and decodes its value into out.
func (p page) eval(ctx context.Context, script string, out any) error {
	var reply struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string       `json:"text"`
			Exception remoteObject `json:"exception"`
		} `json:"exceptionDetails"`
	}
	params := map[string]any{"expression": script, "returnByValue": true, "awaitPromise": true}
	if err := p.call(ctx, "Runtime.evaluate", params, &reply); err != nil {
		return err
	}
	if d := reply.ExceptionDetails; d != nil {
		return fmt.Errorf("page script failed: %s %s", d.Text, d.Exception.Description)
	}
	if out == nil || len(reply.Result.Value) == 0 {
		return nil
	}
	return json.Unmarshal(reply.Result.Value, out)
}

func (p page) evalString(ctx context.Context, script string) string {
	var s string
	_ = p.eval(ctx, script, &s)
	return s
}

// waitTrue polls a boolean script. Errors are retried, a navigation in flight
// destroys the script context for a moment.
func (p page) waitTrue(ctx context.Context, timeout time.Duration, script string) error {
	deadline := time.Now().Add(timeout)
	for {
		var ok bool
		err := p.eval(ctx, script, &ok)
		if err == nil && ok {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.Join(fmt.Errorf("not ready within %s", timeout), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(domPoll):
		}
	}
}

// settle waits until the visible text stops changing.
func (p page) settle(ctx context.Context) {
	deadline := time.Now().Add(domSettleLimit)
	last, since := p.evalString(ctx, bodyText), time.Now()
	for time.Now().Before(deadline) && time.Since(since) < domQuiet {
		select {
		case <-ctx.Done():
			return
		case <-time.After(domPoll):
		}
		if now := p.evalString(ctx, bodyText); now != last {
			last, since = now, time.Now()
		}
	}
}

func (p page) viewport(ctx context.Context, width, height, scale int, mobile bool) error {
	return p.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": height, "deviceScaleFactor": scale, "mobile": mobile,
	}, nil)
}

// reload loads the page again and waits for the app shell. The mark on the old
// window keeps the old document from counting as loaded.
func (p page) reload(ctx context.Context) error {
	if err := p.eval(ctx, `window.rsiStale = true`, nil); err != nil {
		return err
	}
	if err := p.call(ctx, "Page.reload", nil, nil); err != nil {
		return err
	}
	return p.waitTrue(ctx, loadTimeout, shellReady)
}

func (p page) navItems(ctx context.Context) ([]navItem, error) {
	var items []navItem
	err := p.eval(ctx, navScript, &items)
	return items, err
}

// click uses the navigation control with the label.
func (p page) click(ctx context.Context, label string) error {
	items, err := p.navItems(ctx)
	if err != nil {
		return err
	}
	i := labelIndex(items, label)
	if i < 0 {
		return fmt.Errorf("no navigation control labelled %q", label)
	}
	var clicked bool
	script := fmt.Sprintf(`(() => { const el = (%s)[%d]; if (!el) return false; el.click(); return true })()`, navElements, i)
	if err := p.eval(ctx, script, &clicked); err != nil {
		return err
	}
	if !clicked {
		return fmt.Errorf("the control %q went away before the click", label)
	}
	return nil
}

// show switches to a primary view and waits until it has rendered.
func (p page) show(ctx context.Context, name string) error {
	if err := p.click(ctx, name); err != nil {
		return err
	}
	want, _ := json.Marshal(strings.ToLower(name))
	ready := fmt.Sprintf(`%s.toLowerCase() === %s && %s`, viewTitle, want, viewContent)
	if err := p.waitTrue(ctx, viewTimeout, ready); err != nil {
		return fmt.Errorf("the %s view did not render, title is %q: %w", name, p.evalString(ctx, viewTitle), err)
	}
	p.settle(ctx)
	return nil
}

func (p page) screenshot(ctx context.Context, path string) error {
	var shot struct {
		Data []byte `json:"data"` // base64 on the wire
	}
	if err := p.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png"}, &shot); err != nil {
		return err
	}
	if len(shot.Data) == 0 {
		return errors.New("the screenshot is empty")
	}
	return os.WriteFile(path, shot.Data, 0o644)
}

// prepareProfile empties the browser profile directory. A directory that holds
// files and lacks our marker is left alone.
func prepareProfile(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) > 0 {
		if _, err := os.Stat(filepath.Join(dir, profileMarker)); err != nil {
			return fmt.Errorf("%s is not a profile made by rsi, choose another --out", dir)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, profileMarker), nil, 0o600)
}

// startChromium launches a headless browser in its own process group and
// attaches to a new page. The returned function kills the whole group.
func startChromium(ctx context.Context, bin, profile, logPath string, console *consoleLog) (page, func(), error) {
	var p page
	ports, err := freePorts(1)
	if err != nil {
		return p, nil, err
	}
	// A short temporary directory, the browser puts unix sockets into it.
	tmp, err := os.MkdirTemp("", "rsi-chrome-")
	if err != nil {
		return p, nil, err
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		os.RemoveAll(tmp)
		return p, nil, err
	}
	cmd := exec.Command(bin,
		"--headless", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--no-first-run", "--disable-background-networking", "--disable-breakpad", "--disable-crash-reporter",
		"--remote-debugging-port="+strconv.Itoa(ports[0]), "--user-data-dir="+profile, "about:blank")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "TMPDIR=" + tmp, "LANG=C.UTF-8"}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = processGrace
	if err := cmd.Start(); err != nil {
		logFile.Close()
		os.RemoveAll(tmp)
		return p, nil, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	var client *cdpClient
	stop := func() {
		if client != nil {
			// An orderly shutdown lets the browser reap its own children. A
			// killed tree stays as zombies where process 1 does not reap. The
			// context of the run may be over, so this has its own.
			closing, cancel := context.WithTimeout(context.Background(), tuiStopGrace)
			if client.call(closing, "", "Browser.close", nil, nil) == nil {
				select {
				case <-exited:
				case <-closing.Done():
				}
			}
			cancel()
			client.close()
		}
		_ = killGroup(cmd)
		<-exited
		logFile.Close()
		os.RemoveAll(tmp)
	}
	fail := func(err error) (page, func(), error) {
		stop()
		log, _ := os.ReadFile(logPath)
		return page{}, nil, fmt.Errorf("%w: %s", err, tail(strings.TrimSpace(string(log)), 600))
	}

	start, cancel := context.WithTimeout(ctx, chromeStartTimeout)
	defer cancel()
	wsURL, err := browserURL(start, net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[0])), exited)
	if err != nil {
		return fail(err)
	}
	conn, resp, err := (&websocket.Dialer{HandshakeTimeout: 10 * time.Second}).DialContext(start, wsURL, nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return fail(fmt.Errorf("connect to the browser: %w", err))
	}
	client = newCDPClient(conn, console.handle)

	var target struct {
		TargetID string `json:"targetId"`
	}
	if err := client.call(start, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &target); err != nil {
		return fail(err)
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	params := map[string]any{"targetId": target.TargetID, "flatten": true}
	if err := client.call(start, "", "Target.attachToTarget", params, &attached); err != nil {
		return fail(err)
	}
	p = page{client: client, session: attached.SessionID}
	for _, method := range []string{"Page.enable", "Runtime.enable", "Log.enable"} {
		if err := p.call(start, method, nil, nil); err != nil {
			return fail(err)
		}
	}
	return p, stop, nil
}

// browserURL polls /json/version for the browser websocket address.
func browserURL(ctx context.Context, addr string, exited <-chan struct{}) (string, error) {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/json/version", nil)
		if err != nil {
			return "", err
		}
		var version struct {
			URL string `json:"webSocketDebuggerUrl"`
		}
		if resp, err := client.Do(req); err == nil {
			err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&version)
			resp.Body.Close()
			if err != nil {
				version.URL = ""
			}
		}
		select {
		case <-exited:
			return "", errors.New("the browser exited early")
		default:
		}
		if version.URL != "" {
			return version.URL, nil
		}
		select {
		case <-ctx.Done():
			return "", errors.New("the browser did not answer /json/version in time")
		case <-time.After(domPoll):
		}
	}
}

// webRecorder collects the checks, they are reported in a fixed order.
type webRecorder struct {
	env    tuiEnv
	checks map[string]Check
	found  []Shortcoming
}

func (r *webRecorder) add(name string, took time.Duration, err error, output string) {
	check := Check{Name: name, Status: StatusPass, DurationMS: took.Milliseconds()}
	if err != nil {
		reason := strings.Join(strings.Fields(err.Error()), " ")
		output = strings.TrimSpace(output) + "\n" + reason
		check.Status = StatusFail
		severity := SeverityHigh
		if name == "copy-law" {
			severity = SeverityMedium
		}
		r.found = append(r.found, Shortcoming{
			Rule: "web-" + name, Severity: severity, Hint: webHints[name],
			Message: clipRunes(r.env.redact("Web check "+name+" failed: "+reason), 1000),
		})
	}
	check.OutputTail = tail(r.env.redact(strings.TrimSpace(output)), tailBytes)
	r.checks[name] = check
}

func (r *webRecorder) suite() Suite {
	suite := Suite{Name: "web", Status: StatusPass, Checks: []Check{}}
	for _, name := range webCheckNames {
		check, ok := r.checks[name]
		if !ok {
			check = Check{Name: name, Status: StatusSkipped, OutputTail: "not run, the app did not load"}
		}
		if check.Status == StatusFail {
			suite.Status = StatusFail
		}
		suite.Checks = append(suite.Checks, check)
	}
	return suite
}

// loadApp signs in the way the Web UI does, with the bearer token in local
// storage, and waits for the app shell.
func loadApp(ctx context.Context, p page, env tuiEnv, console *consoleLog) error {
	if err := p.viewport(ctx, desktopWidth, desktopHeight, 1, false); err != nil {
		return err
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if err := p.call(ctx, "Page.navigate", map[string]any{"url": env.url + "/"}, &nav); err != nil {
		return err
	}
	if nav.ErrorText != "" {
		return errors.New("navigation failed: " + nav.ErrorText)
	}
	origin, _ := json.Marshal(env.url)
	onOrigin := fmt.Sprintf(`location.origin === %s && document.readyState === "complete" && document.body.innerText.trim() !== ""`, origin)
	if err := p.waitTrue(ctx, loadTimeout, onOrigin); err != nil {
		return fmt.Errorf("the sign in screen did not render: %w", err)
	}
	p.settle(ctx)

	key, _ := json.Marshal(webTokenKey)
	token, _ := json.Marshal(env.token)
	if err := p.eval(ctx, fmt.Sprintf(`localStorage.setItem(%s, %s)`, key, token), nil); err != nil {
		return err
	}
	// The visit without a token is refused by design, those errors do not count.
	console.reset()
	if err := p.reload(ctx); err != nil {
		return fmt.Errorf("no app shell with visible navigation: %w", err)
	}
	p.settle(ctx)
	return nil
}

// driveWeb runs every check in a browser against a server that is already up.
func driveWeb(ctx context.Context, p page, rec *webRecorder, console *consoleLog, shots string) {
	begin := time.Now()
	err := loadApp(ctx, p, rec.env, console)
	rec.add("load", time.Since(begin), err, p.evalString(ctx, bodyText))
	addConsole := func(took time.Duration) {
		lines := console.errors()
		var err error
		if len(lines) > 0 {
			err = fmt.Errorf("%d distinct browser errors, first: %s", len(lines), lines[0])
		}
		rec.add("console", took, err, strings.Join(lines, "\n"))
	}
	if err != nil {
		addConsole(0)
		return
	}

	var texts []viewText
	visit := func(view string) {
		texts = append(texts, viewText{view, p.evalString(ctx, bodyText)})
	}
	visit("start")

	begin = time.Now()
	var notes, problems []string
	for _, name := range primarySurfaces {
		if err := p.show(ctx, name); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		visit(name)
		file := filepath.Join(shots, strings.ToLower(name)+".png")
		if err := p.screenshot(ctx, file); err != nil {
			problems = append(problems, name+" screenshot: "+err.Error())
			continue
		}
		notes = append(notes, name+" rendered, screenshot "+file)
	}
	rec.add("views", time.Since(begin), joined(problems), strings.Join(notes, "\n"))

	begin = time.Now()
	var rawBlocked json.RawMessage
	blockedErr := p.eval(ctx, blockedBannerScript, &rawBlocked)
	if blockedErr == nil {
		var probe blockedProbe
		probe, blockedErr = parseBlockedProbe(rawBlocked)
		if blockedErr == nil {
			blockedErr = blockedBannerError(probe)
		}
	}
	blockedNote := ""
	if blockedErr == nil {
		blockedNote = "no blocked items, banner absent from DOM"
	}
	rec.add("blocked", time.Since(begin), blockedErr, blockedNote)

	begin = time.Now()
	notes, problems = checkMobile(ctx, p, visit)
	rec.add("mobile", time.Since(begin), joined(problems), strings.Join(notes, "\n"))

	// The console check ends here. The probe below reloads the page often, and
	// requests cut off by a reload would be logged as errors of the app.
	addConsole(0)

	begin = time.Now()
	notes, err = checkSurfaces(ctx, p, visit)
	rec.add("one-surface", time.Since(begin), err, strings.Join(notes, "\n"))

	begin = time.Now()
	lines := textViolations(texts)
	size := 0
	for _, t := range texts {
		size += len(strings.TrimSpace(t.text))
	}
	var lawErr error
	switch {
	case size == 0:
		lawErr = errors.New("no text could be read from any view")
	case len(lines) > 0:
		lawErr = fmt.Errorf("%d lines hold a dash or ellipsis character, first: %s", len(lines), clipRunes(lines[0], 240))
	}
	note := fmt.Sprintf("scanned %d bytes of text from %d view captures", size, len(texts))
	rec.add("copy-law", time.Since(begin), lawErr, strings.Join(append([]string{note}, lines...), "\n"))
}

func checkMobile(ctx context.Context, p page, visit func(string)) (notes, problems []string) {
	if err := p.viewport(ctx, mobileWidth, mobileHeight, mobileScale, true); err != nil {
		return nil, []string{err.Error()}
	}
	p.settle(ctx)
	for _, name := range primarySurfaces {
		if err := p.show(ctx, name); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		visit("mobile " + name)
		var raw json.RawMessage
		err := p.eval(ctx, overflowJS, &raw)
		var r overflowResult
		if err == nil {
			r, err = parseOverflow(raw)
		}
		if err != nil {
			problems = append(problems, name+": "+err.Error())
			continue
		}
		note := fmt.Sprintf("%s: scrollWidth=%d innerWidth=%d", name, r.ScrollWidth, r.InnerWidth)
		notes = append(notes, note)
		if r.overflows(mobileWidth) {
			problems = append(problems, "horizontal overflow on "+note)
		}
	}
	return notes, problems
}

// checkSurfaces uses every other control of the desktop navigation, each on a
// fresh page, and reports those that lead to another view.
func checkSurfaces(ctx context.Context, p page, visit func(string)) ([]string, error) {
	if err := p.viewport(ctx, desktopWidth, desktopHeight, 1, false); err != nil {
		return nil, err
	}
	if err := p.reload(ctx); err != nil {
		return nil, err
	}
	p.settle(ctx)
	items, err := p.navItems(ctx)
	if err != nil {
		return nil, err
	}
	var labels []string
	for _, item := range items {
		if l := item.label(); !slices.Contains(labels, l) {
			labels = append(labels, l)
		}
	}
	notes := []string{"navigation labels: " + strings.Join(labels, ", ")}

	var probes []navProbe
	var problems []string
	for _, label := range labels {
		if isPrimary(label) {
			continue
		}
		if err := p.reload(ctx); err != nil {
			problems = append(problems, label+": "+err.Error())
			continue
		}
		p.settle(ctx)
		before := p.evalString(ctx, viewTitle)
		if err := p.click(ctx, label); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		p.settle(ctx)
		after := p.evalString(ctx, viewTitle)
		probe := navProbe{Label: label, ChangesView: after != "" && after != before}
		if probe.ChangesView {
			visit(label)
			notes = append(notes, fmt.Sprintf("%s leads to the view %q", label, after))
		} else {
			notes = append(notes, label+" keeps the view")
		}
		probes = append(probes, probe)
	}
	if extra := extraDestinations(probes); len(extra) > 0 {
		problems = append([]string{"top level destinations beyond the Stream: " + strings.Join(extra, ", ")}, problems...)
	}
	return notes, joined(problems)
}

// runWeb builds the server, starts it and drives the embedded Web UI in a
// headless browser.
func runWeb(ctx context.Context, opts options) (Suite, []Shortcoming) {
	// Both children have their own process groups, so they must be stopped by
	// us when the runner is asked to terminate.
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP)
	defer stopSignals()
	ctx, cancel := context.WithTimeout(ctx, webSuiteTimeout)
	defer cancel()

	rec := &webRecorder{checks: map[string]Check{}}
	setupFailed := func(reason string, err error) (Suite, []Shortcoming) {
		msg := rec.env.redact(reason + ": " + strings.Join(strings.Fields(err.Error()), " "))
		return Suite{Name: "web", Status: StatusSkipped, Reason: clipRunes(msg, 400), Checks: []Check{}}, []Shortcoming{{
			Rule: "web-setup", Severity: SeverityHigh, Message: clipRunes(msg, 1000),
			Hint: "Install Chromium or set CHROME_BIN, then build and start cmd/pantheond by hand (the UI in web/src is embedded from web/dist)",
		}}
	}

	// The browser is looked up first, a build is wasted without one.
	chrome, err := findChromium()
	if err != nil {
		return setupFailed("cannot run the Web UI", err)
	}
	shots := filepath.Join(opts.out, "web")
	if err := os.MkdirAll(shots, 0o755); err != nil {
		return setupFailed("cannot create the screenshot directory", err)
	}
	for _, name := range primarySurfaces {
		_ = os.Remove(filepath.Join(shots, strings.ToLower(name)+".png"))
	}

	env, cleanup, reason, err := startSandbox(ctx, opts, "web", "./cmd/pantheond")
	rec.env = env
	if err != nil {
		return setupFailed(reason, err)
	}
	defer cleanup()

	profile := filepath.Join(opts.out, "chrome")
	if err := prepareProfile(profile); err != nil {
		return setupFailed("cannot prepare the browser profile", err)
	}
	// The profile holds the run token. Deferred first, so it runs after the
	// browser is gone.
	defer os.RemoveAll(profile)

	console := &consoleLog{}
	p, stop, err := startChromium(ctx, chrome, profile, filepath.Join(opts.out, "web-chromium.log"), console)
	if err != nil {
		return setupFailed("Chromium did not come up", err)
	}
	defer stop()

	driveWeb(ctx, p, rec, console, shots)
	return rec.suite(), rec.found
}
