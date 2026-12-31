package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mygoui "github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/engine/realtime"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
	"github.com/web-casa/divemakeup/internal/media"
	"github.com/web-casa/divemakeup/internal/notes"
)

func TestCopilotNotes_SourceBadgeHonestyAndGate2dHygiene(t *testing.T) {
	cases := []struct {
		name            string
		storeBuild      bool
		sysAudioEnabled bool
		want            string
	}{
		{"store_sys_true", true, true, "copilot_source_mic_only_store"},
		{"store_sys_false", true, false, "copilot_source_mic_only_store"},
		{"direct_sys_true", false, true, "copilot_source_dual_mix"},
		{"direct_sys_false", false, false, "copilot_source_mic_only_direct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SourceBadgeKey(tc.storeBuild, tc.sysAudioEnabled); got != tc.want {
				t.Fatalf("SourceBadgeKey(%v, %v) = %q, want %q", tc.storeBuild, tc.sysAudioEnabled, got, tc.want)
			}
		})
	}

	// Store build controller ignores SystemAudioOn and UpdateAudioSource(true).
	storeCtrl, err := NewCopilotNotesController(CopilotNotesOptions{
		StoreBuild:    true,
		SystemAudioOn: true,
	})
	if err != nil {
		t.Fatalf("NewCopilotNotesController(store): %v", err)
	}
	storeCtrl.UpdateAudioSource(true)
	snap := storeCtrl.Snapshot()
	if snap.DualSourceActive || snap.SourceBadgeKey != "copilot_source_mic_only_store" {
		t.Fatalf("store build must stay mic-only, got %+v", snap)
	}

	// Direct build honors UpdateAudioSource transitions honestly.
	directCtrl, err := NewCopilotNotesController(CopilotNotesOptions{
		StoreBuild:    false,
		SystemAudioOn: false,
	})
	if err != nil {
		t.Fatalf("NewCopilotNotesController(direct): %v", err)
	}
	if got := directCtrl.Snapshot().SourceBadgeKey; got != "copilot_source_mic_only_direct" {
		t.Fatalf("direct mic-only badge = %q", got)
	}
	directCtrl.UpdateAudioSource(true)
	if got := directCtrl.Snapshot().SourceBadgeKey; got != "copilot_source_dual_mix" {
		t.Fatalf("direct dual-mix badge = %q", got)
	}

	// All 8 concrete languages must be populated for every v0120FallbackDict key.
	for key, entry := range v0120FallbackDict {
		for _, lang := range AllConcreteLanguages() {
			if val := strings.TrimSpace(entry.pick(lang)); val == "" || val == key {
				t.Fatalf("v0120FallbackDict[%q][%s] is empty or fallback key: %q", key, lang, val)
			}
		}
	}

	// Gate 2d static check on copilot_notes.go.
	srcBytes, err := os.ReadFile("copilot_notes.go")
	if err != nil {
		t.Fatalf("read copilot_notes.go: %v", err)
	}
	src := string(srcBytes)
	for _, forbidden := range []string{
		"internal/ipc",
		"internal/broker",
		"internal/executor",
		`"os/exec"`,
		`"unsafe"`,
		`"syscall"`,
		"mygo.Clipboard",
		"mygo.Shell",
		"KindSystem",
		"SystemAudio: true",
	} {
		if strings.Contains(src, forbidden) {
			t.Fatalf("copilot_notes.go must not reference forbidden symbol %q", forbidden)
		}
	}
}

func TestCopilotNotes_RollingBufferSummaryAndSensitivePause(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	var sumCalls atomic.Int32
	blockSum := make(chan struct{})
	sumStarted := make(chan struct{})
	var blockOnce bool
	var blockMu sync.Mutex

	ctrl, err := NewCopilotNotesController(CopilotNotesOptions{
		MaxEntries:      3,
		SummaryInterval: 10 * time.Second, // must clamp up to 60s
		NowFn:           nowFn,
		Summarizer: func(ctx context.Context, transcript string) (CopilotSummaryResult, error) {
			sumCalls.Add(1)
			blockMu.Lock()
			doBlock := blockOnce
			blockOnce = false
			blockMu.Unlock()
			if doBlock {
				close(sumStarted)
				<-blockSum
			}
			return CopilotSummaryResult{
				KeyPoints:   []string{"Aligned Q1 goals"},
				ActionItems: []string{"Send recap email"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCopilotNotesController: %v", err)
	}
	if got := ctrl.Snapshot().SummaryInterval; got != MinCopilotSummaryInterval {
		t.Fatalf("SummaryInterval clamped = %v, want %v", got, MinCopilotSummaryInterval)
	}

	ctrl.Start()
	// Append 4 entries; rolling cap of 3 drops oldest.
	if ctrl.AppendTranscript("line one", 20*time.Second) {
		t.Fatal("should not trigger summary at 20s")
	}
	now = now.Add(5 * time.Second)
	if ctrl.AppendTranscript("line two", 20*time.Second) {
		t.Fatal("should not trigger summary at 40s")
	}
	now = now.Add(5 * time.Second)
	if !ctrl.AppendTranscript("line three", 25*time.Second) {
		t.Fatal("expected summary trigger at 65s accumulated speech")
	}
	now = now.Add(5 * time.Second)
	ctrl.AppendTranscript("line four", 5*time.Second)

	snap := ctrl.Snapshot()
	if len(snap.Entries) != 3 || snap.Entries[0].Text != "line two" || snap.Entries[2].Text != "line four" {
		t.Fatalf("unexpected rolling entries: %+v", snap.Entries)
	}
	// Ensure zero fabricated speaker diarization labels exist in formatted transcript.
	formatted := formatTranscriptLines(snap.Entries)
	if strings.Contains(formatted, "Speaker ") || strings.Contains(formatted, "说话人") {
		t.Fatalf("transcript must not fabricate speaker labels: %q", formatted)
	}

	// Sensitive pause blocks outbound summary trigger AND RequestSummary.
	ctrl.SetSensitivePause(true)
	if ctrl.AppendTranscript("secret command", 90*time.Second) {
		t.Fatal("sensitive pause must suppress periodic summary trigger")
	}
	if _, err := ctrl.RequestSummary(context.Background()); !errors.Is(err, ErrCopilotSensitivePaused) {
		t.Fatalf("expected ErrCopilotSensitivePaused, got %v", err)
	}
	if sumCalls.Load() != 0 {
		t.Fatalf("summarizer must not be called while sensitive paused, got %d", sumCalls.Load())
	}

	// Lifting sensitive pause allows RequestSummary and resets accumulated speech.
	ctrl.SetSensitivePause(false)
	res, err := ctrl.RequestSummary(context.Background())
	if err != nil {
		t.Fatalf("RequestSummary: %v", err)
	}
	if len(res.KeyPoints) != 1 || len(res.ActionItems) != 1 {
		t.Fatalf("unexpected summary result: %+v", res)
	}
	if got := ctrl.Snapshot().AccumulatedSpeech; got != 0 {
		t.Fatalf("expected accumulated speech reset to 0, got %v", got)
	}

	// In-flight summary context canceled immediately and discarded fail-closed if sensitive pause engages mid-flight.
	blockMu.Lock()
	blockOnce = true
	blockMu.Unlock()
	errCh := make(chan error, 1)
	go func() {
		_, e := ctrl.RequestSummary(context.Background())
		errCh <- e
	}()
	<-sumStarted
	ctrl.SetSensitivePause(true)
	close(blockSum)
	if err := <-errCh; !errors.Is(err, ErrCopilotSensitivePaused) {
		t.Fatalf("expected fail-closed ErrCopilotSensitivePaused for in-flight summary, got %v", err)
	}

	// Verify immediate ctx cancellation on SetSensitivePause(true) and single-flight superseding order.
	ctrl.SetSensitivePause(false)
	var firstCanceled atomic.Bool
	firstStarted := make(chan struct{})
	secondDone := make(chan struct{})
	var callNum atomic.Int32
	ctrl.SetSummarizer(func(ctx context.Context, _ string) (CopilotSummaryResult, error) {
		n := callNum.Add(1)
		if n == 1 {
			close(firstStarted)
			<-ctx.Done()
			firstCanceled.Store(true)
			return CopilotSummaryResult{KeyPoints: []string{"stale-1"}}, ctx.Err()
		}
		if n == 2 {
			close(secondDone)
			return CopilotSummaryResult{KeyPoints: []string{"fresh-2"}}, nil
		}
		close(firstStarted)
		<-ctx.Done()
		return CopilotSummaryResult{}, ctx.Err()
	})
	firstErrCh := make(chan error, 1)
	go func() {
		_, e := ctrl.RequestSummary(context.Background())
		firstErrCh <- e
	}()
	<-firstStarted
	res2, err2 := ctrl.RequestSummary(context.Background())
	<-secondDone
	if err2 != nil || len(res2.KeyPoints) != 1 || res2.KeyPoints[0] != "fresh-2" {
		t.Fatalf("expected newer summary fresh-2, got res=%+v err=%v", res2, err2)
	}
	if err1 := <-firstErrCh; !errors.Is(err1, context.Canceled) || !firstCanceled.Load() {
		t.Fatalf("expected older concurrent summary canceled, got err=%v canceled=%v", err1, firstCanceled.Load())
	}
	if got := ctrl.Snapshot().KeyPoints; len(got) != 1 || got[0] != "fresh-2" {
		t.Fatalf("expected fresh-2 retained without stale overwrite, got %+v", got)
	}
	firstStarted = make(chan struct{})
	thirdErrCh := make(chan error, 1)
	go func() {
		_, e := ctrl.RequestSummary(context.Background())
		thirdErrCh <- e
	}()
	<-firstStarted
	ctrl.SetSensitivePause(true)
	if err3 := <-thirdErrCh; !errors.Is(err3, ErrCopilotSensitivePaused) {
		t.Fatalf("expected SetSensitivePause(true) to cancel in-flight summary and return ErrCopilotSensitivePaused, got %v", err3)
	}
}

func TestCopilotNotes_SaveListReadPauseVsClearHistory(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 11, 30, 0, 0, time.UTC)
	ctrl, err := NewCopilotNotesController(CopilotNotesOptions{
		DataDir:    dir,
		StoreBuild: false,
		NowFn:      func() time.Time { return now },
		Summarizer: func(_ context.Context, _ string) (CopilotSummaryResult, error) {
			return CopilotSummaryResult{
				KeyPoints:   []string{"Ship Wave B.4"},
				ActionItems: []string{"Run gate tests"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCopilotNotesController: %v", err)
	}
	ctrl.Start()
	ctrl.AppendTranscript("Confirm Markdown export format", 15*time.Second)
	if _, err := ctrl.RequestSummary(context.Background()); err != nil {
		t.Fatalf("RequestSummary: %v", err)
	}

	entry, err := ctrl.SaveNote("Wave B4 Sync")
	if err != nil {
		t.Fatalf("SaveNote: %v", err)
	}
	list, err := ctrl.ListHistory()
	if err != nil || len(list) != 1 || list[0].Filename != entry.Filename {
		t.Fatalf("ListHistory = %+v, err=%v", list, err)
	}
	readBack, err := ctrl.ReadNote(entry.Filename)
	if err != nil {
		t.Fatalf("ReadNote: %v", err)
	}
	if readBack.Title != "Wave B4 Sync" || len(readBack.ActionItems) != 1 || readBack.ActionItems[0] != "Run gate tests" {
		t.Fatalf("ReadNote parsed mismatch: %+v", readBack)
	}

	md := FormatMarkdown(readBack)
	if !strings.Contains(md, "## 核心要点") || !strings.Contains(md, "## 待办事项 To-Do") {
		t.Fatalf("FormatMarkdown missing required headers:\n%s", md)
	}

	// Pause must keep rolling transcript AND all saved files on disk.
	ctrl.Pause()
	snap := ctrl.Snapshot()
	if !snap.Paused || len(snap.Entries) != 1 {
		t.Fatalf("Pause should pause and keep transcript, got %+v", snap)
	}
	listAfterPause, err := ctrl.ListHistory()
	if err != nil || len(listAfterPause) != 1 {
		t.Fatalf("Pause must NOT delete saved history files, got %+v err=%v", listAfterPause, err)
	}

	// Resume recording, then invoke ClearHistory with remote clearer (does NOT delete local repo or pause).
	ctrl.Resume()
	var remoteCalled bool
	n, err := ctrl.ClearHistory(context.Background(), func(context.Context) (int, error) {
		remoteCalled = true
		return 7, nil
	})
	if err != nil || n != 7 || !remoteCalled {
		t.Fatalf("remote ClearHistory = (%d, %v), called=%v", n, err, remoteCalled)
	}
	if ctrl.Snapshot().Paused {
		t.Fatal("ClearHistory must not implicitly pause recording")
	}
	if listStill, _ := ctrl.ListHistory(); len(listStill) != 1 {
		t.Fatalf("expected remote clearer path not to mutate local repo directly, got %d files", len(listStill))
	}

	// ClearHistory with nil remote clearer invokes notes.Repository.ClearAll() AND clears in-memory state.
	removed, err := ctrl.ClearHistory(context.Background(), nil)
	if err != nil || removed != 1 {
		t.Fatalf("local ClearHistory = (%d, %v), want (1, nil)", removed, err)
	}
	if after, err := ctrl.ListHistory(); err != nil || len(after) != 0 {
		t.Fatalf("expected empty history after ClearAll, got %+v err=%v", after, err)
	}
	afterSnap := ctrl.Snapshot()
	if len(afterSnap.Entries) != 0 || len(afterSnap.KeyPoints) != 0 || len(afterSnap.ActionItems) != 0 || afterSnap.AccumulatedSpeech != 0 || !afterSnap.LastSummaryAt.IsZero() {
		t.Fatalf("expected in-memory state cleared after ClearHistory, got %+v", afterSnap)
	}
	if _, err := ctrl.SaveNote("Should Be Empty"); err != nil {
		t.Fatalf("SaveNote after clear: %v", err)
	}
	listNew, err := ctrl.ListHistory()
	if err != nil || len(listNew) != 1 {
		t.Fatalf("ListHistory after empty save: %+v err=%v", listNew, err)
	}
	emptyNote, err := ctrl.ReadNote(listNew[0].Filename)
	if err != nil {
		t.Fatalf("ReadNote after clear: %v", err)
	}
	if emptyNote.Transcript != "" || emptyNote.Summary != "" || len(emptyNote.ActionItems) != 0 {
		t.Fatalf("SaveNote resurrected deleted content: %+v", emptyNote)
	}
}

func TestCopilotNotes_UIRenderControlsAndCopy(t *testing.T) {
	snap := CopilotNotesSnapshot{
		Running:          true,
		Paused:           false,
		SensitivePaused:  true,
		StartedAt:        time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC),
		StoreBuild:       false,
		DualSourceActive: false,
		SourceBadgeKey:   "copilot_source_mic_only_direct",
		SummaryInterval:  DefaultCopilotSummaryInterval,
		Entries: []CopilotTranscriptEntry{
			{Timestamp: time.Date(2026, 12, 31, 9, 0, 12, 0, time.UTC), Text: "Check release notes"},
		},
		KeyPoints:   []string{"All gates green"},
		ActionItems: []string{"Tag v0.12.0"},
	}
	uiState := NewCopilotNotesUIState(snap)
	uiState.SetHistory([]notes.Entry{{Filename: "2026-12-31-sync.md", Title: "Sync Note"}})

	var (
		pauseClicks int
		clearClicks int
		sumClicks   int
		copiedMD    string
	)
	tt := mygoui.NewTester(func() {
		renderCopilotNotesContent(nil, copyFor(LangEN), LangEN, uiState, CopilotNotesCallbacks{
			OnTogglePause:  func() { pauseClicks++ },
			OnSummarizeNow: func() { sumClicks++ },
			OnClearHistory: func() { clearClicks++ },
			OnCopyMarkdown: func(md string) { copiedMD = md },
		})
	}, 760, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText(v0120Text(LangEN, "copilot_source_mic_only_direct")) {
		t.Fatal("expected honest mic-only direct badge")
	}
	if !tt.HasText(v0120Text(LangEN, "copilot_sensitive_banner")) {
		t.Fatal("expected sensitive pause banner")
	}

	// Summarize Now must stay disabled while sensitive paused.
	tt.Click(v0120Text(LangEN, "copilot_btn_summarize"))
	tt.Frame()
	if sumClicks != 0 {
		t.Fatalf("Summarize Now must stay blocked during sensitive pause, got %d clicks", sumClicks)
	}

	// Pause is separate from Clear History.
	tt.Click(v0120Text(LangEN, "copilot_btn_pause"))
	tt.Frame()
	if pauseClicks != 1 || clearClicks != 0 {
		t.Fatalf("unexpected clicks after pause: pause=%d clear=%d", pauseClicks, clearClicks)
	}

	// Clear History requires two-step inline confirmation.
	tt.Click(v0120Text(LangEN, "copilot_btn_clear_history"))
	tt.Frame()
	if clearClicks != 0 {
		t.Fatal("first Clear History click must only arm confirmation")
	}
	tt.Click(v0120Text(LangEN, "copilot_btn_confirm_clear"))
	tt.Frame()
	if clearClicks != 1 {
		t.Fatalf("expected Clear History callback after confirm, got %d", clearClicks)
	}

	// Copy Markdown emits portable Markdown with required headings.
	tt.Click(v0120Text(LangEN, "copilot_btn_copy_md"))
	tt.Frame()
	if !strings.Contains(copiedMD, "## 核心要点") || !strings.Contains(copiedMD, "## 待办事项 To-Do") {
		t.Fatalf("copied Markdown missing headings:\n%s", copiedMD)
	}
}

func TestDataClearCard_IncludesMeetingNotesScope(t *testing.T) {
	found := false
	for _, row := range dataClearRows {
		if row.scope == dataClearScopeMeetingNotes {
			found = true
			for _, lang := range AllConcreteLanguages() {
				if title := strings.TrimSpace(dataClearRowText(lang, row.titleKey)); title == "" || title == row.titleKey {
					t.Fatalf("meeting_notes title missing for %s: %q", lang, title)
				}
				if desc := strings.TrimSpace(dataClearRowText(lang, row.descKey)); desc == "" || desc == row.descKey {
					t.Fatalf("meeting_notes desc missing for %s: %q", lang, desc)
				}
			}
		}
	}
	if !found {
		t.Fatal("expected meeting_notes scope in dataClearRows")
	}

	st := NewDataClearCardState()
	if _, ok := st.StatusByKey[dataClearScopeMeetingNotes]; !ok {
		t.Fatal("expected StatusByKey entry for meeting_notes")
	}
	var gotScope string
	var gotConfirmed bool
	var pruneCalls atomic.Int32
	done := make(chan struct{})
	st.HandleRowClick(dataClearScopeMeetingNotes, LangEN, func(fn func()) {
		fn()
		close(done)
	}, func(_ context.Context, scope string, userConfirmed bool) (int64, error) {
		gotScope = scope
		gotConfirmed = userConfirmed
		return 4, nil
	}, func(context.Context) error {
		pruneCalls.Add(1)
		return nil
	})
	if st.PendingScope.Get() != dataClearScopeMeetingNotes {
		t.Fatalf("first click should arm meeting_notes, got %q", st.PendingScope.Get())
	}
	st.HandleRowClick(dataClearScopeMeetingNotes, LangEN, func(fn func()) {
		fn()
		close(done)
	}, func(_ context.Context, scope string, userConfirmed bool) (int64, error) {
		gotScope = scope
		gotConfirmed = userConfirmed
		return 4, nil
	}, func(context.Context) error {
		pruneCalls.Add(1)
		return nil
	})
	<-done
	if gotScope != dataClearScopeMeetingNotes || !gotConfirmed || pruneCalls.Load() != 0 {
		t.Fatalf("unexpected meeting_notes clear result: scope=%q confirmed=%v pruneCalls=%d", gotScope, gotConfirmed, pruneCalls.Load())
	}
}

func TestSilenceAutoPause_TrackerAndSystemLockOrSleep(t *testing.T) {
	var mu sync.Mutex
	cur := time.Now()
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		mu.Lock()
		cur = cur.Add(d)
		mu.Unlock()
	}

	// Default threshold must be 5 minutes.
	tr := newSilenceAutoPauseTracker(0, nowFn)
	if tr.Threshold() != 5*time.Minute {
		t.Fatalf("default threshold = %v, want 5m", tr.Threshold())
	}
	if tr.Observe(true) {
		t.Fatal("initial silence observation must not immediately pause")
	}
	advance(4*time.Minute + 59*time.Second)
	if tr.Observe(true) {
		t.Fatal("must not pause before 5m continuous silence")
	}
	// Brief speech resets continuous silence window.
	if tr.Observe(false) {
		t.Fatal("speech must reset tracker")
	}
	tr.Observe(true)
	advance(5 * time.Minute)
	if !tr.Observe(true) {
		t.Fatal("expected pause trigger at 5m continuous silence")
	}
	if tr.Observe(true) {
		t.Fatal("expected pause trigger to fire only once per silence window")
	}
	// Backwards clock adjustment resets safely.
	tr.Reset()
	tr.Observe(true)
	advance(-1 * time.Minute)
	if tr.Observe(true) {
		t.Fatal("negative clock jump must reset without pausing")
	}

	// CopilotNotesController wires silenceAutoPauseTracker cleanly.
	ctrl, err := NewCopilotNotesController(CopilotNotesOptions{
		NowFn:            nowFn,
		SilenceThreshold: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewCopilotNotesController: %v", err)
	}
	ctrl.Start()
	ctrl.AppendTranscript("hello", 5*time.Second)
	if ctrl.ObserveSilence(true) {
		t.Fatal("unexpected early pause")
	}
	advance(5 * time.Minute)
	if !ctrl.ObserveSilence(true) {
		t.Fatal("expected CopilotNotesController to auto-pause after 5m silence")
	}
	if !ctrl.Snapshot().Paused || len(ctrl.Snapshot().Entries) != 1 {
		t.Fatalf("expected paused with retained entries, got %+v", ctrl.Snapshot())
	}

	// SessionCore.HandleSystemLockOrSleep safely pauses active continuous Hands-Free streaming.
	mic := &fakeMic{}
	var autoPaused atomic.Int32
	var hfOff atomic.Int32
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderMock
	cfg.Audio.MicEnabled = true
	cfg.Audio.HandsFreeEnabled = true
	cfg.Audio.OutputRoute = config.AudioRouteSpeaker
	cfg.Share.DefaultShareMode = domain.ShareDisabled
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	sm := control.NewStateMachine(1)
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore:   cfgStore,
		Secrets:       newFakeSecretStore(),
		Mic:           mic,
		State:         sm,
		PlaybackClock: media.NewPlaybackClock(1, 0, 180*time.Millisecond, nowFn),
		Permissions:   fakePermInspector{snap: control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}},
		ProviderBuilder: func(config.SessionPolicy, config.SecretReader, *control.SessionBudget) (realtime.Provider, error) {
			return newCopilotRealtimeTestProvider(), nil
		},
		NowFn: nowFn,
		Callbacks: SessionCoreCallbacks{
			OnPTTChanged: func(active bool, src PTTSource) {
				if !active && src == PTTSourceHandsFree {
					hfOff.Add(1)
				}
			},
			OnHandsFreeAutoPaused: func() {
				autoPaused.Add(1)
			},
		},
	})
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	t.Cleanup(func() { core.Close() })

	// No-op when no continuous mic stream is active.
	if core.HandleSystemLockOrSleep() {
		t.Fatal("expected no-op when no Hands-Free stream is active")
	}
	framesCh := make(chan tutor.AudioFrame, 4)
	if _, err := core.StartHandsFreeConsumer(context.Background(), framesCh); err != nil {
		t.Fatalf("StartHandsFreeConsumer: %v", err)
	}
	if !core.HandleSystemLockOrSleep() {
		t.Fatal("expected HandleSystemLockOrSleep to pause active Hands-Free stream")
	}
	if core.PTTLeaseSnapshot().Active {
		t.Fatal("expected Hands-Free lease cleared after system lock/sleep")
	}
	if got := sm.Snapshot().Media; got != control.MediaMuted {
		t.Fatalf("expected MediaMuted after lock/sleep, got %q", got)
	}
	if hfOff.Load() != 1 || autoPaused.Load() != 1 {
		t.Fatalf("expected OnPTTChanged & OnHandsFreeAutoPaused once each, got hfOff=%d autoPaused=%d", hfOff.Load(), autoPaused.Load())
	}
	if _, active := core.ActivePolicy(); !active {
		t.Fatal("expected session to remain alive after HandleSystemLockOrSleep")
	}
}

type copilotRealtimeTestProvider struct {
	events    chan realtime.Event
	mu        sync.Mutex
	mutedHint []bool
	closeOnce sync.Once
}

func newCopilotRealtimeTestProvider() *copilotRealtimeTestProvider {
	return &copilotRealtimeTestProvider{events: make(chan realtime.Event, 16)}
}

func (p *copilotRealtimeTestProvider) Name() string { return "mock" }
func (p *copilotRealtimeTestProvider) Capabilities() realtime.ProviderCapabilities {
	return realtime.ProviderCapabilities{
		SupportsAudioInput: true,
		SupportsMuteHint:   true,
		UserTranscriptCap:  realtime.UserTranscriptBatchFinal,
	}
}
func (p *copilotRealtimeTestProvider) Connect(context.Context, config.SessionPolicy) error {
	return nil
}
func (p *copilotRealtimeTestProvider) SubmitTurn(_ context.Context, in realtime.TurnInput) error {
	p.events <- realtime.Event{
		Kind:      realtime.EventTurnComplete,
		SessionID: in.SessionID,
		Epoch:     in.Epoch,
		TurnID:    in.TurnID,
	}
	return nil
}
func (p *copilotRealtimeTestProvider) CancelTurn(context.Context, uint64, uint64) error { return nil }
func (p *copilotRealtimeTestProvider) SendMuteHint(_ context.Context, muted bool) error {
	p.mu.Lock()
	p.mutedHint = append(p.mutedHint, muted)
	p.mu.Unlock()
	return nil
}
func (p *copilotRealtimeTestProvider) Events() <-chan realtime.Event { return p.events }
func (p *copilotRealtimeTestProvider) Close() error {
	p.closeOnce.Do(func() { close(p.events) })
	return nil
}

func TestCopilotNotes_RealtimeTurnCompleteAndStopListeningDecoupledFromExec(t *testing.T) {
	prov := newCopilotRealtimeTestProvider()
	mic := &fakeMic{}
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderMock
	cfg.Audio.MicEnabled = true
	cfg.Share.DefaultShareMode = domain.ShareDisabled
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	var (
		execActive   atomic.Bool
		execCanceled atomic.Bool
		turnDone     atomic.Int32
	)
	execActive.Store(true)

	epochs := domain.NewEpochController()
	sm := control.NewStateMachine(epochs.Current())
	core := NewSessionCore(SessionCoreOptions{
		ConfigStore:      cfgStore,
		Secrets:          newFakeSecretStore(),
		Mic:              mic,
		Epochs:           epochs,
		State:            sm,
		Permissions:      fakePermInspector{snap: control.PermissionSnapshot{ScreenRecording: "granted", Microphone: "granted"}},
		IsExecTaskActive: func() bool { return execActive.Load() },
		ProviderBuilder: func(config.SessionPolicy, config.SecretReader, *control.SessionBudget) (realtime.Provider, error) {
			return prov, nil
		},
		Callbacks: SessionCoreCallbacks{
			OnTurnComplete: func(uint64, string) {
				turnDone.Add(1)
			},
			OnPhaseChanged: func(phase control.SessionPhase, _ uint64) {
				if phase == control.SessionPhaseStopped || phase == control.SessionPhaseStoppedForSafety {
					execCanceled.Store(true)
				}
			},
		},
	})
	if err := core.StartLiveSession(context.Background()); err != nil {
		t.Fatalf("StartLiveSession: %v", err)
	}
	t.Cleanup(func() { core.Close() })

	if _, ok := core.ActivePolicy(); !ok {
		t.Fatal("expected active policy")
	}
	epochBefore := epochs.Current()

	// 1. Realtime OnTurnComplete must NOT revoke epoch, stop session, or cancel active exec task.
	core.opMu.Lock()
	eng := core.activeEngine
	core.opMu.Unlock()
	if eng == nil {
		t.Fatal("expected active engine")
	}
	if _, err := eng.SubmitTurn(context.Background(), tutor.TurnRequest{Text: "status?"}); err != nil {
		t.Fatalf("SubmitTurn: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for turnDone.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if turnDone.Load() != 1 {
		t.Fatalf("expected OnTurnComplete callback once, got %d", turnDone.Load())
	}
	if execCanceled.Load() || !execActive.Load() {
		t.Fatal("OnTurnComplete must not cancel active multi-step execution task or stop session")
	}
	if epochs.Current() != epochBefore {
		t.Fatalf("OnTurnComplete must not revoke epoch: got %d, want %d", epochs.Current(), epochBefore)
	}

	// 2. Manual mute (StopListening) while exec task is running stops audio uplink cleanly
	// without revoking epoch, stopping session, or aborting in-flight exec verification.
	if _, err := core.BeginPTT(PTTSourceLiveBar); err != nil {
		t.Fatalf("BeginPTT: %v", err)
	}
	if !core.StopListening(PTTSourceLiveBar) {
		t.Fatal("expected StopListening to stop active PTT lease")
	}
	if core.PTTLeaseSnapshot().Active {
		t.Fatal("expected mic lease inactive after StopListening")
	}
	if got := sm.Snapshot().Media; got != control.MediaMuted {
		t.Fatalf("expected MediaMuted after StopListening, got %q", got)
	}
	if epochs.Current() != epochBefore {
		t.Fatalf("StopListening must preserve epoch for in-flight exec verification: got %d, want %d", epochs.Current(), epochBefore)
	}
	if execCanceled.Load() || !execActive.Load() {
		t.Fatal("StopListening must not cancel active execution task")
	}
	if _, stillActive := core.ActivePolicy(); !stillActive {
		t.Fatal("StopListening must keep session active for in-flight exec verification")
	}
	prov.mu.Lock()
	sawMuted := false
	for _, m := range prov.mutedHint {
		if m {
			sawMuted = true
		}
	}
	prov.mu.Unlock()
	if !sawMuted {
		t.Fatal("expected StopListening to send mute hint to realtime provider")
	}
}

func TestDataClearCard_SafeErrorDisplayAndPendingReset(t *testing.T) {
	st := NewDataClearCardState()
	secretErr := errors.New("/Users/alice/Library/Application Support/DiveMakeup/notes.db: permission denied")
	msg := formatDataClearError(LangEN, secretErr)
	if strings.Contains(msg, "/Users/alice") || strings.Contains(msg, "notes.db") || strings.Contains(msg, "permission denied") {
		t.Fatalf("formatDataClearError leaked raw error details: %q", msg)
	}
	if !strings.Contains(msg, v0120Text(LangEN, "data_clear_generic_reason")) {
		t.Fatalf("expected generic localized reason in %q", msg)
	}

	done := make(chan struct{})
	post := func(fn func()) {
		fn()
		close(done)
	}
	st.HandleRowClick(dataClearScopeMeetingNotes, LangEN, post, func(context.Context, string, bool) (int64, error) {
		return 0, secretErr
	}, nil)
	st.HandleRowClick(dataClearScopeMeetingNotes, LangEN, post, func(context.Context, string, bool) (int64, error) {
		return 0, secretErr
	}, nil)
	<-done
	if st.PendingScope.Get() != "" {
		t.Fatalf("expected PendingScope cleared on error, got %q", st.PendingScope.Get())
	}
	if !st.ErrorByKey[dataClearScopeMeetingNotes].Get() {
		t.Fatal("expected ErrorByKey=true after error")
	}
	if got := st.StatusByKey[dataClearScopeMeetingNotes].Get(); strings.Contains(got, "/Users/alice") {
		t.Fatalf("status signal leaked raw error path: %q", got)
	}
}
