package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeConn hands written requests to the test and feeds it replies.
type fakeConn struct {
	sent   chan []byte
	recv   chan string
	closed chan struct{}
}

func newFakeConn() *fakeConn {
	return &fakeConn{sent: make(chan []byte, 8), recv: make(chan string, 8), closed: make(chan struct{})}
}

func (f *fakeConn) ReadMessage() (int, []byte, error) {
	select {
	case m := <-f.recv:
		return 1, []byte(m), nil
	case <-f.closed:
		return 0, nil, io.EOF
	}
}

func (f *fakeConn) WriteMessage(_ int, data []byte) error {
	f.sent <- data
	return nil
}

func (f *fakeConn) Close() error {
	close(f.closed)
	return nil
}

func TestCDPEncodingAndMatching(t *testing.T) {
	conn := newFakeConn()
	c := newCDPClient(conn, nil)
	defer c.close()

	type answer struct {
		N int `json:"n"`
	}
	results := make(chan answer, 2)
	ask := func(session string, params any) {
		var a answer
		if err := c.call(context.Background(), session, "A.b", params, &a); err != nil {
			t.Error(err)
		}
		results <- a
	}
	go ask("", nil)
	if got, want := string(<-conn.sent), `{"id":1,"method":"A.b"}`; got != want {
		t.Errorf("request = %s", got)
	}
	go ask("s1", map[string]any{"x": 1})
	if got, want := string(<-conn.sent), `{"id":2,"sessionId":"s1","method":"A.b","params":{"x":1}}`; got != want {
		t.Errorf("request = %s", got)
	}

	// Replies arrive out of order, with junk and a stranger in between.
	conn.recv <- `not json`
	conn.recv <- `{"id":99,"result":{"n":99}}`
	conn.recv <- `{"id":2,"result":{"n":20}}`
	if a := <-results; a.N != 20 {
		t.Errorf("second call got %d", a.N)
	}
	conn.recv <- `{"id":1,"result":{"n":10}}`
	if a := <-results; a.N != 10 {
		t.Errorf("first call got %d", a.N)
	}
}

func TestCDPErrorsAndEvents(t *testing.T) {
	conn := newFakeConn()
	events := make(chan string, 1)
	c := newCDPClient(conn, func(method string, params json.RawMessage) { events <- method + " " + string(params) })

	conn.recv <- `{"method":"Page.loaded","params":{"a":1},"sessionId":"s1"}`
	if got := <-events; got != `Page.loaded {"a":1}` {
		t.Errorf("event = %s", got)
	}

	done := make(chan error)
	go func() { done <- c.call(context.Background(), "", "A.b", nil, nil) }()
	<-conn.sent
	conn.recv <- `{"id":1,"error":{"code":-32000,"message":"nope"}}`
	if err := <-done; err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("protocol error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.call(ctx, "", "A.b", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled call = %v", err)
	}
	<-conn.sent

	go func() { done <- c.call(context.Background(), "", "A.b", nil, nil) }()
	<-conn.sent
	c.close()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "connection closed") {
		t.Errorf("closed connection = %v", err)
	}
	if len(c.pending) != 0 {
		t.Errorf("pending = %v", c.pending)
	}
}

func TestConsoleLog(t *testing.T) {
	var l consoleLog
	for _, e := range [][2]string{
		{"Runtime.exceptionThrown", `{"exceptionDetails":{"text":"Uncaught","exception":{"description":"Error: boom"}}}`},
		{"Runtime.consoleAPICalled", `{"type":"error","args":[{"value":"refresh failed:"},{"description":"TypeError: x"}]}`},
		{"Runtime.consoleAPICalled", `{"type":"log","args":[{"value":"fine"}]}`},
		{"Log.entryAdded", `{"entry":{"level":"error","source":"network","text":"404","url":"http://h/a"}}`},
		{"Log.entryAdded", `{"entry":{"level":"error","source":"network","text":"404","url":"http://h/a"}}`},
		{"Log.entryAdded", `{"entry":{"level":"warning","text":"meh"}}`},
		{"Page.loadEventFired", `{}`},
	} {
		l.handle(e[0], json.RawMessage(e[1]))
	}
	want := []string{
		"exception: Uncaught Error: boom",
		"console.error: refresh failed: TypeError: x",
		"log network: 404 http://h/a (2 times)",
	}
	if got := l.errors(); !slices.Equal(got, want) {
		t.Errorf("errors = %q", got)
	}
	l.reset()
	if got := l.errors(); len(got) != 0 {
		t.Errorf("after reset = %q", got)
	}
}

func TestFindChromium(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("CHROME_BIN", "")
	if path, err := findChromium(); err == nil {
		t.Fatalf("found %s on an empty PATH", path)
	}
	add := func(name string) string {
		full := filepath.Join(dir, name)
		if err := os.WriteFile(full, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return full
	}
	expect := func(want string) {
		t.Helper()
		if got, err := findChromium(); err != nil || got != want {
			t.Errorf("findChromium = %q %v, want %q", got, err, want)
		}
	}
	expect(add("google-chrome"))
	expect(add("chromium"))
	expect(add("chromium-browser"))
	custom := add("my-browser")
	t.Setenv("CHROME_BIN", custom)
	expect(custom)
	t.Setenv("CHROME_BIN", filepath.Join(dir, "missing"))
	expect(filepath.Join(dir, "chromium-browser"))
}

func TestNavLabels(t *testing.T) {
	for _, tc := range []struct {
		item navItem
		want string
	}{
		{navItem{Text: "Stream", Title: "Stream (1)"}, "Stream"},
		{navItem{Text: "\n3\nForge\n"}, "Forge"},
		{navItem{Text: "Settings\nCmd+K"}, "Settings"},
		{navItem{Title: "Command Palette (Cmd/Ctrl+K)"}, "Command Palette"},
		{navItem{Aria: "Controls", Title: "Other"}, "Controls"},
		{navItem{Text: "7"}, "(unlabelled)"},
	} {
		if got := tc.item.label(); got != tc.want {
			t.Errorf("label(%+v) = %q, want %q", tc.item, got, tc.want)
		}
	}
}

func TestExtraDestinations(t *testing.T) {
	got := extraDestinations([]navProbe{
		{"Stream", true}, {"forge", true}, {"Spaces", true}, {"Brain", false}, {"Spaces", true}, {"Inbox", true}, {"History", false},
	})
	if want := []string{"forge", "Spaces", "Inbox"}; !slices.Equal(got, want) {
		t.Errorf("extra = %v", got)
	}
	if got := extraDestinations([]navProbe{{"Stream", true}, {"Settings", false}}); len(got) != 0 {
		t.Errorf("extra = %v", got)
	}
}

func TestTextViolations(t *testing.T) {
	got := textViolations([]viewText{
		{"Stream", "fine - text\nwait" + ellipsis + "\n  a " + emDash + "   b\nwait" + ellipsis},
		{"Forge", "1 " + enDash + " 2\nplain"},
	})
	want := []string{"Stream: wait" + ellipsis, "Stream: a " + emDash + " b", "Forge: 1 " + enDash + " 2"}
	if !slices.Equal(got, want) {
		t.Errorf("violations = %q", got)
	}
}

func TestBlockedProbe(t *testing.T) {
	p, err := parseBlockedProbe([]byte(`{"count":0}`))
	if err != nil || blockedBannerError(p) != nil {
		t.Errorf("empty blocked probe = %+v %v", p, err)
	}
	p, err = parseBlockedProbe([]byte(`{"count":2}`))
	if err != nil || blockedBannerError(p) == nil {
		t.Errorf("rendered blocked probe = %+v %v", p, err)
	}
	for _, body := range []string{``, `null`, `{}`, `{"count":"x"}`, `{"count":-1}`} {
		if _, err := parseBlockedProbe([]byte(body)); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
}

func TestParseOverflow(t *testing.T) {
	r, err := parseOverflow([]byte(`{"scrollWidth":390,"innerWidth":390}`))
	if err != nil || r.overflows(mobileWidth) {
		t.Errorf("fitting page = %+v %v", r, err)
	}
	for _, body := range []string{`{"scrollWidth":512,"innerWidth":390}`, `{"scrollWidth":512,"innerWidth":512}`} {
		if r, err = parseOverflow([]byte(body)); err != nil || !r.overflows(mobileWidth) {
			t.Errorf("%s = %+v %v", body, r, err)
		}
	}
	for _, body := range []string{``, `null`, `{}`, `"x"`} {
		if _, err := parseOverflow([]byte(body)); err == nil {
			t.Errorf("%q was accepted", body)
		}
	}
}

func TestWebRecorder(t *testing.T) {
	rec := &webRecorder{env: tuiEnv{token: "run-token-value"}, checks: map[string]Check{}}
	rec.add("copy-law", time.Millisecond, errors.New("bad "+ellipsis), "run-token-value")
	rec.add("load", time.Millisecond, nil, "ok")
	suite := rec.suite()
	var names []string
	for _, c := range suite.Checks {
		names = append(names, c.Name)
	}
	if suite.Status != StatusFail || !slices.Equal(names, webCheckNames) || suite.Checks[1].Status != StatusSkipped {
		t.Errorf("suite = %+v", suite)
	}
	if strings.Contains(suite.Checks[5].OutputTail, "run-token-value") {
		t.Errorf("token leaked: %q", suite.Checks[5].OutputTail)
	}
	if len(rec.found) != 1 || rec.found[0].Rule != "web-copy-law" || rec.found[0].Severity != SeverityMedium ||
		strings.Contains(rec.found[0].Message, ellipsis) || !strings.Contains(rec.found[0].Hint, "web/src") {
		t.Errorf("found = %+v", rec.found)
	}
}

func TestPrepareProfileKeepsForeignDirectories(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chrome")
	for range 2 {
		if err := prepareProfile(dir); err != nil {
			t.Fatal(err)
		}
	}
	foreign := t.TempDir()
	keep := filepath.Join(foreign, "Cookies")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareProfile(foreign); err == nil {
		t.Error("a foreign directory was accepted")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the foreign file is gone: %v", err)
	}
}

func TestWebTokenKeyMatchesAPI(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "api.ts"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`TOKEN_KEY = "([^"]+)"`).FindSubmatch(data)
	if m == nil || string(m[1]) != webTokenKey {
		t.Errorf("web/src/api.ts has token key %q, the suite uses %q", m, webTokenKey)
	}
}

// TestWebSuiteE2E needs a browser and builds the server.
func TestWebSuiteE2E(t *testing.T) {
	if os.Getenv("RSI_WEB_E2E") != "1" {
		t.Skip("set RSI_WEB_E2E=1 to drive a real browser")
	}
	repo, err := findRepo(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	suite, found := runWeb(context.Background(), options{repo: repo, out: t.TempDir()})
	for _, c := range suite.Checks {
		t.Logf("%s %s (%d ms)\n%s", c.Name, c.Status, c.DurationMS, c.OutputTail)
	}
	if suite.Status == StatusSkipped {
		t.Fatalf("suite did not run: %+v", found)
	}
}
