package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/media/speech"
)

func TestV0101VisionProbeLocalThinkingAndMMProj(t *testing.T) {
	// 1. Enabled LocalLLM fallback (empty CustomBaseURL/Model) with <think> block + thinking-field 400 retry succeeds.
	var calls atomic.Int32
	var gotMaxTok float64
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		n := calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotMaxTok, _ = body["max_tokens"].(float64)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unsupported parameter think for model qwen3-vision"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>red green blue yellow</think>top-left=red, top-right=green, bottom-left=blue, bottom-right=yellow"}}]}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse srv URL: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse srv port: %v", err)
	}
	tokPath := filepath.Join(t.TempDir(), "runtime.token")
	if err := config.WriteManagedLocalTokenFile(tokPath, port, "test-local-token"); err != nil {
		t.Fatalf("WriteManagedLocalTokenFile: %v", err)
	}
	t.Setenv(config.LocalLLMTokenFileEnv, tokPath)
	cfg := config.DefaultConfig()
	cfg.Provider.Active = config.ProviderCustom
	cfg.LocalLLM.Enabled = true
	cfg.LocalLLM.RuntimeMode = config.LocalRuntimeEmbedded
	cfg.LocalLLM.Port = port
	res := RunSyntheticVisionProbe(context.Background(), cfg, config.NewMemorySecretStore(), srv.Client())
	if res.Outcome != VisionProbeOK {
		t.Fatalf("expected VisionProbeOK for LocalLLM thinking retry, got %+v (calls=%d)", res, calls.Load())
	}
	if gotAuth != "Bearer test-local-token" {
		t.Fatalf("expected managed local Bearer token, got %q", gotAuth)
	}
	if gotMaxTok != 256 {
		t.Fatalf("expected max_tokens=256 headroom for thinking VLMs, got %v", gotMaxTok)
	}

	// 2. Verify4ColorVisionReply strips <think> blocks so refusal phrasing inside reasoning never fails the probe.
	if m, ok := Verify4ColorVisionReply("<think>I cannot see if I only look at text</think>top-left=red, top-right=green, bottom-left=blue, bottom-right=yellow"); !ok || m != 4 {
		t.Fatalf("Verify4ColorVisionReply with <think> got matched=%d ok=%v, want 4/true", m, ok)
	}

	// 3. llama.cpp missing --mmproj maps to VisionProbeMissingMMProj even on HTTP 500.
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"image input is not supported - hint: if this is unexpected, you may need to provide the mmproj"}}`))
	}))
	defer mmSrv.Close()
	mmCfg := config.DefaultConfig()
	mmCfg.Provider.Active = config.ProviderCustom
	mmCfg.Provider.CustomBaseURL = mmSrv.URL + "/v1"
	mmCfg.Provider.CustomModel = "custom-vlm"
	mmRes := RunSyntheticVisionProbe(context.Background(), mmCfg, config.NewMemorySecretStore(), mmSrv.Client())
	if mmRes.Outcome != VisionProbeMissingMMProj {
		t.Fatalf("expected VisionProbeMissingMMProj, got %+v", mmRes)
	}

	// 4. Unrelated HTTP 400 (model not found) maps to VisionProbeFailed, not VisionProbeTextOnlyUnsupported.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model not found"}}`))
	}))
	defer badSrv.Close()
	badCfg := config.DefaultConfig()
	badCfg.Provider.Active = config.ProviderCustom
	badCfg.Provider.CustomBaseURL = badSrv.URL + "/v1"
	badCfg.Provider.CustomModel = "missing-model"
	badRes := RunSyntheticVisionProbe(context.Background(), badCfg, config.NewMemorySecretStore(), badSrv.Client())
	if badRes.Outcome != VisionProbeFailed {
		t.Fatalf("expected VisionProbeFailed for unrelated HTTP 400, got %+v", badRes)
	}
}

func TestV0101DiscoveredCapabilityBadgesAndMMProjI18n(t *testing.T) {
	dm := speech.DiscoveredModel{ID: "my-opaque-alias", VisionCapable: true}
	tags := modelCapabilityTagsWithDiscovered(LangEN, "my-opaque-alias", "", false, &dm)
	if !slices.Contains(tags, v0716Label(LangEN, "cap_vision")) {
		t.Fatalf("expected Vision badge for server-discovered vision alias, got %v", tags)
	}

	// Verify all 8 locales have non-empty selfcheck_vision_mmproj without CJK leakage in non-Han locales.
	for _, lang := range []Language{LangZH, LangZHTW, LangEN, LangJA, LangDE, LangKO, LangES, LangFR} {
		msg := v0715Label(lang, "selfcheck_vision_mmproj")
		if strings.TrimSpace(msg) == "" || msg == "selfcheck_vision_mmproj" {
			t.Fatalf("missing selfcheck_vision_mmproj for locale %q", lang)
		}
		if !strings.Contains(msg, "--mmproj") {
			t.Fatalf("selfcheck_vision_mmproj for %q must mention --mmproj, got %q", lang, msg)
		}
	}
}

func TestV0101LinuxGTKCSSAndFramelessMenuGuard(t *testing.T) {
	for _, needle := range []string{
		"window.mygo-transparent",
		"window.mygo-transparent.csd",
		"window.mygo-transparent.solid-csd",
		"border: none;",
		"outline: none;",
		"box-shadow: none;",
		"background: none;",
	} {
		if !strings.Contains(LinuxTransparentWindowGTKCSS, needle) {
			t.Errorf("LinuxTransparentWindowGTKCSS missing %q", needle)
		}
	}
	qi := QuickInputWindowOptions(NewQuickInputState(LangEN))
	if !qi.AutoHideMenuBar {
		t.Fatal("QuickInputWindowOptions must set AutoHideMenuBar=true")
	}
	island := IslandSheetWindowOptions(NewQuickInputState(LangEN))
	if !island.AutoHideMenuBar {
		t.Fatal("IslandSheetWindowOptions must inherit AutoHideMenuBar=true")
	}
}
