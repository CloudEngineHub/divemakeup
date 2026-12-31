package executor

import "testing"

func TestWaveA5PrivacyClipboardMarkersAndIntegrityInfo(t *testing.T) {
	if macPasteboardTransientType != "org.nspasteboard.TransientType" {
		t.Fatalf("unexpected macPasteboardTransientType: %q", macPasteboardTransientType)
	}
	if macPasteboardConcealedType != "org.nspasteboard.ConcealedType" {
		t.Fatalf("unexpected macPasteboardConcealedType: %q", macPasteboardConcealedType)
	}
	if winClipboardExcludeMonitorFormat != "ExcludeClipboardContentFromMonitorProcessing" {
		t.Fatalf("unexpected winClipboardExcludeMonitorFormat: %q", winClipboardExcludeMonitorFormat)
	}
	if winClipboardCanIncludeHistoryFormat != "CanIncludeInClipboardHistory" {
		t.Fatalf("unexpected winClipboardCanIncludeHistoryFormat: %q", winClipboardCanIncludeHistoryFormat)
	}
	blocked, tRID, sRID, err := probeWindowsHigherIntegrity(0)
	if blocked || tRID != 0 || sRID != 0 || err != nil {
		t.Fatalf("probeWindowsHigherIntegrity(0) = (%v, %d, %d, %v), want (false, 0, 0, nil)", blocked, tRID, sRID, err)
	}
	info := IntegrityInfo{RID: 0x2000, Known: true}
	if !info.Known || info.RID != 0x2000 {
		t.Fatalf("unexpected IntegrityInfo: %+v", info)
	}
}
