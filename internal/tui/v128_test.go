package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/codemode"
)

func TestAnimTickDeduplicationStaleGenCalmBeamAndPickerDamper(t *testing.T) {
	m := NewModel(nil, "")
	m.streaming = true

	// 1. ensureAnimTick deduplicates 12 concurrent callers into strictly 1 active tick loop.
	firstCmd := m.ensureAnimTick()
	if firstCmd == nil || !m.tickActive || m.tickGen != 1 {
		t.Fatalf("first ensureAnimTick must start gen=1 tick loop, got cmd=%v active=%v gen=%d", firstCmd != nil, m.tickActive, m.tickGen)
	}
	for i := 0; i < 11; i++ {
		if dup := m.ensureAnimTick(); dup != nil {
			t.Fatalf("call #%d to ensureAnimTick while tickActive=true must return nil, got non-nil cmd", i+2)
		}
	}

	// 2. Stale tickMsg (gen != m.tickGen) is discarded with zero frame advance.
	updated, staleCmd := m.Update(tickMsg{gen: 0, at: time.Now()})
	m = updated.(Model)
	if staleCmd != nil || m.animFrame != 0 {
		t.Fatalf("stale tickMsg must be ignored: cmd=%v animFrame=%d", staleCmd != nil, m.animFrame)
	}

	// 3. Matching tickMsg advances animFrame by 1 and continues ticking while streaming.
	updated, nextCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	m = updated.(Model)
	if nextCmd == nil || m.animFrame != 1 {
		t.Fatalf("active tickMsg must advance animFrame to 1 and return next tick, got cmd=%v frame=%d", nextCmd != nil, m.animFrame)
	}

	// 4. Stopping all activity cleanly stops ticking (tickActive=false, cmd=nil).
	m.streaming = false
	m.items = []ChatItem{{Role: "user", Text: "done"}}
	updated, idleCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	m = updated.(Model)
	if idleCmd != nil || m.tickActive {
		t.Fatalf("idle tickMsg must stop ticking: cmd=%v tickActive=%v", idleCmd != nil, m.tickActive)
	}

	// 5. Calm beam advances 1 column (rune) per frame (not 2).
	th := DefaultTheme()
	s1 := []rune(stripOSCAndCSI(th.renderShimmerSpan(40, 12, th.Accent)))
	s2 := []rune(stripOSCAndCSI(th.renderShimmerSpan(40, 13, th.Accent)))
	runeIdx := func(rs []rune, target rune) int {
		for i, r := range rs {
			if r == target {
				return i
			}
		}
		return -1
	}
	idx1 := runeIdx(s1, '━')
	idx2 := runeIdx(s2, '━')
	if idx1 < 0 || idx2 < 0 || idx2-idx1 != 1 {
		t.Fatalf("expected calm shimmer beam to advance 1 col per frame, got idx1=%d idx2=%d", idx1, idx2)
	}

	// 6. Picker wheel damper drops <45ms bursts on Ctrl+K Picker and inline / picker.
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	m.nowFn = func() time.Time { return now }
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	m.palette = PaletteState{
		Open: true,
		Items: []PaletteItem{
			{Group: "Model", Label: "m1"},
			{Group: "Model", Label: "m2"},
			{Group: "Model", Label: "m3"},
			{Group: "Model", Label: "m4"},
		},
	}
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 1 {
		t.Fatalf("expected first wheel down to move cursor to 1, got %d", m.palette.Cursor)
	}
	// Rapid 10ms inertial burst must be damped.
	now = now.Add(10 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 1 {
		t.Fatalf("expected 10ms wheel burst to be damped at cursor 1, got %d", m.palette.Cursor)
	}
	// After 50ms (>=45ms), next step succeeds.
	now = now.Add(50 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 2 {
		t.Fatalf("expected >=45ms wheel step to advance cursor to 2, got %d", m.palette.Cursor)
	}
}

func TestBatchReadBatchWriteAndFastAgentExec(t *testing.T) {
	dir := t.TempDir()
	client := NewLocalBridgeClient("http://127.0.0.1:8080", "tok", dir, nil)
	ctx := context.Background()

	// 1. batchWrite writes 3 files atomically in one RPC call and emits one concise event.
	writeResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "bw-1",
		Method: "batchWrite",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "go.mod", "content": "module example.com/todo\n\ngo 1.24\n"},
				map[string]any{"path": "cmd/todo/main.go", "content": "package main\nfunc main() {}\n"},
				map[string]any{"path": "README.md", "content": "# Todo\n"},
			},
		},
	})
	if !writeResp.OK {
		t.Fatalf("batchWrite failed: %s", writeResp.Error)
	}
	resMap := writeResp.Result.(map[string]any)
	if resMap["count"] != 3 {
		t.Fatalf("expected count=3, got %+v", resMap)
	}
	select {
	case ev := <-client.Events:
		if !strings.HasPrefix(ev.WriteNotice, "Updated 3 files") || len(ev.WrittenFiles) != 3 {
			t.Fatalf("unexpected batchWrite event: %+v", ev)
		}
	default:
		t.Fatalf("expected concise batchWrite bridge event")
	}

	// 2. batchRead reads all 3 files in one RPC call.
	readResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "br-1",
		Method: "batchRead",
		Args: map[string]any{
			"paths": []any{"go.mod", "cmd/todo/main.go", "README.md"},
		},
	})
	if !readResp.OK {
		t.Fatalf("batchRead failed: %s", readResp.Error)
	}
	readMap := readResp.Result.(map[string]any)
	if readMap["read_count"] != 3 || readMap["error_count"] != 0 {
		t.Fatalf("unexpected batchRead counts: %+v", readMap)
	}

	// 3. expected_sha256 conflict check rejects stale write cleanly.
	conflictResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "bw-conflict",
		Method: "batchWrite",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "README.md", "content": "# Changed\n", "expected_sha256": "deadbeef"},
			},
		},
	})
	if conflictResp.OK || !strings.Contains(conflictResp.Error, "conflict:") {
		t.Fatalf("expected sha256 conflict error, got %+v", conflictResp)
	}

	// 4. Revert restores newly created file cleanly.
	if _, err := client.RevertFile("README.md"); err != nil {
		t.Fatalf("RevertFile README.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.md")); !os.IsNotExist(err) {
		t.Fatalf("expected reverted new file README.md to be removed, stat err=%v", err)
	}

	// 5. Fast non-interactive agent local.exec executes POSIX sh directly over pipes quickly.
	execStart := time.Now()
	execResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "ex-1",
		Method: "exec",
		Args:   map[string]any{"cmd": "printf 'fast-posix' && test -f go.mod"},
	})
	elapsed := time.Since(execStart)
	if !execResp.OK {
		t.Fatalf("agent exec failed: %s", execResp.Error)
	}
	execMap := execResp.Result.(map[string]any)
	if execMap["exit_code"] != 0 || execMap["stdout"] != "fast-posix" {
		t.Fatalf("unexpected agent exec result: %+v", execMap)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast non-interactive agent exec, took %s", elapsed)
	}
}

func TestLiveStreamLocalWritesNoSystemSplitNoStuckSpinnersAndCleanNotice(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	m.streaming = true
	m.items = []ChatItem{
		{Role: "user", Text: "Build todo-go"},
		{Role: "assistant", Streaming: true, StartedAt: time.Now()},
	}

	// 1. Live tool_start for writeFile + internal ACP update_steps (which must be filtered out!).
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-1",
		ToolName:   "execute_code",
		ToolArgs:   `{"code":"local.writeFile('go.mod', 'module todo')"}`,
	}})
	m = updated.(Model)

	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-internal",
		ToolName:   "Run update steps",
		ToolArgs:   `{}`,
	}})
	m = updated.(Model)

	// 2. Mid-stream bridge write notice arrives BEFORE tool_result: must NOT split m.items with a system item!
	updated, _ = m.Update(bridgeEventMsg{ev: LocalBridgeEvent{
		WriteNotice: "Updated 3 files (+120 -0)",
		WrittenFiles: []LocalWriteSummary{
			{Path: "go.mod", Added: 3, Removed: 0},
			{Path: "cmd/todo/main.go", Added: 80, Removed: 0},
			{Path: "cmd/todo/main_test.go", Added: 37, Removed: 0},
		},
	}})
	m = updated.(Model)

	if len(m.items) != 2 {
		t.Fatalf("mid-stream write notice must NOT append system ChatItem into m.items, got len=%d (%+v)", len(m.items), m.items)
	}
	for _, it := range m.items {
		if it.Role == "system" {
			t.Fatalf("unexpected system ChatItem during live stream: %+v", it)
		}
	}

	// 3. tool_result arrives for tc-1 and matches cleanly without leaving tc-1 stuck spinning.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_result",
		ToolCallID: "tc-1",
		ToolName:   "execute_code",
		ToolResult: `{"ok":true}`,
	}})
	m = updated.(Model)

	asst := m.items[1]
	if len(asst.ToolTraces) != 1 {
		t.Fatalf("expected strictly 1 visible tool trace (update_steps filtered out), got %+v", asst.ToolTraces)
	}
	if asst.ToolTraces[0].Output == "" || asst.ToolTraces[0].DurationMs <= 0 {
		t.Fatalf("expected tc-1 finalized cleanly with output and frozen duration, got %+v", asst.ToolTraces[0])
	}
	if len(asst.LocalWrites) != 3 {
		t.Fatalf("expected 3 local write summaries attached to streaming assistant item, got %+v", asst.LocalWrites)
	}

	vp := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vp, "Wrote 3 files (+120 -0)") {
		t.Fatalf("expected consolidated write summary inside assistant turn, got:\n%s", vp)
	}
	if strings.Contains(strings.ToLower(vp), "update steps") {
		t.Fatalf("internal update_steps row must not render in viewport, got:\n%s", vp)
	}

	// 4. Concise top-bar notice leaves comfortable breathing gap before ^K Picker.
	topL, topR, _ := m.topBarLayout(110)
	plainTopR := stripOSCAndCSI(topR)
	if !strings.Contains(plainTopR, "Updated 3 files (+120 -0)   ^K Picker") {
		t.Fatalf("expected concise top-bar notice with 3-space gap before ^K Picker, got left=%q right=%q", stripOSCAndCSI(topL), plainTopR)
	}
}
