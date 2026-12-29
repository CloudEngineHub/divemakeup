//go:build !mas && !msstore

package runtimehost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/ipc"
)

const poolMockSource = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func appendLine(path, line string) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

func writeJSON(v any) {
	b, _ := json.Marshal(v)
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func readFileOrEmpty(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func main() {
	exePath := os.Args[0]
	if realExe, err := os.Executable(); err == nil && realExe != "" {
		exePath = realExe
	}
	// macOS _NSGetExecutablePath retains symlink basename; dereference so mock switches hit the real target name.
	if evalExe, err := filepath.EvalSymlinks(exePath); err == nil && evalExe != "" {
		exePath = evalExe
	}
	base := strings.TrimSuffix(filepath.Base(exePath), ".exe")
	args := os.Args[1:]
	isHelp := len(args) > 0 && args[len(args)-1] == "--help"
	isVersion := len(args) > 0 && args[0] == "--version"
	wd, _ := os.Getwd()

	// Derive sidecar state directory from resolved executable path (since MinimalChildEnv strips custom env vars).
	stateDir := filepath.Dir(exePath)
	helpCountFile := filepath.Join(stateDir, base+".helpcount")
	hangFlagFile := filepath.Join(stateDir, base+".hang")
	failHelpFlagFile := filepath.Join(stateDir, base+".failhelp")
	visionFlagFile := filepath.Join(stateDir, base+".novision")
	turnLogFile := filepath.Join(stateDir, base+".turns.jsonl")
	childPidFile := filepath.Join(stateDir, base+".childpid")

	switch base {
	case "pi-pool":
		if isVersion {
			fmt.Println("pi 9.9.9")
			return
		}
		if isHelp {
			appendLine(helpCountFile, "1")
			if _, err := os.Stat(hangFlagFile); err == nil {
				time.Sleep(5 * time.Second)
				return
			}
			if _, err := os.Stat(failHelpFlagFile); err == nil {
				fmt.Fprintln(os.Stderr, "transient pi help failure")
				os.Exit(1)
			}
			fmt.Println("usage: pi --mode rpc --no-tools --no-extensions --no-mcp --no-session --model <m>")
			return
		}
		pid := os.Getpid()
		var history []string
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for sc.Scan() {
			var msg struct {
				ID      string "json:\"id\""
				Type    string "json:\"type\""
				Message string "json:\"message\""
				Images  []any  "json:\"images\""
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if msg.Type != "prompt" {
				continue
			}
			if len(msg.Images) > 0 {
				if _, err := os.Stat(visionFlagFile); err == nil {
					writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": false, "error": "model does not support images"})
					return
				}
			}
			if strings.Contains(msg.Message, "HANG_WITH_CHILD") {
				child := exec.Command("sleep", "30")
				if err := child.Start(); err == nil {
					_ = os.WriteFile(childPidFile, []byte(strconv.Itoa(child.Process.Pid)), 0o644)
				}
				rec, _ := json.Marshal(map[string]any{
					"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message,
				})
				appendLine(turnLogFile, string(rec))
				time.Sleep(30 * time.Second)
				return
			}
			if strings.Contains(msg.Message, "EMIT_STDERR_OK") {
				_, _ = os.Stderr.WriteString("STALE_PI_STDERR_MARKER\n")
				time.Sleep(30 * time.Millisecond)
			}
			if strings.Contains(msg.Message, "FAIL_WITH_STDERR") {
				_, _ = os.Stderr.WriteString("FRESH_PI_STDERR_MARKER\n")
				time.Sleep(30 * time.Millisecond)
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": false, "error": "pi boom"})
				continue
			}
			if strings.Contains(msg.Message, "CRASH_IF_FLAG") {
				flag := filepath.Join(stateDir, base+".crashonce")
				if _, err := os.Stat(flag); err == nil {
					_ = os.Remove(flag)
					rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "crashed": true})
					appendLine(turnLogFile, string(rec))
					os.Exit(2)
				}
			}
			if strings.Contains(msg.Message, "EARLY_RESPONSE_DATA_TEXT") {
				rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history) + 1})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true, "data": map[string]any{"text": fmt.Sprintf("early pid=%d id=%s", pid, msg.ID)}})
				// Trailing leftover frames that must never leak to a subsequent turn.
				writeJSON(map[string]any{"type": "message_update", "id": msg.ID, "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "LEFTOVER_FRAME"}})
				writeJSON(map[string]any{"type": "agent_end", "id": msg.ID})
				continue
			}
			if strings.Contains(msg.Message, "PI_DISPOSITION_HANDLED") {
				rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history)})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true, "data": map[string]any{"disposition": "handled"}})
				continue
			}
			if strings.Contains(msg.Message, "PI_RETRY_SEQUENCE") {
				history = append(history, msg.Message)
				rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history)})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true})
				writeJSON(map[string]any{"type": "turn_start"})
				writeJSON(map[string]any{"type": "turn_end", "message": map[string]any{"role": "assistant", "content": []any{}}})
				writeJSON(map[string]any{"type": "agent_end", "willRetry": true})
				reply := fmt.Sprintf("retried pid=%d id=%s", pid, msg.ID)
				writeJSON(map[string]any{"type": "turn_start"})
				writeJSON(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": reply}})
				writeJSON(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": reply}}}})
				writeJSON(map[string]any{"type": "turn_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": reply}}}})
				writeJSON(map[string]any{"type": "agent_end", "willRetry": false})
				writeJSON(map[string]any{"type": "agent_settled", "aborted": false})
				continue
			}
			if strings.Contains(msg.Message, "PI_AGENT_SETTLED_ABORTED") {
				rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history)})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true})
				writeJSON(map[string]any{"type": "turn_start"})
				writeJSON(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": "partial-before-abort"}})
				writeJSON(map[string]any{"type": "turn_end", "status": "completed"})
				writeJSON(map[string]any{"type": "agent_end", "willRetry": false})
				writeJSON(map[string]any{"type": "agent_settled", "aborted": true})
				continue
			}
			if strings.Contains(msg.Message, "REAL_PI_IDLESS") {
				history = append(history, msg.Message)
				rec, _ := json.Marshal(map[string]any{"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history)})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true})
				reply := fmt.Sprintf("idless pid=%d id=%s hist=%s", pid, msg.ID, strings.Join(history, "|"))
				writeJSON(map[string]any{"type": "turn_start"})
				writeJSON(map[string]any{"type": "message_update", "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": reply}})
				writeJSON(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": reply}}}})
				writeJSON(map[string]any{"type": "turn_end", "message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": reply}}}})
				writeJSON(map[string]any{"type": "agent_end", "willRetry": false})
				writeJSON(map[string]any{"type": "agent_settled", "aborted": false})
				continue
			}
			history = append(history, msg.Message)
			rec, _ := json.Marshal(map[string]any{
				"pid": pid, "id": msg.ID, "wd": wd, "msg": msg.Message, "histLen": len(history), "args": args,
			})
			appendLine(turnLogFile, string(rec))
			// Emit stale/unrelated response and agent_end frames with mismatched ID to verify strict ID matching.
			writeJSON(map[string]any{"type": "response", "id": "999", "success": false, "error": "stale error must be ignored"})
			writeJSON(map[string]any{"type": "agent_end", "id": "999", "status": "error", "error": "stale end must be ignored"})
			writeJSON(map[string]any{"type": "response", "id": msg.ID, "success": true})
			reply := fmt.Sprintf("pid=%d id=%s hist=%s", pid, msg.ID, strings.Join(history, "|"))
			writeJSON(map[string]any{"type": "message_update", "id": msg.ID, "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": reply}})
			writeJSON(map[string]any{"type": "agent_end", "id": msg.ID})
		}

	case "codex-pool":
		if isVersion {
			fmt.Println("codex 9.9.9")
			return
		}
		if isHelp {
			appendLine(helpCountFile, "1")
			if _, err := os.Stat(failHelpFlagFile); err == nil {
				fmt.Fprintln(os.Stderr, "transient codex help failure")
				os.Exit(1)
			}
			fmt.Println("usage: codex app-server --stdio -c <k=v>")
			return
		}
		pid := os.Getpid()
		threadSeq := 0
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
		for sc.Scan() {
			var msg struct {
				ID     any            "json:\"id\""
				Method string         "json:\"method\""
				Params map[string]any "json:\"params\""
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			switch msg.Method {
			case "initialize":
				writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"userAgent": "mock-codex-pool"}})
			case "initialized":
			case "model/list":
				writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"data": []map[string]any{{"id": "gpt-5-codex"}}}})
			case "thread/start":
				threadSeq++
				tid := fmt.Sprintf("th-%d-%d", pid, threadSeq)
				rec, _ := json.Marshal(map[string]any{"event": "thread/start", "pid": pid, "threadId": tid, "wd": wd})
				appendLine(turnLogFile, string(rec))
				writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"thread": map[string]any{"id": tid}}})
			case "turn/start":
				promptText := ""
				if items, ok := msg.Params["input"].([]any); ok {
					for _, it := range items {
						if m, ok := it.(map[string]any); ok && m["type"] == "text" {
							if s, ok := m["text"].(string); ok {
								promptText = s
							}
						}
					}
				}
				tid, _ := msg.Params["threadId"].(string)
				rec, _ := json.Marshal(map[string]any{"event": "turn/start", "pid": pid, "threadId": tid, "wd": wd, "msg": promptText})
				appendLine(turnLogFile, string(rec))
				if strings.Contains(promptText, "FORCE_HANG") {
					time.Sleep(10 * time.Second)
					return
				}
				if strings.Contains(promptText, "FORCE_RPC_ERR") {
					writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32001, "message": "synthetic protocol error"}})
					continue
				}
				if strings.Contains(promptText, "EMIT_STDERR_OK") {
					_, _ = os.Stderr.WriteString("STALE_CODEX_STDERR_MARKER\n")
					time.Sleep(30 * time.Millisecond)
				}
				if strings.Contains(promptText, "FAIL_WITH_STDERR") {
					_, _ = os.Stderr.WriteString("FRESH_CODEX_STDERR_MARKER\n")
					time.Sleep(30 * time.Millisecond)
					writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32002, "message": "codex boom"}})
					continue
				}
				if strings.Contains(promptText, "CRASH_IF_FLAG") {
					flag := filepath.Join(stateDir, base+".crashonce")
					if _, err := os.Stat(flag); err == nil {
						_ = os.Remove(flag)
						os.Exit(2)
					}
				}
				writeJSON(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"turn": map[string]any{"id": "t1", "status": "inProgress"}}})
				reply := fmt.Sprintf("pid=%d tid=%s msg=%s", pid, tid, promptText)
				writeJSON(map[string]any{"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": map[string]any{"delta": reply}})
				writeJSON(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{"turn": map[string]any{"status": "completed"}}})
			}
		}
	default:
		_ = readFileOrEmpty("")
		os.Exit(90)
	}
}
`

func buildPoolMockBinary(t *testing.T, dir, name string) string {
	t.Helper()
	src := filepath.Join(dir, "poolmock.go")
	if _, err := os.Stat(src); os.IsNotExist(err) {
		if err := os.WriteFile(src, []byte(poolMockSource), 0o600); err != nil {
			t.Fatalf("write poolmock.go: %v", err)
		}
	}
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	out := filepath.Join(dir, name+ext)
	cmd := exec.Command("go", "build", "-o", out, src)
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build pool mock %s failed: %v\n%s", name, err, string(raw))
	}
	return out
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read %s: %v", path, err)
	}
	lines := 0
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.TrimSpace(ln) != "" {
			lines++
		}
	}
	return lines
}

func readJSONLines[T any](t *testing.T, path string) []T {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []T
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var item T
		if err := json.Unmarshal([]byte(ln), &item); err != nil {
			t.Fatalf("unmarshal line %q: %v", ln, err)
		}
		out = append(out, item)
	}
	return out
}

func waitForProcessGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still alive after %v", pid, timeout)
}

func TestProbeCacheTimeoutNotCachedMtimeInvalidatesAndVisionNegTTL(t *testing.T) {
	dir := t.TempDir()
	bin := buildPoolMockBinary(t, dir, "pi-pool")
	linkExt := ""
	if runtime.GOOS == "windows" {
		linkExt = ".exe"
	}
	symlinkBin := filepath.Join(dir, "pi-symlink"+linkExt)
	if err := os.Symlink(bin, symlinkBin); err != nil {
		if runtime.GOOS == "windows" {
			// Windows runners without Developer Mode disallow unprivileged symlinks; exercise the real binary directly.
			symlinkBin = bin
		} else {
			t.Fatalf("symlink: %v", err)
		}
	}
	helpCountFile := filepath.Join(dir, "pi-pool.helpcount")
	hangFlagFile := filepath.Join(dir, "pi-pool.hang")

	cache := newCLIProbeCache()
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	cache.nowFunc = func() time.Time { return now }

	// 1. Timed-out probe MUST NOT be cached.
	if err := os.WriteFile(hangFlagFile, []byte("1"), 0o600); err != nil {
		t.Fatalf("write hang flag: %v", err)
	}
	pi := &PiRPCBridge{BinaryPath: symlinkBin, Timeout: 5 * time.Second, probeCache: cache}
	timeoutCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := pi.probeCLI(timeoutCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on timed-out probe, got %v", err)
	}
	if got := countLines(t, helpCountFile); got != 1 {
		t.Fatalf("expected 1 help invocation after timeout, got %d", got)
	}

	// Remove hang flag WITHOUT changing binary path/mtime/size: next probe MUST re-run (not cached!).
	_ = os.Remove(hangFlagFile)
	if _, err := pi.probeCLI(context.Background()); err != nil {
		t.Fatalf("expected probe to succeed after removing hang flag, got %v", err)
	}
	if got := countLines(t, helpCountFile); got != 2 {
		t.Fatalf("expected timed-out probe not cached (2 total help calls), got %d", got)
	}

	// 2. Successful probe IS cached (3rd call does not invoke --help again).
	if _, err := pi.probeCLI(context.Background()); err != nil {
		t.Fatalf("cached probe failed: %v", err)
	}
	if got := countLines(t, helpCountFile); got != 2 {
		t.Fatalf("expected cache hit (still 2 help calls), got %d", got)
	}

	// 3. Changing executable mtime invalidates cache.
	future := time.Now().Add(2 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(bin, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if _, err := pi.probeCLI(context.Background()); err != nil {
		t.Fatalf("post-mtime probe failed: %v", err)
	}
	if got := countLines(t, helpCountFile); got != 3 {
		t.Fatalf("expected mtime change to invalidate cache (3 help calls), got %d", got)
	}

	// 4. vision_unsupported negative cache: 10m TTL, model change clears, manual Probe & InvalidateProbeCache clear.
	_, key, ok, err := resolveBinaryProbeKey("pi", symlinkBin, "pi")
	if err != nil || !ok {
		t.Fatalf("resolveBinaryProbeKey failed: ok=%v err=%v", ok, err)
	}
	wantRealPath := bin
	if resolvedBin, evalErr := filepath.EvalSymlinks(bin); evalErr == nil && resolvedBin != "" {
		wantRealPath = resolvedBin
	}
	if filepath.Clean(key.realPath) != filepath.Clean(wantRealPath) {
		t.Fatalf("expected EvalSymlinks realPath %q, got %q", wantRealPath, key.realPath)
	}

	cache.setVisionUnsupported(context.Background(), "pi", "model-a", key, "model does not support images", defaultVisionUnsupportedTTL)
	// Just before 10m TTL: still hit.
	now = now.Add(9*time.Minute + 59*time.Second)
	if _, hit := cache.getVisionUnsupported("pi", "model-a", key); !hit {
		t.Fatal("expected vision_unsupported negative cache hit before 10m TTL")
	}
	// At 10m TTL: expired and cleared.
	now = now.Add(2 * time.Second)
	if _, hit := cache.getVisionUnsupported("pi", "model-a", key); hit {
		t.Fatal("expected vision_unsupported negative cache expired at 10m TTL")
	}

	// Model change clears negative cache entry immediately.
	cache.setVisionUnsupported(context.Background(), "pi", "model-a", key, "no vision", defaultVisionUnsupportedTTL)
	if _, hit := cache.getVisionUnsupported("pi", "model-b", key); hit {
		t.Fatal("expected model change to miss vision_unsupported cache")
	}
	if _, hit := cache.getVisionUnsupported("pi", "model-a", key); hit {
		t.Fatal("expected model change to clear previous model-a negative cache entry")
	}

	// Explicit manual Probe clears negative cache entry.
	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": symlinkBin}
	mgr.probeCache = cache
	cache.setVisionUnsupported(context.Background(), "pi", "model-a", key, "no vision", defaultVisionUnsupportedTTL)
	if _, err := mgr.Probe(context.Background(), "pi", "model-a", false); err != nil {
		t.Fatalf("manual Probe failed: %v", err)
	}
	if _, hit := cache.getVisionUnsupported("pi", "model-a", key); hit {
		t.Fatal("expected manual Probe to clear vision_unsupported negative cache")
	}

	// InvalidateProbeCache clears entries safely under concurrent access.
	cache.setVisionUnsupported(context.Background(), "pi", "model-a", key, "no vision", defaultVisionUnsupportedTTL)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				mgr.InvalidateProbeCache("pi")
			} else {
				_, _ = cache.getVisionUnsupported("pi", "model-a", key)
			}
		}(i)
	}
	wg.Wait()
	mgr.InvalidateProbeCache()
	if _, hit := cache.getVisionUnsupported("pi", "model-a", key); hit {
		t.Fatal("expected InvalidateProbeCache to clear vision_unsupported cache")
	}
}

func TestPiRPCTaskScopedWarmPoolReuseIsolationAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group sleep child kill test uses POSIX sleep/signal 0")
	}
	dir := t.TempDir()
	bin := buildPoolMockBinary(t, dir, "pi-pool")
	turnLogFile := filepath.Join(dir, "pi-pool.turns.jsonl")
	childPidFile := filepath.Join(dir, "pi-pool.childpid")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": bin}
	mgr.Timeout = 10 * time.Second

	type piTurnRec struct {
		PID     int      `json:"pid"`
		ID      string   `json:"id"`
		WD      string   `json:"wd"`
		Msg     string   `json:"msg"`
		HistLen int      `json:"histLen"`
		Args    []string `json:"args"`
	}

	// 1. Same (task-A, model-x) across 3 sequential turns reuses SAME PID with monotonic IDs 1, 2, 3.
	ctxA := WithCLIBridgeTaskID(context.Background(), "task-A")
	var repliesA []string
	for i := 1; i <= 3; i++ {
		resp := mgr.Handle(ctxA, ipc.CLIBridgeRequest{
			Action:  "turn",
			AgentID: "pi",
			ModelID: "model-x",
			Prompt:  fmt.Sprintf("turn-%d", i),
		})
		if resp.ErrorText != "" {
			t.Fatalf("task-A turn %d failed: %+v", i, resp)
		}
		repliesA = append(repliesA, resp.ReplyText)
	}

	recs := readJSONLines[piTurnRec](t, turnLogFile)
	if len(recs) != 3 {
		t.Fatalf("expected 3 turn records, got %d: %+v", len(recs), recs)
	}
	pidA := recs[0].PID
	wdA := recs[0].WD
	for i, wantID := range []string{"1", "2", "3"} {
		if recs[i].PID != pidA {
			t.Fatalf("turn %d expected reused PID %d, got %d", i+1, pidA, recs[i].PID)
		}
		if recs[i].ID != wantID {
			t.Fatalf("turn %d expected monotonic ID %q, got %q", i+1, wantID, recs[i].ID)
		}
		if recs[i].HistLen != i+1 {
			t.Fatalf("turn %d expected histLen %d, got %d", i+1, i+1, recs[i].HistLen)
		}
	}
	if !strings.Contains(repliesA[2], "hist=turn-1|turn-2|turn-3") {
		t.Fatalf("expected warm history across task-A turns (and ignored stale frames), got %q", repliesA[2])
	}

	// Different model under same task-A MUST spawn a different PID.
	respModelY := mgr.Handle(ctxA, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "model-y",
		Prompt:  "other-model",
	})
	if respModelY.ErrorText != "" {
		t.Fatalf("task-A model-y failed: %+v", respModelY)
	}
	recs = readJSONLines[piTurnRec](t, turnLogFile)
	pidModelY := recs[3].PID
	if pidModelY == pidA {
		t.Fatalf("different model MUST NOT reuse PID %d", pidA)
	}

	// 2. CloseTask("task-A") kills BOTH model-x and model-y processes and removes workdir.
	mgr.CloseTask("task-A")
	waitForProcessGone(t, pidA, 3*time.Second)
	waitForProcessGone(t, pidModelY, 3*time.Second)
	if _, err := os.Stat(wdA); !os.IsNotExist(err) {
		t.Fatalf("expected 0500 workdir %q removed after CloseTask, stat err=%v", wdA, err)
	}

	// 3. Starting task-B spawns a DIFFERENT PID with request ID "1" and zero context leakage.
	ctxB := WithCLIBridgeTaskID(context.Background(), "task-B")
	respB := mgr.Handle(ctxB, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "model-x",
		Prompt:  "fresh-b",
	})
	if respB.ErrorText != "" {
		t.Fatalf("task-B turn 1 failed: %+v", respB)
	}
	recs = readJSONLines[piTurnRec](t, turnLogFile)
	recB := recs[4]
	if recB.PID == pidA || recB.PID == pidModelY {
		t.Fatalf("task-B must spawn new PID, got reused %d", recB.PID)
	}
	if recB.ID != "1" || recB.HistLen != 1 || strings.Contains(respB.ReplyText, "turn-1") {
		t.Fatalf("cross-task leakage detected in task-B: rec=%+v reply=%q", recB, respB.ReplyText)
	}
	mgr.CloseTask("task-B")
	waitForProcessGone(t, recB.PID, 3*time.Second)

	// 4. Empty taskID keeps safe ephemeral one-shot execution (different PID each turn, dead immediately).
	rE1 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "model-x", Prompt: "eph-1"})
	rE2 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "model-x", Prompt: "eph-2"})
	if rE1.ErrorText != "" || rE2.ErrorText != "" {
		t.Fatalf("ephemeral turns failed: %+v %+v", rE1, rE2)
	}
	recs = readJSONLines[piTurnRec](t, turnLogFile)
	e1, e2 := recs[5], recs[6]
	if e1.PID == e2.PID || e1.HistLen != 1 || e2.HistLen != 1 {
		t.Fatalf("ephemeral turns must not share process: e1=%+v e2=%+v", e1, e2)
	}
	waitForProcessGone(t, e1.PID, 3*time.Second)
	waitForProcessGone(t, e2.PID, 3*time.Second)

	// 5. Mid-task cancel destroys entire process group (parent + child) and removes 0500 workdir.
	ctxCancel, cancel := context.WithCancel(WithCLIBridgeTaskID(context.Background(), "task-cancel"))
	done := make(chan ipc.CLIBridgeResponse, 1)
	go func() {
		done <- mgr.Handle(ctxCancel, ipc.CLIBridgeRequest{
			Action:     "turn",
			AgentID:    "pi",
			ModelID:    "model-x",
			Prompt:     "HANG_WITH_CHILD",
			RequestTag: "tag-cancel-pg",
		})
	}()

	var childPID int
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(childPidFile); err == nil {
			if p, pErr := strconv.Atoi(strings.TrimSpace(string(raw))); pErr == nil && p > 0 {
				childPID = p
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID == 0 {
		cancel()
		t.Fatal("mock pi never spawned child sleep process")
	}

	cancel()
	respCancel := <-done
	if respCancel.ErrorText == "" {
		t.Fatalf("expected error response on mid-task cancel, got %+v", respCancel)
	}
	recs = readJSONLines[piTurnRec](t, turnLogFile)
	cancelRec := recs[len(recs)-1]
	waitForProcessGone(t, cancelRec.PID, 3*time.Second)
	waitForProcessGone(t, childPID, 3*time.Second)
	if _, err := os.Stat(cancelRec.WD); !os.IsNotExist(err) {
		t.Fatalf("expected canceled workdir %q removed, stat err=%v", cancelRec.WD, err)
	}
}

func TestPiRPCPoolIdleEviction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal 0 liveness check is POSIX-only")
	}
	dir := t.TempDir()
	bin := buildPoolMockBinary(t, dir, "pi-pool")
	turnLogFile := filepath.Join(dir, "pi-pool.turns.jsonl")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": bin}
	mgr.Timeout = 10 * time.Second
	pool := mgr.getPiPool()
	now := time.Now()
	pool.nowFunc = func() time.Time { return now }
	pool.idleTTL = 3 * time.Minute

	ctx := WithCLIBridgeTaskID(context.Background(), "task-idle")
	resp := mgr.Handle(ctx, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "hi"})
	if resp.ErrorText != "" {
		t.Fatalf("turn failed: %+v", resp)
	}
	type piTurnRec struct {
		PID int    `json:"pid"`
		WD  string `json:"wd"`
	}
	rec := readJSONLines[piTurnRec](t, turnLogFile)[0]
	if !processAlive(rec.PID) {
		t.Fatalf("expected warm pi pid %d still alive before idle TTL", rec.PID)
	}

	now = now.Add(3*time.Minute + time.Second)
	pool.evictIdle()
	waitForProcessGone(t, rec.PID, 3*time.Second)
	if _, err := os.Stat(rec.WD); !os.IsNotExist(err) {
		t.Fatalf("expected idle-evicted workdir %q removed, stat err=%v", rec.WD, err)
	}
}

func TestCodexPoolLifecycleIsolationAndFreshThreads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal 0 liveness check is POSIX-only")
	}
	dir := t.TempDir()
	bin := buildPoolMockBinary(t, dir, "codex-pool")
	turnLogFile := filepath.Join(dir, "codex-pool.turns.jsonl")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"codex": bin}
	mgr.Timeout = 10 * time.Second

	type codexLogRec struct {
		Event    string `json:"event"`
		PID      int    `json:"pid"`
		ThreadID string `json:"threadId"`
		WD       string `json:"wd"`
		Msg      string `json:"msg"`
	}

	// 1. Turn 1 uses a tight 180ms deadline; after it expires, Turn 2 MUST still reuse the SAME PID
	//    (subprocess derived from poolCtx, NOT Turn 1's ctx) with a FRESH thread/start!
	ctx1, cancel1 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel1()
	resp1 := mgr.Handle(ctx1, ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "turn-one"})
	if resp1.ErrorText == "" {
		// Wait until Turn 1's deadline has definitely passed.
		time.Sleep(240 * time.Millisecond)
		if ctx1.Err() == nil {
			t.Fatal("expected ctx1 deadline expired before Turn 2")
		}
	} else {
		t.Fatalf("turn-one failed unexpectedly: %+v", resp1)
	}

	resp2 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "turn-two"})
	if resp2.ErrorText != "" {
		t.Fatalf("turn-two failed: %+v", resp2)
	}
	recs := readJSONLines[codexLogRec](t, turnLogFile)
	var starts []codexLogRec
	for _, r := range recs {
		if r.Event == "thread/start" {
			starts = append(starts, r)
		}
	}
	if len(starts) != 2 {
		t.Fatalf("expected 2 fresh thread/start calls, got %d: %+v", len(starts), starts)
	}
	if starts[0].PID != starts[1].PID {
		t.Fatalf("expected Turn 2 to reuse pooled codex PID %d after Turn 1 ctx expired, got %d", starts[0].PID, starts[1].PID)
	}
	if starts[0].ThreadID == starts[1].ThreadID {
		t.Fatalf("expected fresh thread/start per request, both got %q", starts[0].ThreadID)
	}
	poolPID := starts[0].PID
	poolWD := starts[0].WD

	// 2. Protocol error evicts the pooled session (next turn gets a new PID).
	respErr := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "FORCE_RPC_ERR"})
	if respErr.ErrorText == "" {
		t.Fatalf("expected error on FORCE_RPC_ERR, got %+v", respErr)
	}
	waitForProcessGone(t, poolPID, 3*time.Second)
	if _, err := os.Stat(poolWD); !os.IsNotExist(err) {
		t.Fatalf("expected evicted codex workdir %q removed, stat err=%v", poolWD, err)
	}

	// 3. Timeout on a turn kills stuck subprocess without killing poolCtx; next turn succeeds with new PID.
	ctxHang, cancelHang := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelHang()
	respHang := mgr.Handle(ctxHang, ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "FORCE_HANG"})
	if respHang.ErrorText == "" {
		t.Fatalf("expected timeout error on FORCE_HANG, got %+v", respHang)
	}

	respRecover := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "after-timeout"})
	if respRecover.ErrorText != "" {
		t.Fatalf("expected pool recovery after turn timeout, got %+v", respRecover)
	}
	recs = readJSONLines[codexLogRec](t, turnLogFile)
	recoverRec := recs[len(recs)-1]
	if recoverRec.PID == poolPID {
		t.Fatalf("expected fresh PID after eviction, got %d", recoverRec.PID)
	}

	// 4. Close() tears down pooled codex subprocess and removes its 0500 workdir.
	mgr.Close()
	waitForProcessGone(t, recoverRec.PID, 3*time.Second)
	if _, err := os.Stat(recoverRec.WD); !os.IsNotExist(err) {
		t.Fatalf("expected codex pool workdir %q removed on Close, stat err=%v", recoverRec.WD, err)
	}
}

func TestPoolDeadIdleDiscardAndSingleTransportRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("SIGKILL liveness test is POSIX-only")
	}
	dir := t.TempDir()
	piBin := buildPoolMockBinary(t, dir, "pi-pool")
	codexBin := buildPoolMockBinary(t, dir, "codex-pool")
	piTurns := filepath.Join(dir, "pi-pool.turns.jsonl")
	codexTurns := filepath.Join(dir, "codex-pool.turns.jsonl")
	piCrashFlag := filepath.Join(dir, "pi-pool.crashonce")
	codexCrashFlag := filepath.Join(dir, "codex-pool.crashonce")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": piBin, "codex": codexBin}
	mgr.Timeout = 10 * time.Second

	type recT struct {
		Event   string `json:"event"`
		PID     int    `json:"pid"`
		ID      string `json:"id"`
		Crashed bool   `json:"crashed"`
	}

	// --- Pi: dead idle process discarded cleanly on acquire ---
	ctxPi := WithCLIBridgeTaskID(context.Background(), "task-dead-pi")
	r1 := mgr.Handle(ctxPi, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "hello"})
	if r1.ErrorText != "" {
		t.Fatalf("pi turn 1 failed: %+v", r1)
	}
	piPID1 := readJSONLines[recT](t, piTurns)[0].PID
	if err := killTestProcess(piPID1); err != nil {
		t.Fatalf("kill pi pid %d: %v", piPID1, err)
	}
	// Wait until readLoop detects EOF on the killed idle subprocess (note: zombie isn't reaped until acquire discards & waits).
	piDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(piDeadline) {
		p := mgr.getPiPool()
		p.mu.Lock()
		s := p.sessions[piPoolKey{taskID: "task-dead-pi", modelID: "m1"}]
		dead := s != nil && s.isDead()
		p.mu.Unlock()
		if dead {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	r2 := mgr.Handle(ctxPi, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "after-kill"})
	if r2.ErrorText != "" {
		t.Fatalf("pi turn 2 after SIGKILL should succeed transparently, got %+v", r2)
	}
	waitForProcessGone(t, piPID1, 3*time.Second)
	recs := readJSONLines[recT](t, piTurns)
	piPID2 := recs[len(recs)-1].PID
	if piPID2 == piPID1 {
		t.Fatalf("expected fresh pi PID after killing %d", piPID1)
	}

	// --- Pi: reused session crashing mid-turn before reply triggers exactly 1 fresh retry ---
	if err := os.WriteFile(piCrashFlag, []byte("1"), 0o600); err != nil {
		t.Fatalf("write pi crash flag: %v", err)
	}
	r3 := mgr.Handle(ctxPi, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "CRASH_IF_FLAG"})
	if r3.ErrorText != "" {
		t.Fatalf("pi reused crash should retry once transparently and succeed, got %+v", r3)
	}
	recs = readJSONLines[recT](t, piTurns)
	piPID3 := recs[len(recs)-1].PID
	if piPID3 == piPID2 {
		t.Fatalf("expected fresh pi PID after reused transport crash, got %d", piPID3)
	}
	waitForProcessGone(t, piPID2, 3*time.Second)
	mgr.CloseTask("task-dead-pi")
	waitForProcessGone(t, piPID3, 3*time.Second)

	// --- Codex: dead idle process discarded cleanly on acquire ---
	c1 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "hello"})
	if c1.ErrorText != "" {
		t.Fatalf("codex turn 1 failed: %+v", c1)
	}
	cRecs := readJSONLines[recT](t, codexTurns)
	codexPID1 := cRecs[len(cRecs)-1].PID
	if err := killTestProcess(codexPID1); err != nil {
		t.Fatalf("kill codex pid %d: %v", codexPID1, err)
	}
	codexDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(codexDeadline) {
		p := mgr.getCodexPool()
		p.mu.Lock()
		dead := false
		for s := range p.all {
			if s.cmd != nil && s.cmd.Process != nil && s.cmd.Process.Pid == codexPID1 && s.isDead() {
				dead = true
			}
		}
		p.mu.Unlock()
		if dead {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	c2 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "after-kill"})
	if c2.ErrorText != "" {
		t.Fatalf("codex turn 2 after SIGKILL should succeed transparently, got %+v", c2)
	}
	waitForProcessGone(t, codexPID1, 3*time.Second)
	cRecs = readJSONLines[recT](t, codexTurns)
	codexPID2 := cRecs[len(cRecs)-1].PID
	if codexPID2 == codexPID1 {
		t.Fatalf("expected fresh codex PID after killing %d", codexPID1)
	}

	// --- Codex: reused session crashing mid-turn before reply triggers exactly 1 fresh retry ---
	if err := os.WriteFile(codexCrashFlag, []byte("1"), 0o600); err != nil {
		t.Fatalf("write codex crash flag: %v", err)
	}
	c3 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "CRASH_IF_FLAG"})
	if c3.ErrorText != "" {
		t.Fatalf("codex reused crash should retry once transparently and succeed, got %+v", c3)
	}
	cRecs = readJSONLines[recT](t, codexTurns)
	codexPID3 := cRecs[len(cRecs)-1].PID
	if codexPID3 == codexPID2 {
		t.Fatalf("expected fresh codex PID after reused transport crash, got %d", codexPID3)
	}
	waitForProcessGone(t, codexPID2, 3*time.Second)
}

func TestPoolStderrResetBetweenTurns(t *testing.T) {
	dir := t.TempDir()
	piBin := buildPoolMockBinary(t, dir, "pi-pool")
	codexBin := buildPoolMockBinary(t, dir, "codex-pool")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": piBin, "codex": codexBin}
	mgr.Timeout = 10 * time.Second

	// Pi: Turn 1 writes stderr and succeeds; Turn 2 fails with different stderr.
	ctxPi := WithCLIBridgeTaskID(context.Background(), "task-stderr-pi")
	p1 := mgr.Handle(ctxPi, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "EMIT_STDERR_OK"})
	if p1.ErrorText != "" {
		t.Fatalf("pi turn 1 failed: %+v", p1)
	}
	p2 := mgr.Handle(ctxPi, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "FAIL_WITH_STDERR"})
	if p2.ErrorText == "" {
		t.Fatalf("expected pi turn 2 error, got %+v", p2)
	}
	if strings.Contains(p2.ErrorText, "STALE_PI_STDERR_MARKER") {
		t.Fatalf("stale stderr leaked from turn 1 into pi turn 2 error: %q", p2.ErrorText)
	}
	if !strings.Contains(p2.ErrorText, "FRESH_PI_STDERR_MARKER") {
		t.Fatalf("expected fresh turn 2 stderr in pi error, got %q", p2.ErrorText)
	}

	// Codex: Turn 1 writes stderr and succeeds; Turn 2 fails with different stderr.
	c1 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "EMIT_STDERR_OK"})
	if c1.ErrorText != "" {
		t.Fatalf("codex turn 1 failed: %+v", c1)
	}
	c2 := mgr.Handle(context.Background(), ipc.CLIBridgeRequest{Action: "turn", AgentID: "codex", ModelID: "gpt-5-codex", Prompt: "FAIL_WITH_STDERR"})
	if c2.ErrorText == "" {
		t.Fatalf("expected codex turn 2 error, got %+v", c2)
	}
	if strings.Contains(c2.ErrorText, "STALE_CODEX_STDERR_MARKER") {
		t.Fatalf("stale stderr leaked from turn 1 into codex turn 2 error: %q", c2.ErrorText)
	}
	if !strings.Contains(c2.ErrorText, "FRESH_CODEX_STDERR_MARKER") {
		t.Fatalf("expected fresh turn 2 stderr in codex error, got %q", c2.ErrorText)
	}
}

func TestPiResponseDataTextMarksSessionUnhealthy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal 0 liveness check is POSIX-only")
	}
	dir := t.TempDir()
	piBin := buildPoolMockBinary(t, dir, "pi-pool")
	piTurns := filepath.Join(dir, "pi-pool.turns.jsonl")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": piBin}
	mgr.Timeout = 10 * time.Second

	type recT struct {
		PID int    `json:"pid"`
		ID  string `json:"id"`
	}

	ctx := WithCLIBridgeTaskID(context.Background(), "task-early-resp")
	r1 := mgr.Handle(ctx, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "EARLY_RESPONSE_DATA_TEXT"})
	if r1.ErrorText != "" || !strings.HasPrefix(r1.ReplyText, "early pid=") {
		t.Fatalf("expected early data.text reply, got %+v", r1)
	}
	pid1 := readJSONLines[recT](t, piTurns)[0].PID
	waitForProcessGone(t, pid1, 3*time.Second)

	r2 := mgr.Handle(ctx, ipc.CLIBridgeRequest{Action: "turn", AgentID: "pi", ModelID: "m1", Prompt: "fresh-turn"})
	if r2.ErrorText != "" {
		t.Fatalf("turn 2 failed: %+v", r2)
	}
	if strings.Contains(r2.ReplyText, "LEFTOVER_FRAME") {
		t.Fatalf("leftover frame leaked into turn 2: %q", r2.ReplyText)
	}
	recs := readJSONLines[recT](t, piTurns)
	if len(recs) != 2 || recs[1].PID == pid1 || recs[1].ID != "1" {
		t.Fatalf("expected fresh PID and id=1 after early response.data.text, got %+v", recs)
	}
}

func TestPiConcurrentCloseTaskDuringActiveTurnNoRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sleep child")
	}
	dir := t.TempDir()
	piBin := buildPoolMockBinary(t, dir, "pi-pool")
	turnLogFile := filepath.Join(dir, "pi-pool.turns.jsonl")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": piBin}
	mgr.Timeout = 10 * time.Second

	for i := 0; i < 6; i++ {
		taskID := fmt.Sprintf("task-race-%d", i)
		ctx := WithCLIBridgeTaskID(context.Background(), taskID)
		beforeLines := countLines(t, turnLogFile)
		turnDone := make(chan ipc.CLIBridgeResponse, 1)
		go func() {
			turnDone <- mgr.Handle(ctx, ipc.CLIBridgeRequest{
				Action:  "turn",
				AgentID: "pi",
				ModelID: "m1",
				Prompt:  "HANG_WITH_CHILD",
			})
		}()

		// Wait until the subprocess actually entered the active HANG_WITH_CHILD turn before closing.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && countLines(t, turnLogFile) <= beforeLines {
			time.Sleep(10 * time.Millisecond)
		}
		if countLines(t, turnLogFile) <= beforeLines {
			mgr.CloseTask(taskID)
			t.Fatalf("iteration %d: mock pi never entered active turn", i)
		}
		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			mgr.CloseTask(taskID)
		}()

		select {
		case <-turnDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: active turn hung after CloseTask", i)
		}
		select {
		case <-closeDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("iteration %d: CloseTask hung", i)
		}
	}
}

func TestPiRPCOfficialTerminationProtocolAndIDLessEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signal 0 liveness check is POSIX-only")
	}
	dir := t.TempDir()
	bin := buildPoolMockBinary(t, dir, "pi-pool")
	turnLogFile := filepath.Join(dir, "pi-pool.turns.jsonl")

	mgr := NewBridgeManager()
	defer mgr.Close()
	mgr.BinaryOverrides = map[string]string{"pi": bin}
	mgr.Timeout = 10 * time.Second

	type piTurnRec struct {
		PID     int    `json:"pid"`
		ID      string `json:"id"`
		HistLen int    `json:"histLen"`
		Msg     string `json:"msg"`
	}

	// (a) 3 consecutive pooled turns using ID-less Pi 1.10.0 sequence reuse exact same PID with zero cross-talk.
	ctx := WithCLIBridgeTaskID(context.Background(), "task-idless")
	var replies []string
	for i := 1; i <= 3; i++ {
		resp := mgr.Handle(ctx, ipc.CLIBridgeRequest{
			Action:  "turn",
			AgentID: "pi",
			ModelID: "m1",
			Prompt:  fmt.Sprintf("REAL_PI_IDLESS-%d", i),
		})
		if resp.ErrorText != "" {
			t.Fatalf("idless turn %d failed: %+v", i, resp)
		}
		replies = append(replies, resp.ReplyText)
	}
	recs := readJSONLines[piTurnRec](t, turnLogFile)
	if len(recs) != 3 {
		t.Fatalf("expected 3 turn records, got %d: %+v", len(recs), recs)
	}
	pid := recs[0].PID
	for i, wantID := range []string{"1", "2", "3"} {
		if recs[i].PID != pid || recs[i].ID != wantID || recs[i].HistLen != i+1 {
			t.Fatalf("turn %d mismatch: rec=%+v wantPID=%d wantID=%s", i+1, recs[i], pid, wantID)
		}
	}
	if !strings.Contains(replies[2], "hist=REAL_PI_IDLESS-1|REAL_PI_IDLESS-2|REAL_PI_IDLESS-3") {
		t.Fatalf("unexpected idless reply: %q", replies[2])
	}

	// (b) agent_end(willRetry:true) followed by retry turn -> agent_end(willRetry:false) -> agent_settled(aborted:false).
	retryResp := mgr.Handle(ctx, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "m1",
		Prompt:  "PI_RETRY_SEQUENCE",
	})
	if retryResp.ErrorText != "" || !strings.HasPrefix(retryResp.ReplyText, fmt.Sprintf("retried pid=%d id=4", pid)) {
		t.Fatalf("expected retry turn to succeed on same pid %d id=4, got %+v", pid, retryResp)
	}

	// (c) response with data.disposition == "handled" returns immediately without waiting for agent_settled.
	start := time.Now()
	handledResp := mgr.Handle(ctx, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "m1",
		Prompt:  "PI_DISPOSITION_HANDLED",
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("disposition=handled took too long (%v); should return immediately", elapsed)
	}
	if handledResp.ErrorText != "" {
		t.Fatalf("disposition=handled failed: %+v", handledResp)
	}
	if !processAlive(pid) {
		t.Fatalf("expected session pid %d to remain reusable after disposition=handled", pid)
	}

	// (d) agent_settled(aborted:true) returns error and discards the session.
	abortResp := mgr.Handle(ctx, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "m1",
		Prompt:  "PI_AGENT_SETTLED_ABORTED",
	})
	if abortResp.ErrorText == "" || !strings.Contains(strings.ToLower(abortResp.ErrorText), "aborted") {
		t.Fatalf("expected aborted error on agent_settled(aborted:true), got %+v", abortResp)
	}
	waitForProcessGone(t, pid, 3*time.Second)

	// Next turn spawns a brand-new PID with id=1.
	afterAbort := mgr.Handle(ctx, ipc.CLIBridgeRequest{
		Action:  "turn",
		AgentID: "pi",
		ModelID: "m1",
		Prompt:  "REAL_PI_IDLESS-after",
	})
	if afterAbort.ErrorText != "" {
		t.Fatalf("turn after aborted session failed: %+v", afterAbort)
	}
	recs = readJSONLines[piTurnRec](t, turnLogFile)
	last := recs[len(recs)-1]
	if last.PID == pid || last.ID != "1" {
		t.Fatalf("expected fresh PID and id=1 after aborted session, got %+v (old pid=%d)", last, pid)
	}

	// Verify idle benign agent_settled guard strictly rejects error/tool/aborted frames.
	if !isBenignIdlePiAgentSettled([]byte(`{"type":"agent_settled"}`)) {
		t.Fatal("expected bare agent_settled to be benign")
	}
	if !isBenignIdlePiAgentSettled([]byte(`{"type":"agent_settled","aborted":false}`)) {
		t.Fatal("expected agent_settled(aborted:false) to be benign")
	}
	for _, bad := range []string{
		`{"type":"agent_settled","aborted":true}`,
		`{"type":"agent_settled","aborted":false,"error":"boom"}`,
		`{"type":"agent_settled","aborted":false,"toolName":"bash"}`,
		`{"type":"agent_end"}`,
		`{"type":"message_update"}`,
	} {
		if isBenignIdlePiAgentSettled([]byte(bad)) {
			t.Fatalf("expected %s to NOT be treated as benign idle agent_settled", bad)
		}
	}
}

func TestProbeCachePositiveNegativeTTLAndUncachedTransientHelpErr(t *testing.T) {
	dir := t.TempDir()
	piBin := buildPoolMockBinary(t, dir, "pi-pool")
	codexBin := buildPoolMockBinary(t, dir, "codex-pool")
	piHelpCount := filepath.Join(dir, "pi-pool.helpcount")
	piFailHelp := filepath.Join(dir, "pi-pool.failhelp")
	codexHelpCount := filepath.Join(dir, "codex-pool.helpcount")
	codexFailHelp := filepath.Join(dir, "codex-pool.failhelp")

	cache := newCLIProbeCache()
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	cache.nowFunc = func() time.Time { return now }

	// 1. Positive TTL = 15m, negative TTL = 30s.
	posKey := binaryProbeKey{agentID: "pi", realPath: "/tmp/pos", mtimeUnixNano: 1, sizeBytes: 10}
	negKey := binaryProbeKey{agentID: "pi", realPath: "/tmp/neg", mtimeUnixNano: 2, sizeBytes: 20}
	cache.setCaps(context.Background(), posKey, piProbeCaps{ResolvedPath: "/tmp/pos"}, nil)
	cache.setCaps(context.Background(), negKey, nil, ErrCLIToolLockUnsupported)

	now = now.Add(29 * time.Second)
	if _, _, hit := cache.getCaps(negKey); !hit {
		t.Fatal("expected negative probe cache hit before 30s TTL")
	}
	now = now.Add(1 * time.Second)
	if _, _, hit := cache.getCaps(negKey); hit {
		t.Fatal("expected negative probe cache expired at 30s TTL")
	}
	if _, _, hit := cache.getCaps(posKey); !hit {
		t.Fatal("expected positive probe cache still valid at 30s")
	}
	now = now.Add(14*time.Minute + 29*time.Second)
	if _, _, hit := cache.getCaps(posKey); !hit {
		t.Fatal("expected positive probe cache hit at 14m59s")
	}
	now = now.Add(1 * time.Second)
	if _, _, hit := cache.getCaps(posKey); hit {
		t.Fatal("expected positive probe cache expired at 15m TTL")
	}

	// 2. Transient helpErr on pi MUST NOT be cached.
	if err := os.WriteFile(piFailHelp, []byte("1"), 0o600); err != nil {
		t.Fatalf("write pi failhelp: %v", err)
	}
	pi := &PiRPCBridge{BinaryPath: piBin, Timeout: 5 * time.Second, probeCache: cache}
	if _, err := pi.probeCLI(context.Background()); !errors.Is(err, ErrCLIToolLockUnsupported) {
		t.Fatalf("expected ErrCLIToolLockUnsupported on transient pi help failure, got %v", err)
	}
	if got := countLines(t, piHelpCount); got != 1 {
		t.Fatalf("expected 1 pi help call, got %d", got)
	}
	_ = os.Remove(piFailHelp)
	if _, err := pi.probeCLI(context.Background()); err != nil {
		t.Fatalf("expected pi probe to retry and succeed after transient helpErr, got %v", err)
	}
	if got := countLines(t, piHelpCount); got != 2 {
		t.Fatalf("expected transient pi helpErr not cached (2 help calls), got %d", got)
	}

	// 3. Transient helpErr on codex MUST NOT be cached.
	if err := os.WriteFile(codexFailHelp, []byte("1"), 0o600); err != nil {
		t.Fatalf("write codex failhelp: %v", err)
	}
	codex := &CodexAppServerBridge{BinaryPath: codexBin, Timeout: 5 * time.Second, probeCache: cache}
	if _, err := codex.probeCLI(context.Background()); !errors.Is(err, ErrCLIToolLockUnsupported) {
		t.Fatalf("expected ErrCLIToolLockUnsupported on transient codex help failure, got %v", err)
	}
	if got := countLines(t, codexHelpCount); got != 1 {
		t.Fatalf("expected 1 codex help call, got %d", got)
	}
	_ = os.Remove(codexFailHelp)
	if _, err := codex.probeCLI(context.Background()); err != nil {
		t.Fatalf("expected codex probe to retry and succeed after transient helpErr, got %v", err)
	}
	if got := countLines(t, codexHelpCount); got != 2 {
		t.Fatalf("expected transient codex helpErr not cached (2 help calls), got %d", got)
	}
}
