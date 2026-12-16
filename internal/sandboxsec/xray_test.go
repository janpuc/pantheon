package sandboxsec

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func openTestStore(t *testing.T) *brain.Store {
	t.Helper()
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestXRayRecorderPersistence(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	rec := NewXRayRecorder(store)

	const changeID = "chg_01TEST"
	const runID = "run_01TEST"

	if err := rec.RecordExec(ctx, changeID, runID, "/usr/bin/go", "test ./...", "unit tests"); err != nil {
		t.Fatalf("RecordExec: %v", err)
	}
	if err := rec.RecordFile(ctx, changeID, runID, "/workspace/main.go", "write 128 bytes"); err != nil {
		t.Fatalf("RecordFile: %v", err)
	}
	if err := rec.RecordNet(ctx, changeID, runID, "proxy.golang.org:443", "tcp connect"); err != nil {
		t.Fatalf("RecordNet: %v", err)
	}
	if err := rec.RecordBlocked(ctx, changeID, runID, "", "/usr/bin/curl", "169.254.169.254:80", "metadata egress denied"); err != nil {
		t.Fatalf("RecordBlocked (default source): %v", err)
	}
	if err := rec.RecordBlocked(ctx, changeID, runID, "tetragon", "/bin/cat", "/etc/shadow", "LSM override"); err != nil {
		t.Fatalf("RecordBlocked (tetragon): %v", err)
	}

	events, err := store.ListXRayEvents(ctx, changeID, "", 50)
	if err != nil {
		t.Fatalf("ListXRayEvents: %v", err)
	}
	if len(events) != 5 {
		t.Fatalf("ListXRayEvents len = %d, want 5", len(events))
	}

	checks := []struct {
		source string
		kind   string
		binary string
		target string
	}{
		{"worker", "exec", "/usr/bin/go", "test ./..."},
		{"worker", "file", "", "/workspace/main.go"},
		{"worker", "net", "", "proxy.golang.org:443"},
		{"kernel", "blocked", "/usr/bin/curl", "169.254.169.254:80"},
		{"tetragon", "blocked", "/bin/cat", "/etc/shadow"},
	}

	for i, want := range checks {
		ev := events[i]
		if ev.ChangeID != changeID || ev.RunID != runID {
			t.Errorf("events[%d] ids = (%q, %q), want (%q, %q)", i, ev.ChangeID, ev.RunID, changeID, runID)
		}
		if ev.Source != want.source || ev.Kind != want.kind || ev.Binary != want.binary || ev.Target != want.target {
			t.Errorf("events[%d] = {source:%q kind:%q binary:%q target:%q}, want %+v",
				i, ev.Source, ev.Kind, ev.Binary, ev.Target, want)
		}
	}
}

func TestParseTetragonEvent(t *testing.T) {
	t.Run("process_exec", func(t *testing.T) {
		raw := `{
			"process_exec": {
				"process": {
					"binary": "/usr/local/go/bin/go",
					"arguments": "test ./internal/sandboxsec/...",
					"cwd": "/workspace",
					"pod": {
						"namespace": "pantheon",
						"name": "worker-1",
						"pod_labels": {
							"pantheon.dev/change-id": "chg_exec_1",
							"pantheon.dev/run-id": "run_exec_1"
						}
					}
				}
			},
			"time": "2026-12-15T23:40:00Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent returned (%v, %v), want event", ev, ok)
		}
		if ev.Source != "tetragon" || ev.Kind != "exec" {
			t.Errorf("source/kind = (%q, %q), want (tetragon, exec)", ev.Source, ev.Kind)
		}
		if ev.ChangeID != "chg_exec_1" || ev.RunID != "run_exec_1" {
			t.Errorf("ids = (%q, %q), want (chg_exec_1, run_exec_1)", ev.ChangeID, ev.RunID)
		}
		if ev.Binary != "/usr/local/go/bin/go" {
			t.Errorf("binary = %q, want /usr/local/go/bin/go", ev.Binary)
		}
		if ev.Target != "test ./internal/sandboxsec/..." {
			t.Errorf("target = %q, want test ./internal/sandboxsec/...", ev.Target)
		}
		if got := ev.CreatedAt.Format(time.RFC3339); got != "2026-12-15T23:40:00Z" {
			t.Errorf("created_at = %s, want exact event time", got)
		}
	})

	t.Run("process_kprobe_file", func(t *testing.T) {
		raw := `{
			"process_kprobe": {
				"process": {
					"binary": "/usr/bin/git",
					"arguments": "status",
					"pod": {
						"pod_labels": {
							"pantheon.dev/change-id": "chg_file_1",
							"pantheon.dev/run-id": "run_file_1"
						}
					}
				},
				"function_name": "security_file_open",
				"args": [
					{"file_arg": {"path": "/workspace/.git/HEAD", "flags": "O_RDONLY"}}
				],
				"action": "KPROBE_ACTION_POST"
			},
			"time": "2026-12-15T23:40:01Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent failed for kprobe file")
		}
		if ev.Kind != "file" || ev.Target != "/workspace/.git/HEAD" || ev.Binary != "/usr/bin/git" {
			t.Errorf("got {kind:%q target:%q binary:%q}, want {file, /workspace/.git/HEAD, /usr/bin/git}", ev.Kind, ev.Target, ev.Binary)
		}
		if !strings.Contains(ev.Detail, "security_file_open") {
			t.Errorf("detail = %q, want function_name included", ev.Detail)
		}
	})

	t.Run("process_kprobe_net", func(t *testing.T) {
		raw := `{
			"process_kprobe": {
				"process": {
					"binary": "/usr/bin/curl",
					"arguments": "https://api.github.com",
					"pod": {
						"pod_labels": {
							"pantheon.dev/change-id": "chg_net_1",
							"pantheon.dev/run-id": "run_net_1"
						}
					}
				},
				"function_name": "tcp_connect",
				"args": [
					{"sock_arg": {"saddr": "192.0.2.12", "daddr": "140.82.121.6", "sport": 52100, "dport": 443}}
				],
				"action": "KPROBE_ACTION_POST"
			},
			"time": "2026-12-15T23:40:02Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent failed for kprobe net")
		}
		if ev.Kind != "net" || ev.Target != "140.82.121.6:443" {
			t.Errorf("got {kind:%q target:%q}, want {net, 140.82.121.6:443}", ev.Kind, ev.Target)
		}
	})

	t.Run("process_lsm_blocked", func(t *testing.T) {
		raw := `{
			"process_lsm": {
				"process": {
					"binary": "/bin/cat",
					"arguments": "/etc/shadow",
					"pod": {
						"pod_labels": {
							"pantheon.dev/change-id": "chg_blk_1",
							"pantheon.dev/run-id": "run_blk_1"
						}
					}
				},
				"function_name": "file_open",
				"policy_name": "pantheon-deny-secrets",
				"args": [
					{"file_arg": {"path": "/etc/shadow"}}
				],
				"action": "KPROBE_ACTION_OVERRIDE"
			},
			"time": "2026-12-15T23:40:03Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent failed for process_lsm blocked")
		}
		if ev.Kind != "blocked" || ev.Target != "/etc/shadow" || ev.Binary != "/bin/cat" {
			t.Errorf("got {kind:%q target:%q binary:%q}, want {blocked, /etc/shadow, /bin/cat}", ev.Kind, ev.Target, ev.Binary)
		}
		if !strings.Contains(ev.Detail, "Override") && !strings.Contains(ev.Detail, "OVERRIDE") {
			t.Errorf("detail = %q, want action included", ev.Detail)
		}
	})

	t.Run("process_kprobe_sigkill_blocked", func(t *testing.T) {
		raw := `{
			"process_kprobe": {
				"process": {
					"binary": "/usr/bin/wget",
					"pod": {
						"pod_labels": {
							"pantheon.dev/change-id": "chg_kill_1"
						}
					}
				},
				"function_name": "tcp_connect",
				"args": [
					{"sock_arg": {"daddr": "169.254.169.254", "dport": 80}}
				],
				"action": "SIGKILL"
			},
			"time": "2026-12-15T23:40:04Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent failed for SIGKILL")
		}
		if ev.Kind != "blocked" || ev.Target != "169.254.169.254:80" {
			t.Errorf("got {kind:%q target:%q}, want {blocked, 169.254.169.254:80}", ev.Kind, ev.Target)
		}
	})

	t.Run("process_connect", func(t *testing.T) {
		raw := `{
			"process_connect": {
				"process": {
					"binary": "/usr/bin/node",
					"pod": {
						"pod_labels": {
							"pantheon.dev/change-id": "chg_conn_1",
							"pantheon.dev/run-id": "run_conn_1"
						}
					}
				},
				"destination_ip": "1.1.1.1",
				"destination_port": 443,
				"protocol": "TCP"
			},
			"time": "2026-12-15T23:40:05Z"
		}`
		ev, ok := ParseTetragonEvent([]byte(raw))
		if !ok || ev == nil {
			t.Fatalf("ParseTetragonEvent failed for process_connect")
		}
		if ev.Kind != "net" || ev.Target != "1.1.1.1:443" {
			t.Errorf("got {kind:%q target:%q}, want {net, 1.1.1.1:443}", ev.Kind, ev.Target)
		}
	})

	t.Run("does_not_invent_event_time", func(t *testing.T) {
		for _, clock := range []string{"", "invalid"} {
			raw := fmt.Sprintf(`{"process_exec":{"process":{"binary":"git","pod":{"pod_labels":{"pantheon.dev/change-id":"chg-test"}}}},"time":%q}`, clock)
			if ev, ok := ParseTetragonEvent([]byte(raw)); ok || ev != nil {
				t.Fatalf("accepted invented time for %q: %+v", clock, ev)
			}
		}
	})

	t.Run("ignores_unlabeled_and_invalid", func(t *testing.T) {
		unlabeled := `{"process_exec":{"process":{"binary":"/bin/ls","pod":{"pod_labels":{"app":"other"}}}}}`
		if ev, ok := ParseTetragonEvent([]byte(unlabeled)); ok || ev != nil {
			t.Errorf("unlabeled event should be ignored, got (%v, %v)", ev, ok)
		}
		if ev, ok := ParseTetragonEvent([]byte("not json")); ok || ev != nil {
			t.Errorf("invalid json should be ignored, got (%v, %v)", ev, ok)
		}
		if ev, ok := ParseTetragonEvent(nil); ok || ev != nil {
			t.Errorf("nil input should be ignored, got (%v, %v)", ev, ok)
		}
	})
}

func TestTetragonIngestorFileTail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := openTestStore(t)
	logPath := filepath.Join(t.TempDir(), "tetragon.json")

	ing := NewTetragonIngestor(store, TetragonIngestorConfig{
		LogPath:      logPath,
		PollInterval: 20 * time.Millisecond,
	})
	if err := ing.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer ing.Stop()

	line1 := `{"process_exec":{"process":{"binary":"/usr/bin/go","arguments":"build","pod":{"pod_labels":{"pantheon.dev/change-id":"chg_tail","pantheon.dev/run-id":"run_tail"}}}},"time":"2026-12-15T23:40:00Z"}` + "\n"
	ignored := `{"process_exec":{"process":{"binary":"/bin/sh","pod":{"pod_labels":{"app":"kube-dns"}}}}}` + "\n"
	line2 := `{"process_lsm":{"process":{"binary":"/bin/cat","pod":{"pod_labels":{"pantheon.dev/change-id":"chg_tail","pantheon.dev/run-id":"run_tail"}}},"function_name":"file_open","args":[{"file_arg":{"path":"/etc/shadow"}}],"action":"Override"},"time":"2026-12-15T23:40:01Z"}` + "\n"

	// Create file after ingestor starts and write first batch + partial line.
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create log file: %v", err)
	}
	if _, err := f.WriteString(line1 + ignored + line2[:30]); err != nil {
		t.Fatalf("write batch 1: %v", err)
	}
	if err := f.Sync(); err != nil {
		t.Fatalf("sync batch 1: %v", err)
	}

	time.Sleep(40 * time.Millisecond)

	// Finish partial second line.
	if _, err := f.WriteString(line2[30:]); err != nil {
		t.Fatalf("write batch 2: %v", err)
	}
	_ = f.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evs, err := store.ListXRayEvents(ctx, "chg_tail", "", 20)
		if err == nil && len(evs) == 2 {
			if evs[0].Kind != "exec" || evs[1].Kind != "blocked" {
				t.Fatalf("ingested kinds = (%q, %q), want (exec, blocked)", evs[0].Kind, evs[1].Kind)
			}
			ing.Stop()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}

	evs, _ := store.ListXRayEvents(ctx, "chg_tail", "", 20)
	t.Fatalf("timed out waiting for 2 tailed events, got %d", len(evs))
}

func TestTetragonIngestorHTTPStream(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := openTestStore(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		flusher, _ := w.(http.Flusher)
		fmt.Fprintln(w, `{"process_kprobe":{"process":{"binary":"/usr/bin/curl","pod":{"pod_labels":{"pantheon.dev/change-id":"chg_http","pantheon.dev/run-id":"run_http"}}},"function_name":"tcp_connect","args":[{"sock_arg":{"daddr":"93.184.216.34","dport":443}}]},"time":"2026-12-15T23:40:01Z"}`)
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	ing := NewTetragonIngestor(store, TetragonIngestorConfig{
		Endpoint:     srv.URL,
		PollInterval: 20 * time.Millisecond,
		HTTPClient:   srv.Client(),
	})
	if err := ing.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer ing.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		evs, err := store.ListXRayEvents(ctx, "chg_http", "", 20)
		if err == nil && len(evs) == 1 {
			if evs[0].Kind != "net" || evs[0].Target != "93.184.216.34:443" {
				t.Fatalf("got {kind:%q target:%q}, want {net, 93.184.216.34:443}", evs[0].Kind, evs[0].Target)
			}
			ing.Stop()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}

	evs, _ := store.ListXRayEvents(ctx, "chg_http", "", 20)
	t.Fatalf("timed out waiting for HTTP NDJSON event, got %d", len(evs))
}
