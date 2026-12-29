//go:build linux

package observe

import (
	"context"
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/web-casa/divemakeup/internal/domain"
)

type stubPWSession struct {
	err error
}

func (s *stubPWSession) Err() error   { return s.err }
func (s *stubPWSession) Close() error { return nil }

func TestLinuxWaylandBackendNeedsPrepare(t *testing.T) {
	b := newLinuxWaylandBackend()
	if !b.NeedsPrepare() {
		t.Fatal("fresh linuxWaylandBackend must report NeedsPrepare() == true")
	}

	b.mu.Lock()
	b.prepared = true
	b.mu.Unlock()
	if !b.NeedsPrepare() {
		t.Fatal("prepared backend with zero streams must still report NeedsPrepare() == true")
	}

	b.mu.Lock()
	b.streams = []portalStreamMeta{{nodeID: 42, displayID: "HDMI-A-1"}}
	b.mu.Unlock()
	if b.NeedsPrepare() {
		t.Fatal("prepared backend with active streams must report NeedsPrepare() == false")
	}

	b.mu.Lock()
	b.pwSession = &stubPWSession{err: errors.New("pipewire core disconnected")}
	b.mu.Unlock()
	if !b.NeedsPrepare() {
		t.Fatal("prepared backend with sessionErr != nil must report NeedsPrepare() == true")
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if b.NeedsPrepare() {
		t.Fatal("closed backend must report NeedsPrepare() == false")
	}
}

func TestLinuxWaylandBackendActiveWindowDualMonitorUnion(t *testing.T) {
	ctx := context.Background()

	t.Run("before_stream_setup_uses_enumerate_outputs_union", func(t *testing.T) {
		enumCalls := 0
		b := newLinuxWaylandBackendWithOptions(linuxWaylandOptions{
			isLocked: func(context.Context, *dbus.Conn) bool { return false },
			enumerateOutputs: func(context.Context) ([]domain.DisplayInfo, error) {
				enumCalls++
				return []domain.DisplayInfo{
					{ID: "DP-1", LogicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864}},
					{ID: "DP-2", LogicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152}},
				}, nil
			},
		})
		win, _, err := b.ActiveWindow(ctx, nil)
		if err != nil {
			t.Fatalf("ActiveWindow: %v", err)
		}
		if enumCalls != 1 {
			t.Fatalf("expected enumerateOutputs called once, got %d", enumCalls)
		}
		want := domain.Rect{X: 0, Y: 0, Width: 3584, Height: 1152}
		if win.Bounds != want {
			t.Fatalf("expected union bounds %+v, got %+v", want, win.Bounds)
		}
	})

	t.Run("multiple_streams_union_without_enumerate", func(t *testing.T) {
		enumCalls := 0
		b := newLinuxWaylandBackendWithOptions(linuxWaylandOptions{
			isLocked: func(context.Context, *dbus.Conn) bool { return false },
			enumerateOutputs: func(context.Context) ([]domain.DisplayInfo, error) {
				enumCalls++
				return nil, errors.New("should not enumerate when streams have valid bounds")
			},
		})
		b.mu.Lock()
		b.streams = []portalStreamMeta{
			{nodeID: 1, displayID: "DP-1", display: domain.DisplayInfo{ID: "DP-1", LogicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864}}},
			{nodeID: 2, displayID: "DP-2", display: domain.DisplayInfo{ID: "DP-2", LogicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152}}},
		}
		b.mu.Unlock()
		win, _, err := b.ActiveWindow(ctx, nil)
		if err != nil {
			t.Fatalf("ActiveWindow: %v", err)
		}
		if enumCalls != 0 {
			t.Fatalf("enumerateOutputs must not be called when streams provide valid bounds, got %d", enumCalls)
		}
		want := domain.Rect{X: 0, Y: 0, Width: 3584, Height: 1152}
		if win.Bounds != want {
			t.Fatalf("expected union bounds %+v, got %+v", want, win.Bounds)
		}
	})

	t.Run("negative_origin_and_offset_union", func(t *testing.T) {
		got := unionDisplayLogicalBounds([]domain.Rect{
			{X: -1920, Y: 0, Width: 1920, Height: 1080},
			{X: 0, Y: -200, Width: 2560, Height: 1440},
		})
		want := domain.Rect{X: -1920, Y: -200, Width: 4480, Height: 1440}
		if got != want {
			t.Fatalf("expected union bounds %+v, got %+v", want, got)
		}
	})

	t.Run("invalid_streams_fallback_to_enumerate_outputs_union", func(t *testing.T) {
		b := newLinuxWaylandBackendWithOptions(linuxWaylandOptions{
			isLocked: func(context.Context, *dbus.Conn) bool { return false },
			enumerateOutputs: func(context.Context) ([]domain.DisplayInfo, error) {
				return []domain.DisplayInfo{
					{ID: "DP-1", LogicalBounds: domain.Rect{}},
					{ID: "DP-2", LogicalBounds: domain.Rect{X: 100, Y: 50, Width: 1920, Height: 1080}},
					{ID: "DP-3", LogicalBounds: domain.Rect{X: 2020, Y: 50, Width: 1280, Height: 720}},
				}, nil
			},
		})
		b.mu.Lock()
		b.streams = []portalStreamMeta{
			{nodeID: 1, displayID: "DP-1", display: domain.DisplayInfo{ID: "DP-1", LogicalBounds: domain.Rect{}}},
		}
		b.mu.Unlock()
		win, _, err := b.ActiveWindow(ctx, nil)
		if err != nil {
			t.Fatalf("ActiveWindow: %v", err)
		}
		want := domain.Rect{X: 100, Y: 50, Width: 3200, Height: 1080}
		if win.Bounds != want {
			t.Fatalf("expected fallback union bounds %+v, got %+v", want, win.Bounds)
		}
	})
}
