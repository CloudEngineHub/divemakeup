package classic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func replaceLastUserImageAnthropic(msgs []map[string]any, shrunkJPEG []byte, stripOnly bool) bool {
	idx := lastUserMessageIndex(msgs)
	if idx < 0 {
		return false
	}
	blocks, ok := msgs[idx]["content"].([]map[string]any)
	if !ok {
		return false
	}
	changed := false
	if stripOnly {
		kept := make([]map[string]any, 0, len(blocks))
		for _, blk := range blocks {
			if typ, _ := blk["type"].(string); typ == "image" {
				changed = true
				continue
			}
			kept = append(kept, cloneMapDeep(blk))
		}
		if changed {
			msgs[idx]["content"] = kept
		}
		return changed
	}
	if len(shrunkJPEG) == 0 {
		return false
	}
	b64 := base64.StdEncoding.EncodeToString(shrunkJPEG)
	newBlocks := cloneMapSliceDeep(blocks)
	for i := len(newBlocks) - 1; i >= 0; i-- {
		if typ, _ := newBlocks[i]["type"].(string); typ == "image" {
			newBlocks[i]["source"] = map[string]string{
				"type":       "base64",
				"media_type": "image/jpeg",
				"data":       b64,
			}
			changed = true
			break
		}
	}
	if changed {
		msgs[idx]["content"] = newBlocks
	}
	return changed
}

func stripAllUserImagesAnthropic(msgs []map[string]any) bool {
	changed := false
	for idx := range msgs {
		if role, _ := msgs[idx]["role"].(string); role != "user" {
			continue
		}
		blocks, ok := msgs[idx]["content"].([]map[string]any)
		if !ok {
			continue
		}
		msgChanged := false
		kept := make([]map[string]any, 0, len(blocks))
		for _, blk := range blocks {
			if typ, _ := blk["type"].(string); typ == "image" {
				msgChanged = true
				continue
			}
			kept = append(kept, cloneMapDeep(blk))
		}
		if msgChanged {
			changed = true
			msgs[idx]["content"] = kept
		}
	}
	return changed
}

// AnthropicCompatConfig configures an Anthropic Messages API planner with strict security parity (Codex P1-4).
type AnthropicCompatConfig struct {
	Endpoint              string
	AllowLANPlaintextHTTP bool
	Model                 string
	APIKey                string
	APIKeyBytes           []byte // Optional byte-slice secret avoiding immutable Go string copies (Astra P2-6).
	AnthropicVersion      string
	SendImage             bool
	MaxTokens             int
	DisableThinking       *bool
	UserInstructions      string
	CostTracker           *telemetry.CostTracker
	Timeout               time.Duration
	HTTPClient            *http.Client
}

// AnthropicCompatPlanner implements Planner over Anthropic /v1/messages using structured tool_use.
type AnthropicCompatPlanner struct {
	mu               sync.Mutex
	closed           bool
	endpoint         string
	model            string
	apiKey           []byte
	anthropicVersion string
	sendImage        bool
	maxTokens        int
	disableThinking  bool
	userInstructions string
	costTracker      *telemetry.CostTracker
	client           *http.Client
}

// NewAnthropicCompatPlanner enforces endpoint HTTPS/loopback validation, TLS >= 1.2, no redirects,
// bounded response reads, and key zeroing on Close (Codex P1-4).
func NewAnthropicCompatPlanner(cfg AnthropicCompatConfig) (*AnthropicCompatPlanner, error) {
	ep := strings.TrimSpace(cfg.Endpoint)
	if ep == "" {
		ep = "https://api.anthropic.com/v1/messages"
	}
	ep, err := decision.ValidateDecisionEndpointWithPolicy(ep, cfg.AllowLANPlaintextHTTP)
	if err != nil {
		return nil, fmt.Errorf("classic anthropic: %w", err)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("classic anthropic: model is required")
	}
	var keyBuf []byte
	if len(cfg.APIKeyBytes) > 0 {
		keyBuf = bytes.Clone(bytes.TrimSpace(cfg.APIKeyBytes))
	} else if s := strings.TrimSpace(cfg.APIKey); s != "" {
		keyBuf = []byte(s)
	}
	// Remote HTTPS Anthropic endpoints require an API key; loopback and opted-in numeric LAN endpoints allow empty key (Astra P2-3, Issue #29).
	if len(keyBuf) == 0 && !config.IsKeylessLocalEndpoint(ep, cfg.AllowLANPlaintextHTTP) {
		return nil, errors.New("classic anthropic: api key is required")
	}
	ver := strings.TrimSpace(cfg.AnthropicVersion)
	if ver == "" {
		ver = defaultAnthropicVersion
	}
	cli := cloneNoRedirectClient(cfg.HTTPClient, cfg.Timeout)
	maxTok := cfg.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultClassicMaxTokens
	}
	disableThinking := true
	if cfg.DisableThinking != nil {
		disableThinking = *cfg.DisableThinking
	}
	return &AnthropicCompatPlanner{
		endpoint:         ep,
		model:            model,
		apiKey:           keyBuf,
		anthropicVersion: ver,
		sendImage:        cfg.SendImage,
		maxTokens:        maxTok,
		disableThinking:  disableThinking,
		userInstructions: config.FormatUserInstructionsPromptSection(cfg.UserInstructions),
		costTracker:      cfg.CostTracker,
		client:           cli,
	}, nil
}

// Close zeroes in-memory API key bytes and marks the planner closed (ZCode P2-8).
func (p *AnthropicCompatPlanner) Close() {
	p.mu.Lock()
	clear(p.apiKey)
	p.apiKey = nil
	p.closed = true
	p.mu.Unlock()
}

func (p *AnthropicCompatPlanner) Name() string { return "anthropic_compat:" + p.model }

// TargetKey returns the normalized (Protocol, Endpoint, Model) key used to gate raw replay.
func (p *AnthropicCompatPlanner) TargetKey() PlannerTargetKey {
	return normalizePlannerTargetKey(PlannerTargetKey{
		Protocol: string(config.CustomProtocolAnthropic),
		Endpoint: p.endpoint,
		Model:    p.model,
	})
}

func anthropicActionSchemaProperties() map[string]any {
	return map[string]any{
		"kind":             map[string]string{"type": "string", "description": "One of: open_url, open_app, move, click, double_click, right_click, drag, scroll, text, press, hotkey, release, focus_window, wait."},
		"element_id":       map[string]string{"type": "integer", "description": "Optional 1-based interactive control ID from the Interactive Controls table."},
		"x":                map[string]string{"type": "number", "description": "Target X coordinate."},
		"y":                map[string]string{"type": "number", "description": "Target Y coordinate."},
		"end_x":            map[string]string{"type": "number", "description": "Drag end X coordinate."},
		"end_y":            map[string]string{"type": "number", "description": "Drag end Y coordinate."},
		"waypoints":        map[string]any{"type": "array", "description": "Optional 1..8 intermediate [x,y] points for curved/polyline drag.", "maxItems": domain.MaxActionWaypoints, "items": map[string]any{"type": "array", "items": map[string]string{"type": "number"}, "minItems": 2, "maxItems": 2}},
		"delta_x":          map[string]string{"type": "number", "description": "Horizontal scroll delta: positive scrolls right, negative scrolls left (values within [-24, 24] are wheel steps; larger values are pixel deltas)."},
		"delta_y":          map[string]string{"type": "number", "description": "Vertical scroll delta: positive scrolls up, negative scrolls down (values within [-24, 24] are wheel steps; larger values are pixel deltas)."},
		"wait_ms":          map[string]string{"type": "integer", "description": "Read-only wait duration in milliseconds (1..5000, default 1000) ONLY for kind=\"wait\"."},
		"wait_until_ms":    map[string]string{"type": "integer", "description": "Optional monotonic task-elapsed deadline in ms for kind=\"wait\" (auto-subtracts inference RTT)."},
		"hold":             map[string]string{"type": "boolean", "description": "Optional hold flag for click, drag, press, or hotkey until a subsequent release action."},
		"text":             map[string]string{"type": "string", "description": "Required payload: for kind=\"open_url\" put the full https://... (or http://...) URL here; for kind=\"open_app\" put the application name here; for kind=\"text\" put the exact text to type here."},
		"app":              map[string]string{"type": "string", "description": "Optional target browser name ONLY for kind=\"open_url\" (e.g. \"Safari\", \"Google Chrome\", \"Brave Browser\", \"Firefox\", \"Microsoft Edge\"); omit when no specific browser is requested."},
		"keys":             map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "description": "Required non-empty key list for kind=\"press\" or kind=\"hotkey\"."},
		"mouse_button":     map[string]string{"type": "string"},
		"target_window_id": map[string]string{"type": "string", "description": "Required window ID for kind=\"focus_window\"."},
		"summary":          map[string]string{"type": "string"},
	}
}

// anthropicImmutableTools returns the fixed 5-tool definition set shared unchanged across
// Plan, PlanWithPrefix, and ReflectWithPrefix so Anthropic prompt caching stays stable.
func anthropicImmutableTools() []map[string]any {
	actionProps := anthropicActionSchemaProperties()
	desktopProps := anthropicActionSchemaProperties()
	desktopProps["working_memory"] = map[string]string{
		"type":        "string",
		"description": "Optional concise structured scratchpad of key facts/bindings/pending items to preserve across steps.",
	}
	desktopProps["recall_step"] = map[string]string{
		"type":        "integer",
		"description": "Optional 1-based prior step number to view its archived full-frame screenshot read-only (omit kind/action/actions when using recall_step).",
	}
	desktopProps["actions"] = map[string]any{
		"type":        "array",
		"description": "Optional deterministic micro-batch of 1 to 4 actions executed sequentially in the current view.",
		"minItems":    1,
		"maxItems":    MaxBatchActions,
		"items": map[string]any{
			"type":       "object",
			"properties": actionProps,
			"required":   []string{"kind"},
		},
	}
	return []map[string]any{
		{
			"name":        "desktop_action",
			"description": "Propose one bounded desktop action or a micro-batch of 1..4 actions for Dive Makeup SafetyBroker.",
			"input_schema": map[string]any{
				"type":       "object",
				"properties": desktopProps,
			},
		},
		{
			"name":        "inspect_region",
			"description": "Read-only 2x zoom inspection of a dense UI region without performing any OS action.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":              map[string]string{"type": "number"},
					"y":              map[string]string{"type": "number"},
					"width":          map[string]string{"type": "number"},
					"height":         map[string]string{"type": "number"},
					"recall_step":    map[string]string{"type": "integer", "description": "Optional 1-based prior step number to view its archived full-frame screenshot read-only (set x,y,width,height to 0 when using recall_step)."},
					"working_memory": map[string]string{"type": "string", "description": "Optional concise structured scratchpad of key facts/bindings/pending items to preserve across steps."},
					"summary":        map[string]string{"type": "string"},
				},
				"required": []string{"x", "y", "width", "height"},
			},
		},
		{
			"name":        "finish_task",
			"description": "Mark the current task as completed after verifying the desktop state.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"summary": map[string]string{"type": "string"},
				},
				"required": []string{"summary"},
			},
		},
		{
			"name":        "reflect_step",
			"description": "Emit a read-only LOW_THINK_REFLECT progress diagnosis without proposing any OS action.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"goal_satisfied":    map[string]string{"type": "boolean"},
					"should_continue":   map[string]string{"type": "boolean"},
					"verified_progress": map[string]string{"type": "boolean"},
					"failure_diagnosis": map[string]string{"type": "string"},
					"next_action_plan":  map[string]string{"type": "string"},
				},
				"required": []string{"goal_satisfied", "should_continue"},
			},
		},
		{
			"name":        "ask_clarification",
			"description": "Ask the user a brief clarification question when blocked by ambiguity before performing any OS action.",
			"input_schema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"question": map[string]string{"type": "string"},
					"reason":   map[string]string{"type": "string"},
				},
				"required": []string{"question"},
			},
		},
	}
}

func appendAnthropicMessage(msgs []map[string]any, role string, blocks []map[string]any) []map[string]any {
	if len(blocks) == 0 {
		return msgs
	}
	if len(msgs) > 0 {
		if prevRole, _ := msgs[len(msgs)-1]["role"].(string); prevRole == role {
			switch prevBlocks := msgs[len(msgs)-1]["content"].(type) {
			case []map[string]any:
				msgs[len(msgs)-1]["content"] = append(prevBlocks, blocks...)
				return msgs
			case []json.RawMessage:
				merged := make([]any, 0, len(prevBlocks)+len(blocks))
				for _, rm := range prevBlocks {
					merged = append(merged, rm)
				}
				for _, blk := range blocks {
					merged = append(merged, blk)
				}
				msgs[len(msgs)-1]["content"] = merged
				return msgs
			case []any:
				for _, blk := range blocks {
					prevBlocks = append(prevBlocks, blk)
				}
				msgs[len(msgs)-1]["content"] = prevBlocks
				return msgs
			}
		}
	}
	return append(msgs, map[string]any{"role": role, "content": blocks})
}

func appendAnthropicRawMessage(msgs []map[string]any, role string, rawBlocks []json.RawMessage) []map[string]any {
	if len(rawBlocks) == 0 {
		return msgs
	}
	if len(msgs) > 0 {
		if prevRole, _ := msgs[len(msgs)-1]["role"].(string); prevRole == role {
			switch prevBlocks := msgs[len(msgs)-1]["content"].(type) {
			case []json.RawMessage:
				msgs[len(msgs)-1]["content"] = append(prevBlocks, rawBlocks...)
				return msgs
			case []map[string]any:
				merged := make([]any, 0, len(prevBlocks)+len(rawBlocks))
				for _, blk := range prevBlocks {
					merged = append(merged, blk)
				}
				for _, rm := range rawBlocks {
					merged = append(merged, rm)
				}
				msgs[len(msgs)-1]["content"] = merged
				return msgs
			case []any:
				for _, rm := range rawBlocks {
					prevBlocks = append(prevBlocks, rm)
				}
				msgs[len(msgs)-1]["content"] = prevBlocks
				return msgs
			}
		}
	}
	return append(msgs, map[string]any{"role": role, "content": rawBlocks})
}

func isAnthropicThinkingBlockType(typ string) bool {
	return typ == "thinking" || typ == "redacted_thinking"
}

func injectCacheControlRawBlock(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return raw, false
	}
	var peek struct {
		Type         string          `json:"type"`
		CacheControl json.RawMessage `json:"cache_control"`
	}
	if err := json.Unmarshal(trimmed, &peek); err != nil {
		return raw, false
	}
	if isAnthropicThinkingBlockType(peek.Type) {
		return raw, false
	}
	if len(bytes.TrimSpace(peek.CacheControl)) > 0 {
		return raw, true
	}
	const marker = `,"cache_control":{"type":"ephemeral"}`
	if len(trimmed) == 2 {
		return json.RawMessage(`{"cache_control":{"type":"ephemeral"}}`), true
	}
	patched := make([]byte, 0, len(trimmed)+len(marker))
	patched = append(patched, trimmed[:len(trimmed)-1]...)
	patched = append(patched, marker...)
	patched = append(patched, '}')
	if !json.Valid(patched) {
		return raw, false
	}
	return json.RawMessage(patched), true
}

func applyAnthropicHistoryBreakpoint(msg map[string]any) {
	switch blks := msg["content"].(type) {
	case []map[string]any:
		for i := len(blks) - 1; i >= 0; i-- {
			if typ, _ := blks[i]["type"].(string); isAnthropicThinkingBlockType(typ) {
				continue
			}
			blks[i]["cache_control"] = map[string]string{"type": "ephemeral"}
			return
		}
	case []json.RawMessage:
		for i := len(blks) - 1; i >= 0; i-- {
			if patched, ok := injectCacheControlRawBlock(blks[i]); ok {
				blks[i] = patched
				return
			}
		}
	case []any:
		for i := len(blks) - 1; i >= 0; i-- {
			switch item := blks[i].(type) {
			case map[string]any:
				if typ, _ := item["type"].(string); isAnthropicThinkingBlockType(typ) {
					continue
				}
				item["cache_control"] = map[string]string{"type": "ephemeral"}
				return
			case json.RawMessage:
				if patched, ok := injectCacheControlRawBlock(item); ok {
					blks[i] = patched
					return
				}
			}
		}
	}
}

func extractAnthropicToolUseIDs(blocks []map[string]any) []string {
	var ids []string
	for _, blk := range blocks {
		if typ, _ := blk["type"].(string); typ == "tool_use" {
			if id, _ := blk["id"].(string); strings.TrimSpace(id) != "" {
				ids = append(ids, strings.TrimSpace(id))
			}
		}
	}
	return ids
}

func extractAnthropicToolUseIDsRaw(blocks []json.RawMessage) []string {
	var ids []string
	for _, raw := range blocks {
		var peek struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(raw, &peek); err == nil && peek.Type == "tool_use" {
			if id := strings.TrimSpace(peek.ID); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (p *AnthropicCompatPlanner) buildAnthropicMessages(history []PrefixTurn, userText string, extraImg, activeImg []byte, omitImages, addHistoryBreakpoint bool) ([]map[string]any, int, int64) {
	myKey := p.TargetKey()
	allowImg := p.sendImage && !omitImages
	msgs := make([]map[string]any, 0, len(history)+1)
	var pendingToolUseIDs []string
	wireImages := 0
	var wireImgBytes int64

	flushToolResults := func(preferredID, content string) []map[string]any {
		if len(pendingToolUseIDs) == 0 {
			return nil
		}
		if strings.TrimSpace(content) == "" {
			content = "step recorded"
		}
		out := make([]map[string]any, 0, len(pendingToolUseIDs))
		for _, id := range pendingToolUseIDs {
			text := content
			if preferredID != "" && preferredID != id {
				text = "recorded"
			}
			out = append(out, map[string]any{
				"type":        "tool_result",
				"tool_use_id": id,
				"content":     text,
			})
		}
		pendingToolUseIDs = nil
		return out
	}

	for _, turn := range history {
		switch turn.Role {
		case PrefixRoleAssistant:
			if turn.Protocol != nil && turn.Protocol.Target.Equal(myKey) && len(turn.Protocol.AnthropicBlocksRaw) > 0 {
				cloned := cloneRawMessageSlice(turn.Protocol.AnthropicBlocksRaw)
				pendingToolUseIDs = append(pendingToolUseIDs, extractAnthropicToolUseIDsRaw(cloned)...)
				msgs = appendAnthropicRawMessage(msgs, "assistant", cloned)
			} else if turn.Protocol != nil && turn.Protocol.Target.Equal(myKey) && len(turn.Protocol.AnthropicBlocks) > 0 {
				cloned := cloneMapSliceDeep(turn.Protocol.AnthropicBlocks)
				pendingToolUseIDs = append(pendingToolUseIDs, extractAnthropicToolUseIDs(cloned)...)
				msgs = appendAnthropicMessage(msgs, "assistant", cloned)
			} else {
				txt := sanitizePlannerText(turn.Text)
				if txt == "" {
					txt = "ok"
				}
				msgs = appendAnthropicMessage(msgs, "assistant", []map[string]any{
					{"type": "text", "text": txt},
				})
			}
		case PrefixRoleUser:
			txt := turn.Text
			prefID := ""
			if turn.Protocol != nil && turn.Protocol.Target.Equal(myKey) {
				prefID = strings.TrimSpace(turn.Protocol.ToolResultForID)
			}
			var blocks []map[string]any
			if len(pendingToolUseIDs) > 0 {
				resText := txt
				if strings.TrimSpace(resText) == "" {
					resText = "step recorded"
				}
				blocks = append(blocks, flushToolResults(prefID, resText)...)
			}
			blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			if allowImg && !turn.SensitiveBlocked {
				if len(turn.ExtraImageJPEG) > 0 {
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ExtraImageJPEG)))
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]string{
							"type":       "base64",
							"media_type": "image/jpeg",
							"data":       base64.StdEncoding.EncodeToString(turn.ExtraImageJPEG),
						},
					})
				}
				if len(turn.ImageJPEG) > 0 {
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ImageJPEG)))
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]string{
							"type":       "base64",
							"media_type": "image/jpeg",
							"data":       base64.StdEncoding.EncodeToString(turn.ImageJPEG),
						},
					})
				}
			}
			msgs = appendAnthropicMessage(msgs, "user", blocks)
		}
	}

	var curBlocks []map[string]any
	if len(pendingToolUseIDs) > 0 {
		curBlocks = append(curBlocks, flushToolResults("", "step recorded")...)
	}
	curBlocks = append(curBlocks, map[string]any{"type": "text", "text": userText})
	if allowImg && len(activeImg) > 0 {
		if len(extraImg) > 0 {
			wireImages++
			wireImgBytes += base64EncodedBytes(int64(len(extraImg)))
			curBlocks = append(curBlocks, map[string]any{
				"type": "image",
				"source": map[string]string{
					"type":       "base64",
					"media_type": "image/jpeg",
					"data":       base64.StdEncoding.EncodeToString(extraImg),
				},
			})
		}
		wireImages++
		wireImgBytes += base64EncodedBytes(int64(len(activeImg)))
		curBlocks = append(curBlocks, map[string]any{
			"type": "image",
			"source": map[string]string{
				"type":       "base64",
				"media_type": "image/jpeg",
				"data":       base64.StdEncoding.EncodeToString(activeImg),
			},
		})
	}
	msgs = appendAnthropicMessage(msgs, "user", curBlocks)

	// Breakpoint 2 (official Anthropic endpoint only): mark the last non-thinking block of
	// the latest stable history message (or the single initial user message when len==1).
	if addHistoryBreakpoint && config.IsOfficialAnthropicEndpoint(p.endpoint) && len(msgs) > 0 {
		bpMsgIdx := len(msgs) - 1
		if len(msgs) >= 2 {
			bpMsgIdx = len(msgs) - 2
		}
		applyAnthropicHistoryBreakpoint(msgs[bpMsgIdx])
	}
	return msgs, wireImages, wireImgBytes
}

type anthropicContentBlockWire struct {
	Type  string          `json:"type"`
	ID    string          `json:"id,omitempty"`
	Text  string          `json:"text,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

func (p *AnthropicCompatPlanner) Plan(ctx context.Context, req PlanRequest) (PlanDecision, error) {
	dec, _, err := p.execAnthropic(ctx, req, classicSystemPrompt+p.userInstructions, nil, false, req.OmitScreenshot)
	return dec, err
}

// PlanWithPrefix executes a read-only shared-prefix FAST_ACT request against Anthropic Messages.
func (p *AnthropicCompatPlanner) PlanWithPrefix(ctx context.Context, req PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
	sysPrompt := req.SystemPrompt
	if sysPrompt == "" {
		sysPrompt = ImmutablePrefixSystemPrompt(p.userInstructions)
	}
	return p.execAnthropic(ctx, req.PlanRequest, sysPrompt, req.PrefixTurns, true, req.OmitScreenshot)
}

// ReflectWithPrefix executes a read-only LOW_THINK_REFLECT call using the exact same immutable
// 5-tool set and tool_choice so Anthropic prompt cache prefixes remain intact.
func (p *AnthropicCompatPlanner) ReflectWithPrefix(ctx context.Context, req PrefixReflectRequest) (ReflectDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ReflectDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic anthropic: planner closed")
	}
	keyCopy := bytes.Clone(p.apiKey)
	p.mu.Unlock()
	defer clear(keyCopy)

	reflectCtx, cancel := context.WithTimeout(ctx, defaultReflectTimeout)
	defer cancel()

	sysPrompt := req.SystemPrompt
	if sysPrompt == "" {
		sysPrompt = ImmutablePrefixSystemPrompt(p.userInstructions)
	}
	reflectUserText := buildReflectUserPromptText(req)
	imgBytes := selectPlannerImageJPEG(PlanRequest{Observation: req.Observation, OmitScreenshot: req.OmitScreenshot})
	if req.OmitScreenshot {
		imgBytes = nil
	}
	msgs, wireImages, wireImgBytes := p.buildAnthropicMessages(req.PrefixTurns, reflectUserText, nil, imgBytes, req.OmitScreenshot, true)
	rawBlocks, meta, err := p.sendAnthropicPayload(reflectCtx, req.TaskID, sysPrompt, msgs, imgBytes, p.sendImage && !req.OmitScreenshot && len(imgBytes) > 0, true, wireImages, wireImgBytes, keyCopy)
	if err != nil {
		return ReflectDecision{}, meta, wrapReflectTimeoutErr(ctx, reflectCtx, err)
	}
	meta.AnthropicBlocksRaw = cloneRawMessageSlice(rawBlocks)

	var textFallback string
	for _, rawBlk := range rawBlocks {
		var blk anthropicContentBlockWire
		if err := json.Unmarshal(rawBlk, &blk); err != nil {
			continue
		}
		if blk.Type == "tool_use" && blk.Name == "reflect_step" {
			dec, err := ParseReflectJSON(string(blk.Input))
			if err != nil {
				return ReflectDecision{}, meta, fmt.Errorf("classic anthropic reflect: %w", err)
			}
			return dec, meta, nil
		}
		if blk.Type == "text" && textFallback == "" {
			textFallback = strings.TrimSpace(blk.Text)
		}
	}
	if textFallback != "" {
		dec, err := ParseReflectJSON(textFallback)
		if err == nil {
			return dec, meta, nil
		}
	}
	return ReflectDecision{}, meta, &SchemaValidationError{Reason: "anthropic reflect response missing reflect_step tool_use"}
}

func (p *AnthropicCompatPlanner) execAnthropic(ctx context.Context, req PlanRequest, sysPrompt string, history []PrefixTurn, isMultiTurn, omitImages bool) (PlanDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return PlanDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic anthropic: planner closed")
	}
	keyCopy := bytes.Clone(p.apiKey)
	p.mu.Unlock()
	defer clear(keyCopy)

	userText := buildUserPromptText(req)
	if isMultiTurn {
		userText = buildFastActUserPromptText(req)
	}
	imgBytes := selectPlannerImageJPEG(req)
	var extraImg []byte
	if !omitImages && len(req.RecalledJPEG) == 0 && len(req.InspectJPEG) == 0 && len(req.WaitMotionJPEG) > 0 && len(imgBytes) > 0 {
		extraImg = req.WaitMotionJPEG
	}
	if omitImages {
		imgBytes = nil
		extraImg = nil
	}
	msgs, wireImages, wireImgBytes := p.buildAnthropicMessages(history, userText, extraImg, imgBytes, omitImages, isMultiTurn)
	activeSentImg := p.sendImage && !omitImages && len(imgBytes) > 0
	rawBlocks, meta, err := p.sendAnthropicPayload(ctx, req.TaskID, sysPrompt, msgs, imgBytes, activeSentImg, isMultiTurn, wireImages, wireImgBytes, keyCopy)
	if err != nil {
		return PlanDecision{}, meta, err
	}

	var rawBlocksJSON json.RawMessage
	if isMultiTurn && len(rawBlocks) > 0 {
		meta.AnthropicBlocksRaw = cloneRawMessageSlice(rawBlocks)
		if encoded, err := json.Marshal(rawBlocks); err == nil {
			rawBlocksJSON = encoded
		}
	}

	var thought string
	for _, rawBlk := range rawBlocks {
		var blk anthropicContentBlockWire
		if err := json.Unmarshal(rawBlk, &blk); err != nil {
			continue
		}
		switch blk.Type {
		case "text":
			if thought == "" {
				thought = strings.TrimSpace(blk.Text)
			}
		case "tool_use":
			switch blk.Name {
			case "inspect_region":
				var insp struct {
					X             float64 `json:"x"`
					Y             float64 `json:"y"`
					Width         float64 `json:"width"`
					Height        float64 `json:"height"`
					RecallStep    int     `json:"recall_step"`
					WorkingMemory string  `json:"working_memory"`
					Summary       string  `json:"summary"`
				}
				if err := json.Unmarshal(blk.Input, &insp); err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: fmt.Sprintf("decode inspect_region: %v", err)})
				}
				if insp.RecallStep != 0 {
					dec, err := (jsonPlanWire{
						Summary:       insp.Summary,
						Thought:       thought,
						WorkingMemory: insp.WorkingMemory,
						RecallStep:    insp.RecallStep,
					}).toDecision()
					if err != nil {
						return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", err)
					}
					if len(rawBlocksJSON) > 0 {
						dec.ExtraContent = rawBlocksJSON
					}
					return dec, meta, nil
				}
				dec, err := (jsonPlanWire{
					Summary:       insp.Summary,
					Thought:       thought,
					WorkingMemory: insp.WorkingMemory,
					InspectROI: &jsonInspectROIWire{
						X:      insp.X,
						Y:      insp.Y,
						Width:  insp.Width,
						Height: insp.Height,
					},
				}).toDecision()
				if err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", err)
				}
				if len(rawBlocksJSON) > 0 {
					dec.ExtraContent = rawBlocksJSON
				}
				return dec, meta, nil
			case "finish_task":
				var fin struct {
					Summary string `json:"summary"`
				}
				if err := json.Unmarshal(blk.Input, &fin); err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: fmt.Sprintf("decode finish_task: %v", err)})
				}
				dec := PlanDecision{Done: true, Summary: sanitizePlannerText(fin.Summary), Thought: sanitizePlannerText(thought)}
				if len(rawBlocksJSON) > 0 {
					dec.ExtraContent = rawBlocksJSON
				}
				return dec, meta, nil
			case "ask_clarification":
				var ask struct {
					Question string `json:"question"`
					Reason   string `json:"reason"`
				}
				if err := json.Unmarshal(blk.Input, &ask); err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: fmt.Sprintf("decode ask_clarification: %v", err)})
				}
				q := sanitizePlannerText(ask.Question)
				if q == "" {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: "ask_clarification requires non-empty question"})
				}
				dec := PlanDecision{
					ClarifyQuestion: q,
					Summary:         sanitizePlannerText(ask.Reason),
					Thought:         sanitizePlannerText(thought),
				}
				if len(rawBlocksJSON) > 0 {
					dec.ExtraContent = rawBlocksJSON
				}
				return dec, meta, nil
			case "desktop_action":
				var batchProbe struct {
					Actions       []jsonActionWire `json:"actions"`
					WorkingMemory string           `json:"working_memory"`
					RecallStep    int              `json:"recall_step"`
					Summary       string           `json:"summary"`
				}
				if err := json.Unmarshal(blk.Input, &batchProbe); err == nil && batchProbe.RecallStep != 0 {
					var rawMap map[string]json.RawMessage
					_ = json.Unmarshal(blk.Input, &rawMap)
					if len(batchProbe.Actions) > 0 || (rawMap["kind"] != nil && strings.TrimSpace(string(rawMap["kind"])) != `""` && strings.TrimSpace(string(rawMap["kind"])) != "null") {
						return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: "desktop_action recall_step must not be combined with action/actions"})
					}
					dec, err := (jsonPlanWire{
						Summary:       batchProbe.Summary,
						Thought:       thought,
						WorkingMemory: batchProbe.WorkingMemory,
						RecallStep:    batchProbe.RecallStep,
					}).toDecision()
					if err != nil {
						return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", err)
					}
					if len(rawBlocksJSON) > 0 {
						dec.ExtraContent = rawBlocksJSON
					}
					return dec, meta, nil
				}
				if err := json.Unmarshal(blk.Input, &batchProbe); err == nil && len(batchProbe.Actions) > 0 {
					dec, err := (jsonPlanWire{
						Done:          false,
						Summary:       batchProbe.Summary,
						Thought:       thought,
						WorkingMemory: batchProbe.WorkingMemory,
						Actions:       batchProbe.Actions,
					}).toDecision()
					if err != nil {
						return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", err)
					}
					if len(rawBlocksJSON) > 0 {
						dec.ExtraContent = rawBlocksJSON
					}
					return dec, meta, nil
				}
				var act jsonActionWire
				if err := json.Unmarshal(blk.Input, &act); err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: fmt.Sprintf("decode desktop_action: %v", err)})
				}
				dec, err := (jsonPlanWire{
					Done:          false,
					Summary:       act.Summary,
					Thought:       thought,
					WorkingMemory: batchProbe.WorkingMemory,
					Action:        &act,
				}).toDecision()
				if err != nil {
					return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", err)
				}
				if len(rawBlocksJSON) > 0 {
					dec.ExtraContent = rawBlocksJSON
				}
				return dec, meta, nil
			case "reflect_step":
				return PlanDecision{}, meta, fmt.Errorf("classic anthropic: %w", &SchemaValidationError{Reason: "unexpected reflect_step tool_use during FAST_ACT planning"})
			}
		}
	}
	return PlanDecision{}, meta, errors.New("classic anthropic: response contained neither desktop_action, inspect_region, ask_clarification, nor finish_task tool_use")
}

func (p *AnthropicCompatPlanner) sendAnthropicPayload(ctx context.Context, taskID, sysPrompt string, msgs []map[string]any, activeImg []byte, activeSentImg, isMultiTurn bool, wireImages int, wireImgBytes int64, keyCopy []byte) ([]json.RawMessage, PrefixCallMeta, error) {
	baseMeta := PrefixCallMeta{
		ImagesInWire:   wireImages,
		WireImageBytes: wireImgBytes,
		Target:         p.TargetKey(),
	}
	// Breakpoint 1 (official Anthropic endpoint): system[0] covers immutable tools -> system prefix.
	var systemField any = sysPrompt
	if config.IsOfficialAnthropicEndpoint(p.endpoint) {
		systemField = []map[string]any{
			{
				"type":          "text",
				"text":          sysPrompt,
				"cache_control": map[string]string{"type": "ephemeral"},
			},
		}
	}
	bodyObj := map[string]any{
		"model":       p.model,
		"max_tokens":  p.maxTokens,
		"temperature": 0,
		"system":      systemField,
		"tool_choice": map[string]string{"type": "any"},
		"tools":       anthropicImmutableTools(),
		"messages":    msgs,
	}

	sendOnce := func(payload map[string]any) (int, time.Duration, []byte, error) {
		rawReq, err := json.Marshal(payload)
		if err != nil {
			return 0, 0, nil, err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(rawReq))
		if err != nil {
			return 0, 0, nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if len(keyCopy) > 0 {
			httpReq.Header.Set("x-api-key", string(keyCopy))
		}
		httpReq.Header.Set("anthropic-version", p.anthropicVersion)
		if hk, hv, ok := config.OpenCodeSessionHeader(p.endpoint, "plan", taskID); ok && httpReq.Header.Get(hk) == "" {
			httpReq.Header.Set(hk, hv)
		}
		resp, err := p.client.Do(httpReq)
		if err != nil {
			return 0, 0, nil, sanitizeClassicTransportErr(classicPlannerProviderLabel(p.endpoint, config.CustomProtocolAnthropic), err)
		}
		defer func() { _ = resp.Body.Close() }()
		retryAfter := parseRetryAfterHeader(resp.Header)
		rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxClassicResponseBytes+1))
		if err != nil {
			return resp.StatusCode, retryAfter, nil, fmt.Errorf("classic anthropic: read body: %w", err)
		}
		if len(rawResp) > maxClassicResponseBytes {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp.StatusCode, retryAfter, nil, errors.New("classic anthropic: response exceeds 256 KiB cap")
			}
			rawResp = rawResp[:min(len(rawResp), maxClassicResponseBytes)]
		}
		return resp.StatusCode, retryAfter, rawResp, nil
	}

	statusCode, retryAfter, rawResp, err := sendOnce(bodyObj)
	if err != nil {
		return nil, baseMeta, err
	}
	providerLabel := classicPlannerProviderLabel(p.endpoint, config.CustomProtocolAnthropic)
	if statusCode == http.StatusRequestEntityTooLarge && ctx.Err() == nil {
		if isMultiTurn {
			return nil, baseMeta, fmt.Errorf("%w: %w", ErrPayloadTooLarge, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter})
		}
		if activeSentImg {
			if shrunkJPEG, ok := shrinkJPEGFor413SameDim(activeImg); ok {
				shrunkObj := clonePlannerBody(bodyObj)
				if mList, okMsgs := shrunkObj["messages"].([]map[string]any); okMsgs && replaceLastUserImageAnthropic(mList, shrunkJPEG, false) {
					bodyObj = shrunkObj
					baseMeta.WireImageBytes += base64EncodedBytes(int64(len(shrunkJPEG)))
					statusCode, retryAfter, rawResp, err = sendOnce(shrunkObj)
					if err != nil {
						return nil, baseMeta, err
					}
				}
			}
		}
	}
	if wireImages > 0 && config.IsLlamaCppMissingMMProjStatus(statusCode) && config.IsLlamaCppMissingMMProjError(rawResp) {
		return nil, baseMeta, fmt.Errorf("classic %s: %s (HTTP %d)", providerLabel, config.ErrLlamaCppMMProjMissingMsg, statusCode)
	}
	if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && ctx.Err() == nil && wireImages > 0 {
		if config.IsExplicitVisionUnsupportedError(rawResp) {
			retryObj := clonePlannerBody(bodyObj)
			if mList, ok := retryObj["messages"].([]map[string]any); ok && stripAllUserImagesAnthropic(mList) {
				baseMeta.ImagesInWire = 0
				statusCode, retryAfter, rawResp, err = sendOnce(retryObj)
				if err != nil {
					return nil, baseMeta, err
				}
			}
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		return nil, baseMeta, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter}
	}

	var parsed struct {
		Content []json.RawMessage `json:"content"`
		Usage   struct {
			InputTokens              int64  `json:"input_tokens"`
			OutputTokens             int64  `json:"output_tokens"`
			CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return nil, baseMeta, fmt.Errorf("classic anthropic: decode envelope: %w", err)
	}
	var cacheRead, cacheCreate int64
	cacheKnown := false
	if parsed.Usage.CacheReadInputTokens != nil {
		cacheRead = max(*parsed.Usage.CacheReadInputTokens, 0)
		cacheKnown = true
	}
	if parsed.Usage.CacheCreationInputTokens != nil {
		cacheCreate = max(*parsed.Usage.CacheCreationInputTokens, 0)
		cacheKnown = true
	}
	// Anthropic reports input_tokens excluding cache_read_input_tokens and cache_creation_input_tokens;
	// normalize to total prompt tokens while keeping read vs creation strictly separate.
	totalIn := max(parsed.Usage.InputTokens, 0) + cacheRead + cacheCreate
	recordUsageWithCache(
		p.costTracker,
		p.endpoint,
		providerLabel,
		p.model,
		totalIn,
		parsed.Usage.OutputTokens,
		cacheRead,
		cacheCreate,
		0,
	)
	meta := PrefixCallMeta{
		PromptTokens:        totalIn,
		CachedReadTokens:    cacheRead,
		CacheCreationTokens: cacheCreate,
		OutputTokens:        max(parsed.Usage.OutputTokens, 0),
		CacheUsageKnown:     cacheKnown,
		ImagesInWire:        baseMeta.ImagesInWire,
		WireImageBytes:      baseMeta.WireImageBytes,
		Target:              p.TargetKey(),
	}
	return parsed.Content, meta, nil
}
