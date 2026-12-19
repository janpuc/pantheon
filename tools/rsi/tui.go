package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"
)

const (
	tuiSuiteTimeout   = 4*time.Minute + 30*time.Second
	tuiBuildTimeout   = 3 * time.Minute
	tuiServerTimeout  = 60 * time.Second
	tuiStopGrace      = 5 * time.Second
	firstFrameTimeout = 10 * time.Second
	redrawTimeout     = 3 * time.Second
	quitTimeout       = 5 * time.Second
	quietPeriod       = 400 * time.Millisecond
	settleLimit       = 4 * time.Second
	bootSettle        = 1500 * time.Millisecond
	pollEvery         = 25 * time.Millisecond
	maxCapture        = 8 << 20

	// A redraw after a key or a resize covers at least this many lines. A
	// cursor blink or a clock tick covers fewer. The quiet home screen paints
	// seven lines (header, rule, brand, hints, rule, composer, footer).
	keyRedrawLines    = 3
	resizeRedrawLines = 6
	// resizeSlack is how far the widest line may stay below the new width.
	resizeSlack = 16

	altEnter  = "\x1b[?1049h"
	altLeave  = "\x1b[?1049l"
	syncBegin = "\x1b[?2026h"

	keyHelp   = "\x1bOP" // F1
	keyPicker = "\x10"   // Ctrl+P
	keyEscape = "\x1b"
	keyQuit   = "\x04" // Ctrl+D
)

var (
	sgrRE       = regexp.MustCompile(`\x1b\[([0-9;:]*)m`)
	cursorRE    = regexp.MustCompile(`\x1b\[[0-9;]*[Hf]`)
	goroutineRE = regexp.MustCompile(`goroutine \d+ \[`)
)

// copyLawRunes are the characters that no UI string may contain.
const copyLawRunes = "\u2014\u2013\u2026"

// colorCount counts the colour selections of a terminal stream by depth.
type colorCount struct {
	truecolor, indexed, basic int
}

func (c colorCount) total() int { return c.truecolor + c.indexed + c.basic }

func (c colorCount) String() string {
	return fmt.Sprintf("truecolor=%d 256=%d basic=%d", c.truecolor, c.indexed, c.basic)
}

// countSGR walks every SGR sequence. The arguments of an extended colour are
// consumed with it, so a red channel of 31 is not mistaken for a basic colour.
func countSGR(stream string) colorCount {
	var c colorCount
	for _, m := range sgrRE.FindAllStringSubmatch(stream, -1) {
		params := strings.Split(m[1], ";")
		for i := 0; i < len(params); i++ {
			sub := strings.Split(params[i], ":")
			n, err := strconv.Atoi(sub[0])
			if err != nil {
				continue
			}
			switch {
			case n == 38 || n == 48 || n == 58:
				mode, colon := "", len(sub) > 1
				if colon {
					mode = sub[1]
				} else if i+1 < len(params) {
					mode = params[i+1]
				}
				skip := 0
				switch mode {
				case "2":
					c.truecolor++
					skip = 4
				case "5":
					c.indexed++
					skip = 2
				}
				if !colon {
					i += skip
				}
			case n >= 30 && n <= 37, n >= 40 && n <= 47, n >= 90 && n <= 97, n >= 100 && n <= 107:
				c.basic++
			}
		}
	}
	return c
}

func altScreenEntered(stream string) bool { return strings.Contains(stream, altEnter) }

// altScreenExited reports whether the stream ends outside of the alternate
// screen. Mode resets may follow the exit sequence, visible text may not.
func altScreenExited(stream string) bool {
	leave := strings.LastIndex(stream, altLeave)
	if leave < 0 || leave < strings.LastIndex(stream, altEnter) {
		return false
	}
	return strings.TrimSpace(ansi.Strip(stream[leave+len(altLeave):])) == ""
}

// findPanic returns the first line that shows a crash, or an empty string.
func findPanic(stream string) string {
	for _, line := range screenLines(stream) {
		if strings.Contains(line, "panic:") || strings.Contains(line, "Caught panic") ||
			strings.Contains(line, "runtime error") || goroutineRE.MatchString(line) ||
			strings.Contains(line, "recovered from an unexpected error") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// screenLines strips escape sequences and splits at line breaks and at cursor
// positioning, so unrelated screen regions are not joined.
func screenLines(stream string) []string {
	plain := ansi.Strip(cursorRE.ReplaceAllString(stream, "\n"))
	return strings.FieldsFunc(plain, func(r rune) bool { return r == '\n' || r == '\r' })
}

// copyLawViolations returns each distinct screen line with a forbidden
// character, in order of first appearance.
func copyLawViolations(stream string) []string {
	var found []string
	seen := map[string]bool{}
	for _, line := range screenLines(stream) {
		line = strings.Join(strings.Fields(line), " ")
		if strings.ContainsAny(line, copyLawRunes) && !seen[line] {
			seen[line] = true
			found = append(found, line)
		}
	}
	return found
}

// frameSize returns the number of non blank lines and the widest line of one
// synchronized output frame.
func frameSize(frame string) (lines, width int) {
	for _, line := range screenLines(frame) {
		if strings.TrimSpace(line) != "" {
			lines++
		}
		width = max(width, ansi.StringWidth(line))
	}
	return lines, width
}

// hasFrame reports whether any frame of the stream satisfies ok.
func hasFrame(stream string, ok func(lines, width int) bool) bool {
	return slices.ContainsFunc(strings.Split(stream, syncBegin), func(frame string) bool {
		return ok(frameSize(frame))
	})
}

// resizedTo reports whether the stream holds a redraw laid out for cols.
func resizedTo(stream string, cols int) bool {
	return hasFrame(stream, func(lines, width int) bool {
		return lines >= resizeRedrawLines && width <= cols && width >= cols-resizeSlack
	})
}

// freePorts returns n distinct loopback ports that were free a moment ago.
func freePorts(n int) ([]int, error) {
	var ports []int
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		// Held until all are chosen, so no port is handed out twice.
		defer l.Close()
		ports = append(ports, l.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

// killGroup kills a process started as the leader of its own process group.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// tuiEnv is everything the suite knows about one running server. Child
// processes get a minimal environment, so host credentials never reach them.
type tuiEnv struct {
	bin, data, url, token string
}

func (e tuiEnv) baseVars() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(e.data, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(e.data, "config"),
		"TMPDIR=" + filepath.Join(e.data, "tmp"),
		"LANG=C.UTF-8",
	}
}

func (e tuiEnv) serverVars(listen, restate string) []string {
	at := func(name string) string { return filepath.Join(e.data, name) }
	return append(e.baseVars(),
		"PANTHEON_LISTEN_ADDR="+listen,
		"PANTHEON_RESTATE_LISTEN_ADDR="+restate,
		"PANTHEON_AUTH_TOKEN="+e.token,
		"PANTHEON_DB_DRIVER=sqlite",
		"PANTHEON_DB_DSN="+at("pantheon.db"),
		"PANTHEON_ARTIFACT_DIR="+at("artifacts"),
		"PANTHEON_REPOS_DIR="+at("repos"),
		"PANTHEON_BLOBS_DIR="+at("blobs"),
		"PANTHEON_SSH_HOST_KEY_PATH="+at("ssh_host_key"),
		"PANTHEON_WORKER_DRIVER=local",
		"PANTHEON_INTERNAL_MCP_URL=http://"+listen+"/mcp",
	)
}

func (e tuiEnv) clientVars(colour []string) []string {
	vars := append(e.baseVars(), "PANTHEON_URL="+e.url, "PANTHEON_TOKEN="+e.token, "PANTHEON_HAPTICS=0")
	return append(vars, colour...)
}

// redact removes the run token and anything secret shaped from report text.
func (e tuiEnv) redact(s string) string {
	if e.token != "" {
		s = strings.ReplaceAll(s, e.token, "<token>")
	}
	return cleanProse(maskSecrets(s))
}

// startServer runs pantheond and waits until it answers. The returned function
// stops the server and its process group.
func startServer(ctx context.Context, env tuiEnv, logPath, listen, restate string) (func(), error) {
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(filepath.Join(env.bin, "pantheond"))
	cmd.Dir = env.data
	cmd.Env = env.serverVars(listen, restate)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = processGrace
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, err
	}
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	stop := func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(tuiStopGrace):
		}
		_ = killGroup(cmd)
		<-exited
		logFile.Close()
	}
	fail := func(reason string) (func(), error) {
		stop()
		log, _ := os.ReadFile(logPath)
		return nil, fmt.Errorf("%s: %s", reason, tail(strings.TrimSpace(string(log)), 600))
	}

	ctx, cancel := context.WithTimeout(ctx, tuiServerTimeout)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, env.url+"/api/v1/status", nil)
		if err != nil {
			return fail(err.Error())
		}
		req.Header.Set("Authorization", "Bearer "+env.token)
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		// An answer only counts while our own process is alive. Another server
		// may have taken the port.
		select {
		case <-exited:
			return fail(fmt.Sprintf("pantheond exited early (%v)", waitErr))
		default:
		}
		if err == nil && resp.StatusCode == http.StatusOK {
			return stop, nil
		}
		select {
		case <-ctx.Done():
			return fail("pantheond did not answer /api/v1/status with 200 in time")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// ptySession is one TUI process attached to a real pseudo terminal.
type ptySession struct {
	ctx     context.Context
	cmd     *exec.Cmd
	term    *os.File
	started time.Time
	exited  chan struct{} // closed once waitErr is set
	drained chan struct{} // closed once the terminal reached end of file
	waitErr error

	mu   sync.Mutex
	out  []byte
	last time.Time
}

func startPTY(ctx context.Context, cmd *exec.Cmd, cols, rows uint16) (*ptySession, error) {
	s := &ptySession{ctx: ctx, cmd: cmd, started: time.Now(), last: time.Now(), exited: make(chan struct{}), drained: make(chan struct{})}
	// The pty package starts the child in a new session, which also makes it
	// the leader of its own process group.
	term, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return nil, err
	}
	s.term = term
	go func() {
		defer close(s.drained)
		buf := make([]byte, 32<<10)
		for {
			n, err := term.Read(buf)
			s.mu.Lock()
			if n > 0 && len(s.out) < maxCapture {
				s.out = append(s.out, buf[:n]...)
				s.last = time.Now()
			}
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() {
		s.waitErr = cmd.Wait()
		close(s.exited)
	}()
	return s, nil
}

// since returns the output written after the first mark bytes.
func (s *ptySession) since(mark int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.out[min(mark, len(s.out)):])
}

func (s *ptySession) mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.out)
}

// waitFor polls the output after mark until ok accepts it.
func (s *ptySession) waitFor(mark int, timeout time.Duration, ok func(string) bool) error {
	deadline := time.Now().Add(timeout)
	for {
		if ok(s.since(mark)) {
			return nil
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-s.drained:
			if ok(s.since(mark)) {
				return nil
			}
			return errors.New("the TUI closed the terminal")
		case <-time.After(pollEvery):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("nothing matched within %s", timeout)
		}
	}
}

// settle waits until the output pauses, so later output can be attributed to
// the next input. An animated screen is given up on after settleLimit.
func (s *ptySession) settle() {
	deadline := time.Now().Add(settleLimit)
	for time.Now().Before(deadline) && s.ctx.Err() == nil {
		s.mu.Lock()
		idle := time.Since(s.last)
		s.mu.Unlock()
		if idle >= quietPeriod {
			return
		}
		time.Sleep(pollEvery)
	}
}

// send writes keys and restarts the quiet timer, so a following settle always
// pauses. Without the pause a lone Escape and the next key arrive in one read
// and the TUI takes them for an Alt chord.
func (s *ptySession) send(keys string) error {
	s.mu.Lock()
	s.last = time.Now()
	s.mu.Unlock()
	_, err := s.term.WriteString(keys)
	return err
}

func (s *ptySession) close() {
	_ = killGroup(s.cmd)
	<-s.exited
	select {
	case <-s.drained:
	case <-time.After(tuiStopGrace):
	}
	s.term.Close()
}

func (s *ptySession) firstFrame() error {
	err := s.waitFor(0, firstFrameTimeout-time.Since(s.started), func(out string) bool {
		_, after, found := strings.Cut(out, altEnter)
		return found && strings.TrimSpace(ansi.Strip(after)) != ""
	})
	if err != nil && !altScreenEntered(s.since(0)) {
		return fmt.Errorf("alternate screen was not entered: %w", err)
	}
	if err != nil {
		return fmt.Errorf("no visible frame: %w", err)
	}
	return nil
}

func (s *ptySession) resize() error {
	var problems []string
	for _, size := range []pty.Winsize{{Cols: 80, Rows: 24}, {Cols: 140, Rows: 40}} {
		s.settle()
		mark := s.mark()
		if err := pty.Setsize(s.term, &size); err != nil {
			return fmt.Errorf("set terminal size: %w", err)
		}
		cols := int(size.Cols)
		if err := s.waitFor(mark, redrawTimeout, func(out string) bool { return resizedTo(out, cols) }); err != nil {
			problems = append(problems, fmt.Sprintf("no redraw for %dx%d: %v", size.Cols, size.Rows, err))
		}
	}
	return joined(problems)
}

func (s *ptySession) keys() error {
	var problems []string
	// The Stream is the only surface, so the keys open and close overlays over it.
	for _, k := range []struct{ name, seq string }{{"picker (Ctrl+P)", keyPicker}, {"close (Esc)", keyEscape}, {"help (F1)", keyHelp}} {
		s.settle()
		mark := s.mark()
		err := s.send(k.seq)
		if err == nil {
			err = s.waitFor(mark, redrawTimeout, func(out string) bool {
				return hasFrame(out, func(lines, _ int) bool { return lines >= keyRedrawLines })
			})
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s drew no new frame: %v", k.name, err))
		}
	}
	s.settle()
	if line := findPanic(s.since(0)); line != "" {
		problems = append(problems, "crash output: "+line)
	}
	return joined(problems)
}

func (s *ptySession) quit() error {
	// Close the help overlay first, the quit key is ignored while it is open.
	if err := s.send(keyEscape); err != nil {
		return fmt.Errorf("the TUI was gone before the quit key: %w", err)
	}
	s.settle()
	select {
	case <-s.exited:
		return fmt.Errorf("the TUI exited before the quit key (%v)", s.waitErr)
	default:
	}
	if err := s.send(keyQuit); err != nil {
		return fmt.Errorf("send quit key: %w", err)
	}
	select {
	case <-s.exited:
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-time.After(quitTimeout):
		return fmt.Errorf("still running %s after Ctrl+D", quitTimeout)
	}
	select {
	case <-s.drained:
	case <-time.After(tuiStopGrace):
		return errors.New("the terminal stayed open after exit")
	}
	if s.waitErr != nil {
		return fmt.Errorf("exit was not clean: %w", s.waitErr)
	}
	if !altScreenExited(s.since(0)) {
		return errors.New("the stream does not end with the alternate screen exit sequence")
	}
	return nil
}

func joined(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, ", "))
}

var tuiHints = map[string]string{
	"first-frame":      "Check start up in internal/tui (app.go, RunWithConfig)",
	"resize":           "Check window size handling in internal/tui (termcaps.go, app.go)",
	"keys":             "Check key handling and overlays in internal/tui (keys.go)",
	"quit":             "Check the quit path in internal/tui (keys.go, app.go)",
	"copy-law":         "Replace the forbidden characters in the UI strings of internal/tui",
	"colour-downgrade": "Check colour profile handling in internal/tui (termcaps.go, theme.go)",
}

// tuiRecorder collects the checks of the suite and their shortcomings.
type tuiRecorder struct {
	env   tuiEnv
	suite Suite
	found []Shortcoming
}

func (r *tuiRecorder) add(name string, took time.Duration, err error, output string) {
	check := Check{Name: name, Status: StatusPass, DurationMS: took.Milliseconds()}
	if err != nil {
		output = strings.TrimSpace(output) + "\n" + err.Error()
		check.Status, r.suite.Status = StatusFail, StatusFail
		r.found = append(r.found, Shortcoming{
			Rule: "tui-" + name, Severity: SeverityHigh, Hint: tuiHints[name],
			Message: r.env.redact("TUI check " + name + " failed: " + err.Error()),
		})
	}
	check.OutputTail = tail(r.env.redact(strings.TrimSpace(output)), tailBytes)
	r.suite.Checks = append(r.suite.Checks, check)
}

func (r *tuiRecorder) skip(name, reason string) {
	r.suite.Checks = append(r.suite.Checks, Check{Name: name, Status: StatusSkipped, OutputTail: reason})
}

func plainText(stream string) string { return strings.Join(screenLines(stream), "\n") }

// driveTUI runs every check against a server that is already up.
func driveTUI(ctx context.Context, rec *tuiRecorder) {
	env := rec.env
	var streams []string
	launch := func(colour ...string) (*ptySession, error) {
		cmd := exec.Command(filepath.Join(env.bin, "pantheon"))
		cmd.Dir = env.data
		cmd.Env = env.clientVars(colour)
		return startPTY(ctx, cmd, 120, 36)
	}
	truecolor := []string{"TERM=xterm-256color", "COLORTERM=truecolor"}

	// One session carries the interactive checks in order.
	begin := time.Now()
	session, err := launch(truecolor...)
	if err == nil {
		defer session.close()
		err = session.firstFrame()
	}
	var output string
	if session != nil {
		output = plainText(session.since(0))
	}
	rec.add("first-frame", time.Since(begin), err, output)

	steps := []struct {
		name string
		run  func(*ptySession) error
	}{{"resize", (*ptySession).resize}, {"keys", (*ptySession).keys}, {"quit", (*ptySession).quit}}
	for _, step := range steps {
		if err != nil {
			rec.skip(step.name, "not run, there was no first frame")
			continue
		}
		begin := time.Now()
		mark := session.mark()
		stepErr := step.run(session)
		rec.add(step.name, time.Since(begin), stepErr, plainText(session.since(mark)))
	}
	if session != nil {
		streams = append(streams, session.since(0))
	}

	// Colour depth runs, each a fresh first frame.
	begin = time.Now()
	runs := []struct {
		name string
		vars []string
		bad  func(colorCount) bool
	}{
		{"truecolor", truecolor, func(colorCount) bool { return false }},
		{"256 colour", []string{"TERM=xterm-256color"}, func(c colorCount) bool { return c.truecolor > 0 }},
		{"NO_COLOR", append(slices.Clone(truecolor), "NO_COLOR=1"), func(c colorCount) bool { return c.total() > 0 }},
	}
	var counts, problems []string
	for _, run := range runs {
		s, err := launch(run.vars...)
		if err != nil {
			problems = append(problems, run.name+" run did not start: "+err.Error())
			continue
		}
		err = s.firstFrame()
		if err == nil {
			// Let the boot splash give way to the main screen before counting.
			select {
			case <-time.After(bootSettle):
			case <-ctx.Done():
			}
			s.settle()
		}
		stream := s.since(0)
		s.close()
		streams = append(streams, stream)
		count := countSGR(stream)
		counts = append(counts, run.name+": "+count.String())
		if err != nil {
			problems = append(problems, run.name+" run: "+err.Error())
		} else if run.bad(count) {
			problems = append(problems, run.name+" run emitted "+count.String())
		}
	}
	rec.add("colour-downgrade", time.Since(begin), joined(problems), strings.Join(counts, "\n"))

	begin = time.Now()
	var lines []string
	text := 0
	for _, stream := range streams {
		text += len(strings.TrimSpace(plainText(stream)))
		for _, line := range copyLawViolations(stream) {
			if !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
	}
	if text == 0 {
		rec.skip("copy-law", "not run, no text was drawn")
		return
	}
	var lawErr error
	if len(lines) > 0 {
		shown := lines[:min(len(lines), 3)]
		lawErr = fmt.Errorf("%d screen lines hold a dash or ellipsis character, first: %s", len(lines), clipRunes(strings.Join(shown, " / "), 240))
	}
	note := fmt.Sprintf("scanned %d bytes of screen text", text)
	rec.add("copy-law", time.Since(begin), lawErr, strings.Join(append([]string{note}, lines...), "\n"))
}

// runTUI builds both binaries, starts a throwaway server and drives the TUI.
func runTUI(ctx context.Context, opts options) (Suite, []Shortcoming) {
	// The server has its own process group, so it must be stopped by us when
	// the runner is asked to terminate.
	ctx, stopSignals := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP)
	defer stopSignals()
	ctx, cancel := context.WithTimeout(ctx, tuiSuiteTimeout)
	defer cancel()

	rec := &tuiRecorder{suite: Suite{Name: "tui", Status: StatusPass, Checks: []Check{}}}
	setupFailed := func(reason string, err error) (Suite, []Shortcoming) {
		msg := rec.env.redact(reason + ": " + strings.Join(strings.Fields(err.Error()), " "))
		rec.suite.Status, rec.suite.Reason = StatusSkipped, clipRunes(msg, 400)
		return rec.suite, []Shortcoming{{
			Rule: "tui-setup", Severity: SeverityHigh, Message: clipRunes(msg, 1000),
			Hint: "Build and start cmd/pantheond and cmd/pantheon by hand and fix the first error",
		}}
	}

	env, cleanup, reason, err := startSandbox(ctx, opts, "tui", "./cmd/pantheond", "./cmd/pantheon")
	rec.env = env
	if err != nil {
		return setupFailed(reason, err)
	}
	defer cleanup()

	driveTUI(ctx, rec)
	return rec.suite, rec.found
}

// startSandbox builds pkgs and starts pantheond on loopback with a throwaway
// data directory and a random token. The name prefixes the data directory and
// the server log. The environment is returned on failure too, so the caller
// can redact with it. A failure comes with a short reason. On success the
// caller must run cleanup.
func startSandbox(ctx context.Context, opts options, name string, pkgs ...string) (env tuiEnv, cleanup func(), reason string, err error) {
	bin := filepath.Join(opts.out, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return env, nil, "cannot create the binary directory", err
	}
	if out, err := buildBinaries(ctx, opts.repo, bin, pkgs...); err != nil {
		return env, nil, "cannot build the binaries", fmt.Errorf("%w: %s", err, tail(out, 800))
	}

	data, err := os.MkdirTemp(opts.out, name+"-data-")
	if err != nil {
		return env, nil, "cannot create the data directory", err
	}
	started := false
	defer func() {
		if !started {
			os.RemoveAll(data)
		}
	}()
	for _, dir := range []string{"home", "config", "tmp"} {
		if err := os.Mkdir(filepath.Join(data, dir), 0o700); err != nil {
			return env, nil, "cannot create the data directory", err
		}
	}

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return env, nil, "cannot generate a token", err
	}
	bearer := hex.EncodeToString(raw)
	ports, err := freePorts(2)
	if err != nil {
		return env, nil, "cannot find a free port", err
	}
	listen := net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[0]))
	restate := net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[1]))
	env = tuiEnv{bin: bin, data: data, url: "http://" + listen, token: bearer}

	stop, err := startServer(ctx, env, filepath.Join(opts.out, name+"-server.log"), listen, restate)
	if err != nil {
		return env, nil, "server did not come up", err
	}
	started = true
	return env, func() {
		stop()
		os.RemoveAll(data)
	}, "", nil
}

// buildBinaries compiles pkgs into dir. The build runs in its own process
// group, so a timeout also stops the compilers.
func buildBinaries(ctx context.Context, repo, dir string, pkgs ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, tuiBuildTimeout)
	defer cancel()
	args := append([]string{"build", "-o", dir + string(os.PathSeparator)}, pkgs...)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = repo
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = processGrace
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s", tuiBuildTimeout)
	}
	return string(out), err
}
