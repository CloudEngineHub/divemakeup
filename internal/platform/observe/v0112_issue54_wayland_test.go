package observe

import (
	"context"
	"image"
	"image/color"
	"slices"
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/ports"
	"github.com/web-casa/divemakeup/internal/privacy"
)

type waylandDualBackend struct {
	displays    []domain.DisplayInfo
	win         domain.WindowIdentity
	frames      map[string]*image.RGBA
	capturedIDs []string
}

func (w *waylandDualBackend) Name() string { return "linux-wayland-portal-pipewire" }
func (w *waylandDualBackend) Displays(context.Context) ([]domain.DisplayInfo, error) {
	return w.displays, nil
}
func (w *waylandDualBackend) ActiveWindow(context.Context, []int) (domain.WindowIdentity, *domain.WindowIdentity, error) {
	return w.win, nil, nil
}
func (w *waylandDualBackend) ActiveDisplayID(_ context.Context, displays []domain.DisplayInfo, _ domain.WindowIdentity) string {
	for _, d := range displays {
		if d.IsPrimary {
			return d.ID
		}
	}
	if len(displays) > 0 {
		return displays[0].ID
	}
	return ""
}
func (w *waylandDualBackend) CaptureDisplays(_ context.Context, displays []domain.DisplayInfo, _ []int, _ []uint64, _ SensitiveClassifier) ([]privacy.RawDisplayFrame, error) {
	w.capturedIDs = w.capturedIDs[:0]
	out := make([]privacy.RawDisplayFrame, 0, len(displays))
	for _, d := range displays {
		w.capturedIDs = append(w.capturedIDs, d.ID)
		out = append(out, privacy.RawDisplayFrame{
			Display:   d,
			Image:     w.frames[d.ID],
			Exclusion: privacy.ExclusionFallbackMasked,
		})
	}
	return out, nil
}
func (w *waylandDualBackend) Close() error { return nil }

func issue54SolidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestIssue54WaylandDesktopIncludesAllDisplaysForUnrestrictedFollowActive(t *testing.T) {
	dp1 := domain.DisplayInfo{
		ID:             "DP-1",
		IsPrimary:      true,
		PhysicalBounds: domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
		LogicalBounds:  domain.Rect{X: 0, Y: 0, Width: 1536, Height: 864},
		ScaleFactor:    1.0,
	}
	dp2 := domain.DisplayInfo{
		ID:             "DP-2",
		IsPrimary:      false,
		PhysicalBounds: domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
		LogicalBounds:  domain.Rect{X: 1536, Y: 0, Width: 2048, Height: 1152},
		ScaleFactor:    1.0,
	}
	union := domain.Rect{X: 0, Y: 0, Width: 3584, Height: 1152}
	backend := &waylandDualBackend{
		displays: []domain.DisplayInfo{dp1, dp2},
		win: domain.WindowIdentity{
			WindowID:  "wayland-desktop",
			AppID:     "wayland-compositor",
			Bounds:    union,
			Integrity: domain.IntegrityMedium,
		},
		frames: map[string]*image.RGBA{
			"DP-1": issue54SolidRGBA(1536, 864, color.RGBA{R: 25, G: 65, B: 115, A: 255}),
			"DP-2": issue54SolidRGBA(2048, 1152, color.RGBA{R: 45, G: 95, B: 145, A: 255}),
		},
	}
	obs := newWithBackend(backend, Options{})
	defer obs.Close()

	ctx := context.Background()
	unrestricted := ports.CaptureRequest{
		SessionID: "sess-wl-54",
		Epoch:     1,
		ShareMode: domain.ShareFollowActive,
	}

	// 1. Image-free CaptureMetadata includes BOTH tiles so monitor-2 actions succeed before portal setup.
	metaSnap, err := obs.CaptureMetadata(ctx, unrestricted)
	if err != nil {
		t.Fatalf("CaptureMetadata failed: %v", err)
	}
	if len(metaSnap.Layout.Tiles) != 2 {
		t.Fatalf("expected 2 tiles in unrestricted Wayland CaptureMetadata, got %+v", metaSnap.Layout.Tiles)
	}
	if metaSnap.Layout.Tiles[0].DisplayID != "DP-1" || metaSnap.Layout.Tiles[1].DisplayID != "DP-2" {
		t.Fatalf("unexpected tile IDs: %+v", metaSnap.Layout.Tiles)
	}
	if len(backend.capturedIDs) != 0 {
		t.Fatalf("CaptureMetadata must perform 0 pixel captures, got %v", backend.capturedIDs)
	}
	if !metaSnap.Layout.Tiles[1].ContainsDesktopPoint(domain.Point{X: 2560, Y: 500}, false) {
		t.Fatalf("monitor-2 tile must contain (2560,500): %+v", metaSnap.Layout.Tiles[1])
	}
	if metaSnap.Layout.Tiles[0].ContainsDesktopPoint(domain.Point{X: 500, Y: 1000}, false) ||
		metaSnap.Layout.Tiles[1].ContainsDesktopPoint(domain.Point{X: 500, Y: 1000}, false) {
		t.Fatal("L-shaped dead-space gap (500,1000) must remain outside all tiles")
	}

	// 2. Full Capture (e.g. GNOME/KDE dual separate portal streams) also captures & composites BOTH tiles.
	fullSnap, err := obs.Capture(ctx, unrestricted)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if !slices.Equal(backend.capturedIDs, []string{"DP-1", "DP-2"}) {
		t.Fatalf("expected both streams captured, got %v", backend.capturedIDs)
	}
	if len(fullSnap.Layout.Tiles) != 2 {
		t.Fatalf("expected 2 tiles in full Capture, got %+v", fullSnap.Layout.Tiles)
	}
	if metaSnap.Layout.EncodedSize != fullSnap.Layout.EncodedSize ||
		metaSnap.Layout.Tiles[0].TileRect != fullSnap.Layout.Tiles[0].TileRect ||
		metaSnap.Layout.Tiles[1].TileRect != fullSnap.Layout.Tiles[1].TileRect {
		t.Fatalf("CaptureMetadata layout diverged from Capture: meta=%+v full=%+v", metaSnap.Layout, fullSnap.Layout)
	}

	// 3. Explicit restrictions MUST remain strictly enforced (pinned, empty slice, subset).
	pinned, err := obs.CaptureMetadata(ctx, ports.CaptureRequest{
		SessionID:            "sess-wl-54",
		Epoch:                1,
		ShareMode:            domain.SharePinnedDisplay,
		AuthorizedDisplayIDs: []string{"DP-1"},
	})
	if err != nil || len(pinned.Layout.Tiles) != 1 || pinned.Layout.Tiles[0].DisplayID != "DP-1" {
		t.Fatalf("SharePinnedDisplay([DP-1]) must stay single-tile: tiles=%+v err=%v", pinned.Layout.Tiles, err)
	}
	if _, err := obs.CaptureMetadata(ctx, ports.CaptureRequest{
		SessionID:            "sess-wl-54",
		Epoch:                1,
		ShareMode:            domain.ShareFollowActive,
		AuthorizedDisplayIDs: []string{},
	}); err == nil {
		t.Fatal("ShareFollowActive([]) must still fail closed")
	}
	subset, err := obs.CaptureMetadata(ctx, ports.CaptureRequest{
		SessionID:            "sess-wl-54",
		Epoch:                1,
		ShareMode:            domain.ShareFollowActive,
		AuthorizedDisplayIDs: []string{"DP-1"},
	})
	if err != nil || len(subset.Layout.Tiles) != 1 || subset.Layout.Tiles[0].DisplayID != "DP-1" {
		t.Fatalf("ShareFollowActive([DP-1]) must stay single-tile: tiles=%+v err=%v", subset.Layout.Tiles, err)
	}

	// 4. Non-Wayland windows MUST keep standard single active-display ShareFollowActive semantics.
	backend.win = domain.WindowIdentity{
		WindowID:  "win-safari",
		AppID:     "com.apple.Safari",
		PID:       42,
		Bounds:    domain.Rect{X: 50, Y: 50, Width: 800, Height: 600},
		Integrity: domain.IntegrityMedium,
	}
	nonWL, err := obs.CaptureMetadata(ctx, unrestricted)
	if err != nil || len(nonWL.Layout.Tiles) != 1 || nonWL.Layout.Tiles[0].DisplayID != "DP-1" {
		t.Fatalf("non-Wayland window must remain single active tile, got tiles=%+v err=%v", nonWL.Layout.Tiles, err)
	}
}
