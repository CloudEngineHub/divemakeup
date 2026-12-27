package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
)

// ErrOllamaRemoteBlocked indicates that a local Ollama model is actually a cloud-forwarded proxy
// (remote_host / remote_model) while AllowOllamaRemote is false (elreco/opensky privacy guard).
var ErrOllamaRemoteBlocked = errors.New("speech: ollama cloud-forwarded remote model blocked by local-only policy")

// DiscoveredModel describes one model reported by /models or Ollama /api/tags + /api/show.
type DiscoveredModel struct {
	ID             string `json:"id"`
	VisionCapable  bool   `json:"vision_capable"`
	ReasoningModel bool   `json:"reasoning_model"`
	VoiceCapable   bool   `json:"voice_capable"`
	AudioOnly      bool   `json:"audio_only"`
	FreeTier       bool   `json:"free_tier"`
	IsOllamaRemote bool   `json:"is_ollama_remote"`
}

// DiscoverOptions controls dynamic model listing and vision/remote filtering.
type DiscoverOptions struct {
	BaseURL               string
	Protocol              config.CustomProtocol
	AllowLANPlaintextHTTP bool
	APIKeyBytes           []byte
	AllowOllamaRemote     bool
	VisionOnly            bool
	ExcludeAudioOnly      bool
	Timeout               time.Duration
}

const (
	discoveryAnthropicVersion = "2023-06-01"
	maxDiscoveredModelIDLen   = 128
	maxDiscoveredModelsCount  = 500
	maxModelsListBytes        = 8 * 1024 * 1024 // Large gateways list over 1,000 models with prices and limits.
)

func isValidDiscoveredModelID(id string) bool {
	if len(id) == 0 || len(id) > maxDiscoveredModelIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 0x20 || id[i] == 0x7f {
			return false
		}
	}
	return true
}

// normalizeModelsListEndpoint maps a base URL or full inference endpoint
// (e.g. .../v1/chat/completions, .../v1/responses, .../v1/messages) to its /models URL.
func normalizeModelsListEndpoint(normBase string) string {
	ep := strings.TrimRight(strings.TrimSpace(normBase), "/")
	lower := strings.ToLower(ep)
	for _, suffix := range []string{"/chat/completions", "/completions", "/responses", "/messages"} {
		if strings.HasSuffix(lower, suffix) {
			ep = strings.TrimRight(ep[:len(ep)-len(suffix)], "/")
			lower = strings.ToLower(ep)
			break
		}
	}
	if !strings.HasSuffix(lower, "/models") {
		ep += "/models"
	}
	return ep
}

// FetchModels fetches available models from an OpenAI-compatible /models endpoint or Ollama loopback server.
// For loopback Ollama hosts, it additionally queries /api/show per model (bounded to 24 models) to verify
// capabilities.vision and detect silent cloud forwarding (remote_host / remote_model).
func FetchModels(ctx context.Context, opts DiscoverOptions) ([]DiscoveredModel, error) {
	norm, err := config.VerifyCustomHTTPEndpointWithPolicy(opts.BaseURL, opts.AllowLANPlaintextHTTP)
	if err != nil {
		return nil, err
	}
	client := newHardenedHTTPClient(opts.Timeout)
	defer client.CloseIdleConnections()

	// Try Ollama native /api/tags on loopback first (for OpenAI-compat/local backends, never Anthropic protocol)
	// so accurate vision & remote_host metadata can be inspected.
	if opts.Protocol != config.CustomProtocolAnthropic && config.IsLoopbackEndpoint(norm) {
		ollamaRoot := strings.TrimSuffix(strings.TrimRight(norm, "/"), "/v1")
		if models, ok, oerr := fetchOllamaModels(ctx, client, ollamaRoot, opts.AllowOllamaRemote, opts.VisionOnly, opts.ExcludeAudioOnly); ok {
			return models, oerr
		}
	}

	// Standard OpenAI/Anthropic-compatible GET /models.
	endpoint := normalizeModelsListEndpoint(norm)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	trimmedKey := bytes.TrimSpace(opts.APIKeyBytes)
	if opts.Protocol == config.CustomProtocolAnthropic {
		req.Header.Set("anthropic-version", discoveryAnthropicVersion)
		if len(trimmedKey) > 0 {
			req.Header.Set("x-api-key", string(trimmedKey))
		}
	} else if len(trimmedKey) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(trimmedKey))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("discovery: /models returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsListBytes))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data []discoveredModelWire `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errors.New("discovery: invalid /models JSON")
	}
	type candidate struct {
		dm       DiscoveredModel
		hasKnown bool
	}
	const maxScannedModelsCount = 2000
	cands := make([]candidate, 0, min(len(payload.Data), maxDiscoveredModelsCount))
	seen := make(map[string]struct{}, len(payload.Data))
	needsPropsProbe := false
	for _, item := range payload.Data {
		id := strings.TrimSpace(item.ID)
		if !isValidDiscoveredModelID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		caps := config.InferModelCapabilities(id, "")
		if opts.ExcludeAudioOnly && caps.AudioOnly {
			continue
		}
		knownMod, serverVision := parseServerVisionModality(item)
		vision := caps.Vision
		if knownMod {
			vision = serverVision
		}
		if !knownMod || !serverVision {
			needsPropsProbe = true
		}
		dm := DiscoveredModel{
			ID:             id,
			VisionCapable:  vision,
			ReasoningModel: caps.Reasoning || heuristicReasoningModel(id),
			VoiceCapable:   caps.Voice,
			AudioOnly:      caps.AudioOnly,
			FreeTier:       caps.FreeTier,
		}
		if dm.AudioOnly {
			dm.VisionCapable = false
		}
		cands = append(cands, candidate{dm: dm, hasKnown: knownMod && serverVision})
		if len(cands) >= maxScannedModelsCount {
			break
		}
	}
	if needsPropsProbe && opts.Protocol != config.CustomProtocolAnthropic && config.IsLoopbackEndpoint(norm) {
		if propsVision, propsModelBase, ok := fetchLlamaCppPropsVision(ctx, client, norm, trimmedKey); ok && propsVision {
			singleModel := len(cands) == 1
			propsStem := normalizeLlamaModelStem(propsModelBase)
			for i := range cands {
				if cands[i].hasKnown || cands[i].dm.AudioOnly {
					continue
				}
				idStem := normalizeLlamaModelStem(cands[i].dm.ID)
				if singleModel ||
					(propsModelBase != "" && (strings.EqualFold(filepath.Base(cands[i].dm.ID), propsModelBase) || strings.EqualFold(cands[i].dm.ID, propsModelBase))) ||
					(propsStem != "" && idStem != "" && strings.EqualFold(idStem, propsStem)) {
					cands[i].dm.VisionCapable = true
				}
			}
		}
	}
	out := make([]DiscoveredModel, 0, min(len(cands), maxDiscoveredModelsCount))
	for _, c := range cands {
		if opts.ExcludeAudioOnly && c.dm.AudioOnly {
			continue
		}
		if opts.VisionOnly && !c.dm.VisionCapable {
			continue
		}
		out = append(out, c.dm)
		if len(out) >= maxDiscoveredModelsCount {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func normalizeLlamaModelStem(s string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(strings.ReplaceAll(s, "\\", "/"))))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	base = strings.TrimSuffix(base, ".gguf")
	for _, sep := range []string{"-q", "_q", "-iq", "_iq"} {
		if idx := strings.LastIndex(base, sep); idx > 0 && idx+len(sep) < len(base) && base[idx+len(sep)] >= '0' && base[idx+len(sep)] <= '9' {
			base = base[:idx]
			break
		}
	}
	for _, suf := range []string{"-bf16", "_bf16", "-fp16", "_fp16", "-f16", "_f16", "-f32", "_f32"} {
		base = strings.TrimSuffix(base, suf)
	}
	return strings.TrimRight(base, "-_")
}

type discoveredModelWire struct {
	ID           string `json:"id"`
	Architecture *struct {
		Modality        string   `json:"modality"`
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	InputModalities []string        `json:"input_modalities"`
	Modalities      json.RawMessage `json:"modalities"`
	Capabilities    json.RawMessage `json:"capabilities"`
	Vision          *bool           `json:"vision"`
	SupportsVision  *bool           `json:"supports_vision"`
}

func modalitySliceHasVision(items []string) bool {
	for _, raw := range items {
		tok := strings.ToLower(strings.TrimSpace(raw))
		switch tok {
		case "image", "images", "vision", "video", "multimodal":
			return true
		}
	}
	return false
}

func parseModalityRaw(raw json.RawMessage) (known, vision bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false, false
	}
	if trimmed[0] == '[' {
		var list []string
		if json.Unmarshal(trimmed, &list) == nil && len(list) > 0 {
			return true, modalitySliceHasVision(list)
		}
		return false, false
	}
	if trimmed[0] == '{' {
		var obj struct {
			Vision     *bool    `json:"vision"`
			Image      *bool    `json:"image"`
			Multimodal *bool    `json:"multimodal"`
			Input      []string `json:"input"`
		}
		if json.Unmarshal(trimmed, &obj) != nil {
			return false, false
		}
		if obj.Vision != nil && *obj.Vision || obj.Image != nil && *obj.Image || obj.Multimodal != nil && *obj.Multimodal {
			return true, true
		}
		if len(obj.Input) > 0 {
			return true, modalitySliceHasVision(obj.Input)
		}
		if obj.Vision != nil || obj.Image != nil || obj.Multimodal != nil {
			return true, false
		}
	}
	return false, false
}

func parseServerVisionModality(item discoveredModelWire) (known, vision bool) {
	sawKnown := false
	if item.SupportsVision != nil {
		if *item.SupportsVision {
			return true, true
		}
		sawKnown = true
	}
	if item.Vision != nil {
		if *item.Vision {
			return true, true
		}
		sawKnown = true
	}
	if item.Architecture != nil {
		if len(item.Architecture.InputModalities) > 0 {
			if modalitySliceHasVision(item.Architecture.InputModalities) {
				return true, true
			}
			sawKnown = true
		}
		if mod := strings.ToLower(strings.TrimSpace(item.Architecture.Modality)); mod != "" {
			inPart := mod
			if idx := strings.Index(mod, "->"); idx >= 0 {
				inPart = mod[:idx]
			}
			if strings.Contains(inPart, "image") || strings.Contains(inPart, "vision") || strings.Contains(inPart, "video") {
				return true, true
			}
			sawKnown = true
		}
	}
	if len(item.InputModalities) > 0 {
		if modalitySliceHasVision(item.InputModalities) {
			return true, true
		}
		sawKnown = true
	}
	if k, v := parseModalityRaw(item.Modalities); k {
		if v {
			return true, true
		}
		sawKnown = true
	}
	if k, v := parseModalityRaw(item.Capabilities); k {
		if v {
			return true, true
		}
		sawKnown = true
	}
	return sawKnown, false
}

func fetchLlamaCppPropsVision(ctx context.Context, client *http.Client, normBase string, trimmedKey []byte) (vision bool, modelBase string, ok bool) {
	root := strings.TrimRight(strings.TrimSpace(normBase), "/")
	lower := strings.ToLower(root)
	for _, suffix := range []string{"/chat/completions", "/completions", "/responses", "/messages", "/models"} {
		if strings.HasSuffix(lower, suffix) {
			root = strings.TrimRight(root[:len(root)-len(suffix)], "/")
			lower = strings.ToLower(root)
			break
		}
	}
	for _, prefix := range []string{"/api/v1", "/v1"} {
		if strings.HasSuffix(lower, prefix) {
			root = strings.TrimRight(root[:len(root)-len(prefix)], "/")
			break
		}
	}
	if root == "" {
		return false, "", false
	}
	pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, root+"/props", nil)
	if err != nil {
		return false, "", false
	}
	if len(trimmedKey) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(trimmedKey))
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, "", false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return false, "", false
	}
	var props struct {
		Modalities struct {
			Vision bool `json:"vision"`
		} `json:"modalities"`
		ModelPath string `json:"model_path"`
	}
	if err := json.Unmarshal(raw, &props); err != nil {
		return false, "", false
	}
	base := ""
	if mp := strings.TrimSpace(props.ModelPath); mp != "" {
		base = filepath.Base(strings.ReplaceAll(mp, "\\", "/"))
	}
	return props.Modalities.Vision, base, true
}

func fetchOllamaModels(ctx context.Context, client *http.Client, root string, allowRemote, visionOnly, excludeAudioOnly bool) ([]DiscoveredModel, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(root, "/")+"/api/tags", nil)
	if err != nil {
		return nil, false, nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, false, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, true, err
	}
	var tags struct {
		Models []struct {
			Name        string `json:"name"`
			RemoteHost  string `json:"remote_host"`
			RemoteModel string `json:"remote_model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &tags); err != nil || tags.Models == nil {
		return nil, false, nil
	}
	const maxInspect = 24
	out := make([]DiscoveredModel, 0, len(tags.Models))
	for i, m := range tags.Models {
		name := strings.TrimSpace(m.Name)
		if !isValidDiscoveredModelID(name) {
			continue
		}
		caps := config.InferModelCapabilities(name, "")
		isRemote := strings.TrimSpace(m.RemoteHost) != "" || strings.TrimSpace(m.RemoteModel) != ""
		vision := caps.Vision || heuristicVisionCapable(name)
		if i < maxInspect {
			showVision, showRemote := inspectOllamaShow(ctx, client, root, name)
			if showRemote {
				isRemote = true
			}
			if showVision {
				vision = true
			}
		}
		if caps.AudioOnly {
			vision = false
		}
		if isRemote && !allowRemote {
			continue
		}
		if excludeAudioOnly && caps.AudioOnly {
			continue
		}
		if visionOnly && !vision {
			continue
		}
		out = append(out, DiscoveredModel{
			ID:             name,
			VisionCapable:  vision,
			ReasoningModel: caps.Reasoning || heuristicReasoningModel(name),
			VoiceCapable:   caps.Voice,
			AudioOnly:      caps.AudioOnly,
			FreeTier:       caps.FreeTier,
			IsOllamaRemote: isRemote,
		})
		if len(out) >= maxDiscoveredModelsCount {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, true, nil
}

func inspectOllamaShow(ctx context.Context, client *http.Client, root, modelName string) (vision, remote bool) {
	body, _ := json.Marshal(map[string]string{"name": modelName})
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodPost, strings.TrimRight(root, "/")+"/api/show", bytes.NewReader(body))
	if err != nil {
		return false, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return false, false
	}
	var show struct {
		Capabilities []string `json:"capabilities"`
		RemoteHost   string   `json:"remote_host"`
		RemoteModel  string   `json:"remote_model"`
	}
	if err := json.Unmarshal(raw, &show); err != nil {
		return false, false
	}
	if strings.TrimSpace(show.RemoteHost) != "" || strings.TrimSpace(show.RemoteModel) != "" {
		remote = true
	}
	for _, capName := range show.Capabilities {
		if strings.EqualFold(strings.TrimSpace(capName), "vision") {
			vision = true
		}
	}
	return vision, remote
}

// ValidateOllamaModelLocal verifies a specific Ollama model is not a hidden cloud proxy
// when AllowOllamaRemote is false.
func ValidateOllamaModelLocal(ctx context.Context, baseURL, modelName string, allowRemote bool) error {
	if allowRemote || !config.IsLoopbackEndpoint(baseURL) {
		return nil
	}
	client := newHardenedHTTPClient(3 * time.Second)
	defer client.CloseIdleConnections()
	root := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(baseURL), "/"), "/v1")
	_, remote := inspectOllamaShow(ctx, client, root, strings.TrimSpace(modelName))
	if remote {
		return fmt.Errorf("%w: %s", ErrOllamaRemoteBlocked, strings.TrimSpace(modelName))
	}
	return nil
}

func heuristicVisionCapable(id string) bool {
	return config.InferModelCapabilities(id, "").Vision
}

func heuristicReasoningModel(id string) bool {
	if config.IsKnownAudioOnlyModel(id) {
		return false
	}
	l := strings.ToLower(id)
	for _, tok := range []string{
		"nex-n2.6", "reasoner", "r1", "qwen3", "qwen4", "o1", "o3", "o4", "thinking",
		"claude-fable", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5",
		"gpt-5", "gpt-6", "gemini-4",
		"deepseek-v4", "glm-5.4", "glm-5.3", "kimi-k3",
		"minimax-m4", "minimax-m3", "muse-ember", "subq-savant",
	} {
		if strings.Contains(l, tok) {
			return true
		}
	}
	return false
}
