package launcher

import (
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ipc"
)

func TestV092RunExecTaskPointerBootstrap(t *testing.T) {
	if buildflags.DisableControlledExecution {
		t.Skip("controlled execution disabled on this build")
	}

	orch, _, _, uiBin, _ := setupV092ExecTestHarnessWithProvision(t, "")
	vp := ipc.VerifiedPrincipal{
		PrincipalID: "ui-test",
		Role:        domain.RoleUI,
		Peer:        ipc.PeerIdentity{PID: os.Getpid(), BinaryPath: uiBin},
	}

	// NaN / Inf pointer values passed directly to handleRunExecTask are ignored cleanly without panic.
	for _, tc := range []struct {
		name string
		x, y float64
	}{
		{"nan_x", math.NaN(), 100},
		{"inf_y", 100, math.Inf(1)},
		{"neg_inf_x", math.Inf(-1), 50},
	} {
		resp, err := orch.handleRunExecTask(vp, ipc.UserIntentRequest{
			Action:     "run_exec_task",
			Prompt:     "bad ptr " + tc.name,
			ShareMode:  "follow_active",
			HasPointer: true,
			PointerX:   tc.x,
			PointerY:   tc.y,
		})
		if err != nil {
			t.Fatalf("handleRunExecTask(%s): %v", tc.name, err)
		}
		if resp.ExecTask == nil || resp.ExecTask.JobID == "" {
			t.Fatalf("expected job ID for %s", tc.name)
		}
		orch.mu.Lock()
		job := orch.activeExecJob
		orch.mu.Unlock()
		if job != nil {
			job.markCancelled()
			<-job.done
		}
	}
}

func TestV092DiskFullDetectionAndNormalization(t *testing.T) {
	positive := []error{
		errors.New("write /secret/path: no space left on device"),
		errors.New("There is not enough space on the disk."),
		errors.New("Disk Full"),
		errors.New("insufficient disk space"),
		errors.New("disk_full: write temp"),
		errLocalDiskFull,
	}
	for _, err := range positive {
		if !isDiskFullError(err) {
			t.Fatalf("expected isDiskFullError(%q) == true", err)
		}
		norm := normalizeDiskFullError("write temp archive", err)
		if !strings.HasPrefix(norm.Error(), "disk_full: ") {
			t.Fatalf("expected disk_full: prefix, got %q", norm.Error())
		}
		if strings.Contains(norm.Error(), "/secret/path") {
			t.Fatalf("normalized error leaked raw path: %q", norm.Error())
		}
	}

	negative := []error{
		nil,
		errors.New("dial tcp 127.0.0.1:443: i/o timeout"),
		errors.New("connection refused"),
		errors.New("http 503 service unavailable"),
	}
	for _, err := range negative {
		if isDiskFullError(err) {
			t.Fatalf("expected isDiskFullError(%v) == false", err)
		}
		if got := normalizeDiskFullError("op", err); got != err {
			t.Fatalf("expected non-disk-full error unchanged, got %v want %v", got, err)
		}
	}

	// LocalLLM wrappers preserve errLocalDiskFull and stable disk_full: prefix while keeping
	// classifyLocalLLMError backward-compatible ("local_disk_full").
	llmDiskErr := wrapLocalLLMDiskIO("write temp", errors.New("no space left on device"))
	if !errors.Is(llmDiskErr, errLocalDiskFull) {
		t.Fatalf("expected errors.Is(errLocalDiskFull), got %v", llmDiskErr)
	}
	if !strings.HasPrefix(llmDiskErr.Error(), "disk_full: ") {
		t.Fatalf("expected disk_full: prefix from wrapLocalLLMDiskIO, got %q", llmDiskErr.Error())
	}
	if got := classifyLocalLLMError(llmDiskErr); got != "local_disk_full" {
		t.Fatalf("classifyLocalLLMError(llmDiskErr) = %q, want local_disk_full", got)
	}
	llmIOErr := wrapLocalLLMDiskIO("write temp", errors.New("permission denied"))
	if !errors.Is(llmIOErr, errLocalDiskIO) || errors.Is(llmIOErr, errLocalDiskFull) {
		t.Fatalf("expected non-disk-full IO error to wrap errLocalDiskIO only, got %v", llmIOErr)
	}
}
