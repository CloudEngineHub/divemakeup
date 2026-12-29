package classic

import (
	"bufio"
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
	"sync/atomic"
	"time"

	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/decision"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func replaceLastUserImageChat(msgs []map[string]any, shrunkJPEG []byte, stripOnly bool) bool {
	idx := lastUserMessageIndex(msgs)
	if idx < 0 {
		return false
	}
	parts, ok := msgs[idx]["content"].([]map[string]any)
	if !ok {
		return false
	}
	changed := false
	if stripOnly {
		kept := make([]map[string]any, 0, len(parts))
		var textJoin strings.Builder
		onlyText := true
		for _, part := range parts {
			if typ, _ := part["type"].(string); typ == "image_url" {
				changed = true
				continue
			}
			if typ, _ := part["type"].(string); typ == "text" {
				if txt, _ := part["text"].(string); txt != "" {
					if textJoin.Len() > 0 {
						textJoin.WriteByte('\n')
					}
					textJoin.WriteString(txt)
				}
			} else {
				onlyText = false
			}
			kept = append(kept, part)
		}
		if !changed {
			return false
		}
		if onlyText && len(kept) <= 1 {
			msgs[idx]["content"] = textJoin.String()
		} else {
			msgs[idx]["content"] = kept
		}
		return true
	}
	if len(shrunkJPEG) == 0 {
		return false
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(shrunkJPEG)
	newParts := cloneMapSliceDeep(parts)
	for i := len(newParts) - 1; i >= 0; i-- {
		if typ, _ := newParts[i]["type"].(string); typ == "image_url" {
			newParts[i]["image_url"] = map[string]string{"url": dataURL}
			changed = true
			break
		}
	}
	if changed {
		msgs[idx]["content"] = newParts
	}
	return changed
}

func replaceLastUserImageResponses(items []map[string]any, shrunkJPEG []byte, stripOnly bool) bool {
	idx := lastUserMessageIndex(items)
	if idx < 0 {
		return false
	}
	parts, ok := items[idx]["content"].([]map[string]any)
	if !ok {
		return false
	}
	changed := false
	if stripOnly {
		kept := make([]map[string]any, 0, len(parts))
		for _, part := range parts {
			if typ, _ := part["type"].(string); typ == "input_image" {
				changed = true
				continue
			}
			kept = append(kept, cloneMapDeep(part))
		}
		if changed {
			items[idx]["content"] = kept
		}
		return changed
	}
	if len(shrunkJPEG) == 0 {
		return false
	}
	dataURL := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(shrunkJPEG)
	newParts := cloneMapSliceDeep(parts)
	for i := len(newParts) - 1; i >= 0; i-- {
		if typ, _ := newParts[i]["type"].(string); typ == "input_image" {
			newParts[i]["image_url"] = dataURL
			changed = true
			break
		}
	}
	if changed {
		items[idx]["content"] = newParts
	}
	return changed
}

func stripAllUserImagesChat(msgs []map[string]any) bool {
	changed := false
	for idx := range msgs {
		if role, _ := msgs[idx]["role"].(string); role != "user" {
			continue
		}
		parts, ok := msgs[idx]["content"].([]map[string]any)
		if !ok {
			continue
		}
		msgChanged := false
		kept := make([]map[string]any, 0, len(parts))
		var textJoin strings.Builder
		onlyText := true
		for _, part := range parts {
			if typ, _ := part["type"].(string); typ == "image_url" {
				msgChanged = true
				continue
			}
			if typ, _ := part["type"].(string); typ == "text" {
				if txt, _ := part["text"].(string); txt != "" {
					if textJoin.Len() > 0 {
						textJoin.WriteByte('\n')
					}
					textJoin.WriteString(txt)
				}
			} else {
				onlyText = false
			}
			kept = append(kept, cloneMapDeep(part))
		}
		if msgChanged {
			changed = true
			if onlyText && len(kept) <= 1 {
				msgs[idx]["content"] = textJoin.String()
			} else {
				msgs[idx]["content"] = kept
			}
		}
	}
	return changed
}

func stripAllUserImagesResponses(items []map[string]any) bool {
	changed := false
	for idx := range items {
		if role, _ := items[idx]["role"].(string); role != "user" {
			continue
		}
		parts, ok := items[idx]["content"].([]map[string]any)
		if !ok {
			continue
		}
		msgChanged := false
		kept := make([]map[string]any, 0, len(parts))
		for _, part := range parts {
			if typ, _ := part["type"].(string); typ == "input_image" {
				msgChanged = true
				continue
			}
			kept = append(kept, cloneMapDeep(part))
		}
		if msgChanged {
			changed = true
			items[idx]["content"] = kept
		}
	}
	return changed
}

func appendChatUserMessage(msgs []map[string]any, txt string, imgJPEG []byte) []map[string]any {
	return appendChatUserMessageWithImages(msgs, txt, imgJPEG)
}

func appendChatUserMessageWithImages(msgs []map[string]any, txt string, imgs ...[]byte) []map[string]any {
	parts := []map[string]any{{"type": "text", "text": txt}}
	hasImg := false
	for _, imgJPEG := range imgs {
		if len(imgJPEG) == 0 {
			continue
		}
		hasImg = true
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]string{
				"url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(imgJPEG),
			},
		})
	}
	if len(msgs) > 0 {
		if prevRole, _ := msgs[len(msgs)-1]["role"].(string); prevRole == "user" {
			var prevParts []map[string]any
			switch cur := msgs[len(msgs)-1]["content"].(type) {
			case []map[string]any:
				prevParts = cur
			case string:
				prevParts = []map[string]any{{"type": "text", "text": cur}}
			}
			msgs[len(msgs)-1]["content"] = append(prevParts, parts...)
			return msgs
		}
	}
	if !hasImg {
		return append(msgs, map[string]any{"role": "user", "content": txt})
	}
	return append(msgs, map[string]any{"role": "user", "content": parts})
}

func appendResponsesUserMessage(items []map[string]any, parts []map[string]any) []map[string]any {
	if len(parts) == 0 {
		return items
	}
	if len(items) > 0 {
		if prevRole, _ := items[len(items)-1]["role"].(string); prevRole == "user" {
			if prevParts, ok := items[len(items)-1]["content"].([]map[string]any); ok {
				items[len(items)-1]["content"] = append(prevParts, parts...)
				return items
			}
		}
	}
	return append(items, map[string]any{"type": "message", "role": "user", "content": parts})
}

// FlexibleToolArguments tolerates OpenAI-compatible tool call arguments encoded as null/empty,
// a raw JSON object, a JSON string, or up to 2 nested JSON stringifications, while always
// marshaling back out as a standard JSON string for OpenAI chat-completions wire compatibility.
type FlexibleToolArguments string

// MarshalJSON always emits tool call arguments as a JSON string for OpenAI wire compatibility.
func (a FlexibleToolArguments) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(a))
}

// UnmarshalJSON accepts null/empty, raw JSON objects, JSON strings, and up to 2 nested
// JSON stringifications, returning a clean error for malformed JSON or unsupported types.
func (a *FlexibleToolArguments) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*a = "{}"
		return nil
	}
	switch trimmed[0] {
	case '{':
		if !json.Valid(trimmed) {
			return errors.New("classic openai: malformed JSON object in tool call arguments")
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err != nil {
			return fmt.Errorf("classic openai: compact tool call arguments: %w", err)
		}
		*a = FlexibleToolArguments(compacted.String())
		return nil
	case '"':
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("classic openai: malformed JSON string in tool call arguments: %w", err)
		}
		cur := strings.TrimSpace(s)
		if cur == "" || cur == "null" {
			*a = "{}"
			return nil
		}
		for depth := 0; depth < 2; depth++ {
			if !strings.HasPrefix(cur, "\"") {
				break
			}
			var inner string
			if err := json.Unmarshal([]byte(cur), &inner); err != nil {
				return fmt.Errorf("classic openai: malformed nested JSON string in tool call arguments: %w", err)
			}
			cur = strings.TrimSpace(inner)
			if cur == "" || cur == "null" {
				*a = "{}"
				return nil
			}
		}
		if strings.HasPrefix(cur, "\"") {
			return errors.New("classic openai: tool call arguments exceeded maximum nested stringification depth")
		}
		if cur[0] == '{' {
			if !json.Valid([]byte(cur)) {
				return errors.New("classic openai: malformed JSON object inside tool call arguments string")
			}
			var compacted bytes.Buffer
			if err := json.Compact(&compacted, []byte(cur)); err != nil {
				return fmt.Errorf("classic openai: compact tool call arguments: %w", err)
			}
			*a = FlexibleToolArguments(compacted.String())
			return nil
		}
		if cur[0] == '[' || cur[0] == 't' || cur[0] == 'f' || cur[0] == '-' || (cur[0] >= '0' && cur[0] <= '9') {
			if json.Valid([]byte(cur)) {
				return errors.New("classic openai: unsupported non-object JSON value in tool call arguments")
			}
		}
		return errors.New("classic openai: malformed JSON object in tool call arguments")
	default:
		return errors.New("classic openai: unsupported tool call arguments JSON type")
	}
}

// OpenAIToolCallFunctionWire models an OpenAI-compatible tool call function payload.
type OpenAIToolCallFunctionWire struct {
	Name      string                `json:"name"`
	Arguments FlexibleToolArguments `json:"arguments"`
}

// OpenAIToolCallWire models an OpenAI-compatible tool call preserving vendor extra_content
// (such as Google Gemini OpenAI-compat extra_content.google.thought_signature).
type OpenAIToolCallWire struct {
	ID           string                     `json:"id,omitempty"`
	Type         string                     `json:"type,omitempty"`
	Function     OpenAIToolCallFunctionWire `json:"function"`
	ExtraContent json.RawMessage            `json:"extra_content,omitempty"`
}

// OpenAIMessageWire models an OpenAI-compatible chat message preserving tool_calls and extra_content.
type OpenAIMessageWire struct {
	Role             string               `json:"role"`
	Content          string               `json:"content,omitempty"`
	ReasoningContent string               `json:"reasoning_content,omitempty"`
	Reasoning        string               `json:"reasoning,omitempty"`
	ToolCalls        []OpenAIToolCallWire `json:"tool_calls,omitempty"`
	ExtraContent     json.RawMessage      `json:"extra_content,omitempty"`
}

// OpenAICompatConfig configures an OpenAI-compatible Classic planner (OpenCode Go DeepSeek V4.1 Flash,
// OpenAI GPT, Ollama, or LM Studio).
type OpenAICompatConfig struct {
	Endpoint              string
	AllowLANPlaintextHTTP bool
	Model                 string
	APIKey                string
	APIKeyBytes           []byte // Optional byte-slice secret avoiding immutable Go string copies (Astra P2-6).
	ExtraHeaders          map[string]string
	SendImage             bool
	MaxTokens             int
	DisableThinking       *bool // Defaults to true for structured Classic desktop JSON planning when nil.
	ReasoningEffort       string
	UserInstructions      string
	ServiceTier           string
	LocalLLM              config.LocalLLMConfig
	EnableStreamPreHover  bool
	CostTracker           *telemetry.CostTracker
	Timeout               time.Duration
	HTTPClient            *http.Client
}

// OpenAICompatPlanner implements Planner over OpenAI-compatible Chat Completions endpoints.
type OpenAICompatPlanner struct {
	mu                   sync.Mutex
	closed               bool
	endpoint             string
	model                string
	apiKey               []byte
	extraHeaders         map[string]string
	sendImage            bool
	maxTokens            int
	disableThinking      bool
	reasoningEffort      string
	userInstructions     string
	serviceTier          string
	localLLM             config.LocalLLMConfig
	enableStreamPreHover bool
	grammarUnsupported   atomic.Bool
	costTracker          *telemetry.CostTracker
	client               *http.Client
}

// NewOpenAICompatPlanner validates endpoint TLS/loopback rules and initializes a hardened OpenAI-compatible planner.
func NewOpenAICompatPlanner(cfg OpenAICompatConfig) (*OpenAICompatPlanner, error) {
	ep, err := decision.ValidateDecisionEndpointWithPolicy(strings.TrimSpace(cfg.Endpoint), cfg.AllowLANPlaintextHTTP)
	if err != nil {
		return nil, fmt.Errorf("classic openai: %w", err)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("classic openai: model is required")
	}
	cli := cloneNoRedirectClient(cfg.HTTPClient, cfg.Timeout)
	hdrs := make(map[string]string, len(cfg.ExtraHeaders))
	for k, v := range cfg.ExtraHeaders {
		// Never allow ExtraHeaders to override Authorization or Content-Type (ZCode P2-6).
		if strings.EqualFold(strings.TrimSpace(k), "Authorization") || strings.EqualFold(strings.TrimSpace(k), "Content-Type") {
			continue
		}
		hdrs[k] = v
	}
	var keyBuf []byte
	if len(cfg.APIKeyBytes) > 0 {
		keyBuf = bytes.Clone(bytes.TrimSpace(cfg.APIKeyBytes))
	} else if s := strings.TrimSpace(cfg.APIKey); s != "" {
		keyBuf = []byte(s)
	}
	maxTok := cfg.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultClassicMaxTokens
	}
	disableThinking := true
	if cfg.DisableThinking != nil {
		disableThinking = *cfg.DisableThinking
	}
	return &OpenAICompatPlanner{
		endpoint:             ep,
		model:                model,
		apiKey:               keyBuf,
		extraHeaders:         hdrs,
		sendImage:            cfg.SendImage,
		maxTokens:            maxTok,
		disableThinking:      disableThinking,
		reasoningEffort:      strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort)),
		userInstructions:     config.FormatUserInstructionsPromptSection(cfg.UserInstructions),
		serviceTier:          normalizeServiceTier(cfg.ServiceTier),
		localLLM:             cfg.LocalLLM,
		enableStreamPreHover: cfg.EnableStreamPreHover,
		costTracker:          cfg.CostTracker,
		client:               cli,
	}, nil
}

// Close zeroes in-memory API key bytes and marks the planner closed (ZCode P2-8).
func (p *OpenAICompatPlanner) Close() {
	p.mu.Lock()
	clear(p.apiKey)
	p.apiKey = nil
	p.closed = true
	p.mu.Unlock()
}

func (p *OpenAICompatPlanner) Name() string { return "openai_compat:" + p.model }

// TargetKey returns the normalized (Protocol, Endpoint, Model) key used to gate raw replay.
func (p *OpenAICompatPlanner) TargetKey() PlannerTargetKey {
	return normalizePlannerTargetKey(PlannerTargetKey{
		Protocol: string(config.CustomProtocolOpenAI),
		Endpoint: p.endpoint,
		Model:    p.model,
	})
}

func (p *OpenAICompatPlanner) Plan(ctx context.Context, req PlanRequest) (PlanDecision, error) {
	dec, _, err := p.execChat(ctx, req, classicSystemPrompt+p.userInstructions, nil, false, false, false)
	return dec, err
}

// PlanWithPrefix executes a read-only shared-prefix FAST_ACT request against OpenAI-compatible Chat Completions.
func (p *OpenAICompatPlanner) PlanWithPrefix(ctx context.Context, req PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
	sysPrompt := req.SystemPrompt
	if sysPrompt == "" {
		sysPrompt = ImmutablePrefixSystemPrompt(p.userInstructions)
	}
	return p.execChat(ctx, req.PlanRequest, sysPrompt, req.PrefixTurns, true, false, req.OmitScreenshot)
}

// ReflectWithPrefix executes a read-only same-prefix LOW_THINK_REFLECT call with identical
// thinking parameters (preserving prompt cache prefix) and dedicated timeout isolation.
func (p *OpenAICompatPlanner) ReflectWithPrefix(ctx context.Context, req PrefixReflectRequest) (ReflectDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ReflectDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic openai: planner closed")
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
	msgs, wireImages, wireImgBytes := p.buildChatMessages(sysPrompt, req.PrefixTurns, reflectUserText, nil, imgBytes, req.OmitScreenshot)
	rawPlan, _, meta, err := p.sendChatPayload(reflectCtx, req.TaskID, msgs, imgBytes, wireImages > 0, req.OmitScreenshot, true, true, wireImages, wireImgBytes, keyCopy, nil)
	if err != nil {
		return ReflectDecision{}, meta, wrapReflectTimeoutErr(ctx, reflectCtx, err)
	}
	dec, err := ParseReflectJSON(rawPlan)
	if err != nil {
		return ReflectDecision{}, meta, fmt.Errorf("classic openai reflect: %w", err)
	}
	return dec, meta, nil
}

func (p *OpenAICompatPlanner) buildChatMessages(sysPrompt string, history []PrefixTurn, userText string, extraImg, activeImg []byte, omitImages bool) ([]map[string]any, int, int64) {
	myKey := p.TargetKey()
	allowImg := p.sendImage && !omitImages && !config.IsKnownTextOnlyModel(p.model)
	msgs := make([]map[string]any, 0, len(history)+2)
	msgs = append(msgs, map[string]any{"role": "system", "content": sysPrompt})
	wireImages := 0
	var wireImgBytes int64

	for _, turn := range history {
		switch turn.Role {
		case PrefixRoleUser:
			var imgs [][]byte
			if allowImg && !turn.SensitiveBlocked {
				if len(turn.ExtraImageJPEG) > 0 {
					imgs = append(imgs, turn.ExtraImageJPEG)
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ExtraImageJPEG)))
				}
				if len(turn.ImageJPEG) > 0 {
					imgs = append(imgs, turn.ImageJPEG)
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ImageJPEG)))
				}
			}
			msgs = appendChatUserMessageWithImages(msgs, turn.Text, imgs...)
		case PrefixRoleAssistant:
			if turn.Protocol != nil && turn.Protocol.Target.Equal(myKey) {
				m := map[string]any{"role": "assistant"}
				if turn.Protocol.RawAssistantText != "" {
					m["content"] = turn.Protocol.RawAssistantText
				} else if turn.Text != "" {
					m["content"] = turn.Text
				}
				if len(turn.Protocol.ToolCalls) > 0 {
					tcCopy := make([]OpenAIToolCallWire, len(turn.Protocol.ToolCalls))
					for i, tc := range turn.Protocol.ToolCalls {
						c := tc
						if len(tc.ExtraContent) > 0 {
							c.ExtraContent = append(json.RawMessage(nil), tc.ExtraContent...)
						}
						tcCopy[i] = c
					}
					m["tool_calls"] = tcCopy
				}
				if len(turn.Protocol.ExtraContent) > 0 {
					m["extra_content"] = append(json.RawMessage(nil), turn.Protocol.ExtraContent...)
				}
				msgs = append(msgs, m)
			} else {
				msgs = append(msgs, map[string]any{"role": "assistant", "content": sanitizePlannerText(turn.Text)})
			}
		}
	}

	var curImgs [][]byte
	if allowImg && len(activeImg) > 0 {
		if len(extraImg) > 0 {
			curImgs = append(curImgs, extraImg)
			wireImages++
			wireImgBytes += base64EncodedBytes(int64(len(extraImg)))
		}
		curImgs = append(curImgs, activeImg)
		wireImages++
		wireImgBytes += base64EncodedBytes(int64(len(activeImg)))
	}
	msgs = appendChatUserMessageWithImages(msgs, userText, curImgs...)
	return msgs, wireImages, wireImgBytes
}

func (p *OpenAICompatPlanner) execChat(ctx context.Context, req PlanRequest, sysPrompt string, history []PrefixTurn, isMultiTurn, isReflect, omitImages bool) (PlanDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return PlanDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic openai: planner closed")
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
	msgs, wireImages, wireImgBytes := p.buildChatMessages(sysPrompt, history, userText, extraImg, imgBytes, omitImages)
	activeSentImg := p.sendImage && !omitImages && len(imgBytes) > 0 && !config.IsKnownTextOnlyModel(p.model)
	var preHoverCB func(kind string, x, y float64, elemID int)
	if !isReflect && p.enableStreamPreHover && req.OnStreamPreHover != nil {
		rawCB := req.OnStreamPreHover
		rescalePreHover := activeSentImg && isNormalized1000PlannerModel(p.endpoint, p.model)
		reqCopy := req
		imgCopy := imgBytes
		preHoverCB = func(kind string, x, y float64, elemID int) {
			if rescalePreHover && elemID == 0 {
				tmpAct := domain.Action{Kind: domain.ActionKind(kind), TargetPoint: domain.Point{X: x, Y: y}}
				tmpDec := PlanDecision{Action: &tmpAct, Actions: []domain.Action{tmpAct}, ActionElementIDs: []int{0}}
				if rescaleNormalized1000Decision(&tmpDec, reqCopy, imgCopy) == nil && tmpDec.Action != nil {
					x = tmpDec.Action.TargetPoint.X
					y = tmpDec.Action.TargetPoint.Y
				} else {
					return
				}
			}
			rawCB(kind, x, y, elemID)
		}
	}
	rawPlan, extraContent, meta, err := p.sendChatPayload(ctx, req.TaskID, msgs, imgBytes, activeSentImg, omitImages, isMultiTurn, isReflect, wireImages, wireImgBytes, keyCopy, preHoverCB)
	if err != nil {
		return PlanDecision{}, meta, err
	}

	dec, err := ParsePlanJSON(rawPlan)
	if err != nil {
		return PlanDecision{}, meta, fmt.Errorf("classic openai: %w", err)
	}
	if activeSentImg && meta.ImagesInWire > 0 && isNormalized1000PlannerModel(p.endpoint, p.model) {
		if err := rescaleNormalized1000Decision(&dec, req, imgBytes); err != nil {
			return PlanDecision{}, meta, fmt.Errorf("classic openai: %w", err)
		}
	}
	if len(extraContent) > 0 {
		dec.ExtraContent = append(json.RawMessage(nil), extraContent...)
	}
	return dec, meta, nil
}

func readOpenAIStreamResponse(body io.Reader, preHoverCB func(kind string, x, y float64, elemID int)) ([]byte, error) {
	scanner := bufio.NewScanner(io.LimitReader(body, int64(maxClassicResponseBytes*4)+1))
	scanner.Buffer(make([]byte, 0, 16*1024), maxClassicResponseBytes)

	var (
		contentBuf       strings.Builder
		reasoningBuf     strings.Builder
		reasoningAltBuf  strings.Builder
		toolArgsBuf      strings.Builder
		toolName         string
		toolID           string
		toolType         string
		toolExtraContent json.RawMessage
		msgExtraContent  json.RawMessage
		finishReason     string
		sawToolCall      bool
		preHoverFired    bool
		lastUsage        json.RawMessage
	)

	type sseChunk struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content          string          `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				Reasoning        string          `json:"reasoning"`
				ExtraContent     json.RawMessage `json:"extra_content"`
				ToolCalls        []struct {
					Index    int             `json:"index"`
					ID       string          `json:"id"`
					Type     string          `json:"type"`
					Extra    json.RawMessage `json:"extra_content"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" || strings.HasPrefix(line, ":") || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk sseChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if len(chunk.Error) > 0 && !bytes.Equal(bytes.TrimSpace(chunk.Error), []byte("null")) {
			return nil, errors.New("classic openai: upstream SSE stream returned error")
		}
		if len(chunk.Usage) > 0 && !bytes.Equal(bytes.TrimSpace(chunk.Usage), []byte("null")) {
			lastUsage = append(json.RawMessage(nil), chunk.Usage...)
		}
		if len(chunk.Choices) > 0 {
			ch := chunk.Choices[0]
			if ch.FinishReason != "" {
				finishReason = ch.FinishReason
			}
			if ch.Delta.Content != "" && contentBuf.Len()+len(ch.Delta.Content) <= maxClassicResponseBytes {
				contentBuf.WriteString(ch.Delta.Content)
			}
			if ch.Delta.ReasoningContent != "" && reasoningBuf.Len()+len(ch.Delta.ReasoningContent) <= maxClassicResponseBytes {
				reasoningBuf.WriteString(ch.Delta.ReasoningContent)
			}
			if ch.Delta.Reasoning != "" && reasoningAltBuf.Len()+len(ch.Delta.Reasoning) <= maxClassicResponseBytes {
				reasoningAltBuf.WriteString(ch.Delta.Reasoning)
			}
			if len(ch.Delta.ExtraContent) > 0 && len(msgExtraContent) == 0 {
				msgExtraContent = append(json.RawMessage(nil), ch.Delta.ExtraContent...)
			}
			for _, tc := range ch.Delta.ToolCalls {
				if tc.Index != 0 {
					continue
				}
				sawToolCall = true
				if tc.ID != "" {
					toolID = tc.ID
				}
				if tc.Type != "" {
					toolType = tc.Type
				}
				if tc.Function.Name != "" {
					toolName = tc.Function.Name
				}
				if tc.Function.Arguments != "" && toolArgsBuf.Len()+len(tc.Function.Arguments) <= maxClassicResponseBytes {
					toolArgsBuf.WriteString(tc.Function.Arguments)
				}
				if len(tc.Extra) > 0 && len(toolExtraContent) == 0 {
					toolExtraContent = append(json.RawMessage(nil), tc.Extra...)
				}
			}
		}
		if !preHoverFired && preHoverCB != nil {
			partial := contentBuf.String()
			if partial == "" {
				partial = toolArgsBuf.String()
			}
			if kind, x, y, elemID, ok := extractPartialPreHover(partial); ok {
				preHoverFired = true
				cb := preHoverCB
				go func() {
					defer func() { _ = recover() }()
					cb(kind, x, y, elemID)
				}()
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("classic openai: read SSE stream: %w", err)
	}

	msg := OpenAIMessageWire{
		Role:             "assistant",
		Content:          contentBuf.String(),
		ReasoningContent: reasoningBuf.String(),
		Reasoning:        reasoningAltBuf.String(),
		ExtraContent:     msgExtraContent,
	}
	if sawToolCall {
		msg.ToolCalls = []OpenAIToolCallWire{
			{
				ID:   toolID,
				Type: toolType,
				Function: OpenAIToolCallFunctionWire{
					Name:      toolName,
					Arguments: FlexibleToolArguments(toolArgsBuf.String()),
				},
				ExtraContent: toolExtraContent,
			},
		}
	}
	env := struct {
		Choices []struct {
			FinishReason string            `json:"finish_reason,omitempty"`
			Message      OpenAIMessageWire `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage,omitempty"`
	}{
		Choices: []struct {
			FinishReason string            `json:"finish_reason,omitempty"`
			Message      OpenAIMessageWire `json:"message"`
		}{
			{FinishReason: finishReason, Message: msg},
		},
		Usage: lastUsage,
	}
	return json.Marshal(env)
}

func (p *OpenAICompatPlanner) sendChatPayload(ctx context.Context, taskID string, msgs []map[string]any, activeImg []byte, activeSentImg, omitImages, isMultiTurn, isReflect bool, wireImages int, wireImgBytes int64, keyCopy []byte, preHoverCB func(kind string, x, y float64, elemID int)) (string, json.RawMessage, PrefixCallMeta, error) {
	baseMeta := PrefixCallMeta{
		ImagesInWire:   wireImages,
		WireImageBytes: wireImgBytes,
		Target:         p.TargetKey(),
	}
	maxTok := p.maxTokens
	if isReflect && maxTok < 4096 {
		maxTok = 4096
	}
	bodyObj := map[string]any{
		"model":       p.model,
		"temperature": 0,
		"max_tokens":  maxTok,
		"response_format": map[string]string{
			"type": "json_object",
		},
		"messages": msgs,
	}
	grammarAttached := false
	if !isReflect && config.ShouldAttachLlamaCppGBNF(p.localLLM, p.endpoint) && !p.grammarUnsupported.Load() {
		bodyObj["grammar"] = config.LlamaCppActionGBNF
		grammarAttached = true
	}
	wantStream := !isReflect && p.enableStreamPreHover && preHoverCB != nil
	if wantStream {
		bodyObj["stream"] = true
	}
	if config.IsOfficialOpenAIEndpoint(p.endpoint) {
		if key := config.StableAnonymousCacheKey("plan", taskID); key != "" {
			bodyObj["prompt_cache_key"] = key
		}
	}
	serviceTierSent := false
	if p.serviceTier != "" && !isServiceTierUnsupported(p.endpoint, p.model) {
		bodyObj["service_tier"] = p.serviceTier
		serviceTierSent = true
	}
	thinkingInjected := false
	reasoningEffortInjected := false
	if isReflect {
		thinkingInjected, reasoningEffortInjected = config.ApplyLowThinkingForReflect(bodyObj, p.endpoint, p.model, p.reasoningEffort, config.LocalLLMConfig{})
	} else if p.disableThinking {
		thinkingInjected = config.ApplyDisableThinkingForModel(bodyObj, p.endpoint, p.model, config.LocalLLMConfig{})
	} else if p.reasoningEffort != "" {
		bodyObj["reasoning_effort"] = p.reasoningEffort
		reasoningEffortInjected = true
	}
	config.ApplyOpenAICompatModelParams(bodyObj, p.endpoint, p.model, maxTok, false)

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
			httpReq.Header.Set("Authorization", "Bearer "+string(keyCopy))
		}
		for k, v := range p.extraHeaders {
			httpReq.Header.Set(k, v)
		}
		if hk, hv, ok := config.OpenCodeSessionHeader(p.endpoint, "plan", taskID); ok && httpReq.Header.Get(hk) == "" {
			httpReq.Header.Set(hk, hv)
		}
		resp, err := p.client.Do(httpReq)
		if err != nil {
			return 0, 0, nil, sanitizeClassicTransportErr(classicPlannerProviderLabel(p.endpoint, config.CustomProtocolOpenAI), err)
		}
		defer func() { _ = resp.Body.Close() }()
		retryAfter := parseRetryAfterHeader(resp.Header)
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		_, payloadStream := payload["stream"]
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && payloadStream && preHoverCB != nil && strings.Contains(ct, "text/event-stream") {
			rawResp, err := readOpenAIStreamResponse(resp.Body, preHoverCB)
			if err != nil {
				return resp.StatusCode, retryAfter, nil, err
			}
			return resp.StatusCode, retryAfter, rawResp, nil
		}
		rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxClassicResponseBytes+1))
		if err != nil {
			return resp.StatusCode, retryAfter, nil, fmt.Errorf("classic openai: read body: %w", err)
		}
		if len(rawResp) > maxClassicResponseBytes {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp.StatusCode, retryAfter, nil, errors.New("classic openai: response exceeds 256 KiB cap")
			}
			rawResp = rawResp[:min(len(rawResp), maxClassicResponseBytes)]
		}
		return resp.StatusCode, retryAfter, rawResp, nil
	}

	statusCode, retryAfter, rawResp, err := sendOnce(bodyObj)
	if err != nil {
		return "", nil, baseMeta, err
	}
	providerLabel := classicPlannerProviderLabel(p.endpoint, config.CustomProtocolOpenAI)
	if statusCode == http.StatusRequestEntityTooLarge && ctx.Err() == nil {
		if isMultiTurn {
			return "", nil, baseMeta, fmt.Errorf("%w: %w", ErrPayloadTooLarge, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter})
		}
		if activeSentImg && !omitImages {
			if shrunkJPEG, ok := shrinkJPEGFor413SameDim(activeImg); ok {
				shrunkObj := clonePlannerBody(bodyObj)
				if mList, okMsgs := shrunkObj["messages"].([]map[string]any); okMsgs && replaceLastUserImageChat(mList, shrunkJPEG, false) {
					bodyObj = shrunkObj
					baseMeta.WireImageBytes += base64EncodedBytes(int64(len(shrunkJPEG)))
					statusCode, retryAfter, rawResp, err = sendOnce(shrunkObj)
					if err != nil {
						return "", nil, baseMeta, err
					}
				}
			}
		}
	}
	// Fail fast with actionable guidance when llama-server rejects image input due to missing --mmproj.
	if wireImages > 0 && config.IsLlamaCppMissingMMProjStatus(statusCode) && config.IsLlamaCppMissingMMProjError(rawResp) {
		return "", nil, baseMeta, fmt.Errorf("classic %s: %s (HTTP %d)", providerLabel, config.ErrLlamaCppMMProjMissingMsg, statusCode)
	}
	// Bounded HTTP 400/422 compatibility retry for strict reasoning gateways or text-only models.
	if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && ctx.Err() == nil {
		errLower := strings.ToLower(string(rawResp))
		retryObj := clonePlannerBody(bodyObj)
		changed := false
		imagesStripped := false

		if grammarAttached && !config.IsLlamaCppMissingMMProjError(rawResp) {
			p.grammarUnsupported.Store(true)
			delete(retryObj, "grammar")
			changed = true
		}
		if wantStream && strings.Contains(errLower, "stream") {
			if _, hasStream := retryObj["stream"]; hasStream {
				delete(retryObj, "stream")
				changed = true
			}
		}
		if wireImages > 0 && config.IsExplicitVisionUnsupportedError(rawResp) {
			if mList, ok := retryObj["messages"].([]map[string]any); ok && stripAllUserImagesChat(mList) {
				changed = true
				imagesStripped = true
			}
		}
		if thinkingInjected {
			config.StripInjectedDisableThinkingPayload(retryObj, !config.IsOpenCodeEndpoint(p.endpoint))
			changed = true
			if config.IsOpenCodeEndpoint(p.endpoint) {
				if _, hasTemp := retryObj["temperature"]; hasTemp {
					delete(retryObj, "temperature")
					changed = true
				}
				if _, hasRF := retryObj["response_format"]; hasRF {
					delete(retryObj, "response_format")
					changed = true
				}
				if !isReflect && !strings.Contains(errLower, "reasoning_effort") {
					retryObj["reasoning_effort"] = "low"
					changed = true
				}
			}
		} else if reasoningEffortInjected && strings.Contains(errLower, "reasoning") {
			if _, hasRE := retryObj["reasoning_effort"]; hasRE {
				delete(retryObj, "reasoning_effort")
				changed = true
			}
		}
		if strings.Contains(errLower, "response_format") || strings.Contains(errLower, "json_object") {
			if _, hasRF := retryObj["response_format"]; hasRF {
				delete(retryObj, "response_format")
				changed = true
			}
		}
		if strings.Contains(errLower, "temperature") {
			if _, hasTemp := retryObj["temperature"]; hasTemp {
				delete(retryObj, "temperature")
				changed = true
			}
		}
		if strings.Contains(errLower, "max_completion_tokens") {
			if maxTokVal, hasMaxTok := retryObj["max_tokens"]; hasMaxTok {
				delete(retryObj, "max_tokens")
				retryObj["max_completion_tokens"] = maxTokVal
				delete(retryObj, "temperature")
				changed = true
			}
		}
		if serviceTierSent && strings.Contains(errLower, "service_tier") {
			delete(retryObj, "service_tier")
			markServiceTierUnsupported(p.endpoint, p.model)
			changed = true
		}
		if changed {
			if !imagesStripped {
				baseMeta.WireImageBytes += wireImgBytes
			} else {
				baseMeta.ImagesInWire = 0
			}
			statusCode, retryAfter, rawResp, err = sendOnce(retryObj)
			if err != nil {
				return "", nil, baseMeta, err
			}
			if !imagesStripped && wireImages > 0 && statusCode >= 400 && ctx.Err() == nil {
				if config.IsLlamaCppMissingMMProjStatus(statusCode) && config.IsLlamaCppMissingMMProjError(rawResp) {
					return "", nil, baseMeta, fmt.Errorf("classic %s: %s (HTTP %d)", providerLabel, config.ErrLlamaCppMMProjMissingMsg, statusCode)
				}
				if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && config.IsExplicitVisionUnsupportedError(rawResp) {
					stripObj := clonePlannerBody(retryObj)
					if mList, ok := stripObj["messages"].([]map[string]any); ok && stripAllUserImagesChat(mList) {
						baseMeta.ImagesInWire = 0
						statusCode, retryAfter, rawResp, err = sendOnce(stripObj)
						if err != nil {
							return "", nil, baseMeta, err
						}
					}
				}
			}
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		return "", nil, baseMeta, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter}
	}

	var parsed struct {
		Choices []struct {
			FinishReason string            `json:"finish_reason"`
			Message      OpenAIMessageWire `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			PromptTokensDetails *struct {
				CachedTokens *int64 `json:"cached_tokens"`
				AudioTokens  int64  `json:"audio_tokens"`
			} `json:"prompt_tokens_details"`
			PromptCacheHitTokens *int64 `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return "", nil, baseMeta, fmt.Errorf("classic openai: decode envelope: %w", err)
	}
	var cachedTok, audioTok int64
	cacheKnown := false
	if parsed.Usage.PromptTokensDetails != nil {
		audioTok = parsed.Usage.PromptTokensDetails.AudioTokens
		if parsed.Usage.PromptTokensDetails.CachedTokens != nil {
			cachedTok = max(*parsed.Usage.PromptTokensDetails.CachedTokens, 0)
			cacheKnown = true
		}
	}
	if cachedTok == 0 && parsed.Usage.PromptCacheHitTokens != nil && (*parsed.Usage.PromptCacheHitTokens > 0 || !cacheKnown) {
		cachedTok = max(*parsed.Usage.PromptCacheHitTokens, 0)
		cacheKnown = true
	}
	recordUsageWithCache(
		p.costTracker,
		p.endpoint,
		providerLabel,
		p.model,
		parsed.Usage.PromptTokens,
		parsed.Usage.CompletionTokens,
		cachedTok,
		0,
		audioTok,
	)
	meta := PrefixCallMeta{
		PromptTokens:     max(parsed.Usage.PromptTokens, 0),
		CachedReadTokens: cachedTok,
		OutputTokens:     max(parsed.Usage.CompletionTokens, 0),
		CacheUsageKnown:  cacheKnown,
		ImagesInWire:     baseMeta.ImagesInWire,
		WireImageBytes:   baseMeta.WireImageBytes,
		Target:           p.TargetKey(),
	}
	if len(parsed.Choices) == 0 {
		return "", nil, meta, errors.New("classic openai: empty completion content")
	}
	msg := parsed.Choices[0].Message
	verbatimAssistantText := msg.Content
	rawPlan := strings.TrimSpace(msg.Content)
	extraContent := msg.ExtraContent
	if rawPlan == "" && len(msg.ToolCalls) > 0 {
		verbatimAssistantText = string(msg.ToolCalls[0].Function.Arguments)
		rawPlan = strings.TrimSpace(string(msg.ToolCalls[0].Function.Arguments))
		if len(msg.ToolCalls[0].ExtraContent) > 0 {
			extraContent = msg.ToolCalls[0].ExtraContent
		}
	}
	meta.RawAssistantText = verbatimAssistantText
	if rawPlan == "" {
		reasoningText := strings.TrimSpace(msg.ReasoningContent)
		if reasoningText == "" {
			reasoningText = strings.TrimSpace(msg.Reasoning)
		}
		if isReflect && reasoningText != "" && strings.EqualFold(strings.TrimSpace(parsed.Choices[0].FinishReason), "length") && ctx.Err() == nil {
			redactedReasoning := telemetry.RedactPatterns(strings.ToValidUTF8(reasoningText, ""))
			redactedReasoning = strings.Map(func(r rune) rune {
				if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
					return ' '
				}
				return r
			}, redactedReasoning)
			excerptRunes := []rune(redactedReasoning)
			if len(excerptRunes) > 1500 {
				excerptRunes = excerptRunes[len(excerptRunes)-1500:]
			}
			rescuePrompt := fmt.Sprintf("[Completed reasoning excerpt]\n%s\n\nOutput ONLY the final valid reflection JSON object with exact keys: goal_satisfied, should_continue, verified_progress, failure_diagnosis, next_action_plan.", string(excerptRunes))
			rescueMsgs := []map[string]any{
				{"role": "user", "content": rescuePrompt},
			}
			rescueMaxTok := 512
			rescueObj := map[string]any{
				"model":       p.model,
				"temperature": 0,
				"max_tokens":  rescueMaxTok,
				"response_format": map[string]string{
					"type": "json_object",
				},
				"messages": rescueMsgs,
			}
			if config.IsOpenAIMaxCompletionTokensModel(p.model) {
				rescueMaxTok = 1024
				rescueObj["max_tokens"] = rescueMaxTok
				rescueObj["reasoning_effort"] = "low"
			}
			config.ApplyDisableThinkingForModel(rescueObj, p.endpoint, p.model, config.LocalLLMConfig{})
			config.ApplyOpenAICompatModelParams(rescueObj, p.endpoint, p.model, rescueMaxTok, false)
			rStatus, _, rRaw, rErr := sendOnce(rescueObj)
			if rErr != nil && ctx.Err() != nil {
				return "", nil, meta, ctx.Err()
			}
			if (rStatus == http.StatusBadRequest || rStatus == http.StatusUnprocessableEntity) && ctx.Err() == nil {
				rescueRetry := clonePlannerBody(rescueObj)
				delete(rescueRetry, "response_format")
				delete(rescueRetry, "temperature")
				config.StripInjectedDisableThinkingPayload(rescueRetry, true)
				rStatus, _, rRaw, rErr = sendOnce(rescueRetry)
				if rErr != nil && ctx.Err() != nil {
					return "", nil, meta, ctx.Err()
				}
			}
			if rErr == nil && rStatus >= 200 && rStatus < 300 {
				var rParsed struct {
					Choices []struct {
						Message OpenAIMessageWire `json:"message"`
					} `json:"choices"`
					Usage struct {
						PromptTokens        int64 `json:"prompt_tokens"`
						CompletionTokens    int64 `json:"completion_tokens"`
						PromptTokensDetails *struct {
							CachedTokens *int64 `json:"cached_tokens"`
						} `json:"prompt_tokens_details"`
						PromptCacheHitTokens *int64 `json:"prompt_cache_hit_tokens"`
					} `json:"usage"`
				}
				if json.Unmarshal(rRaw, &rParsed) == nil {
					var rCached int64
					if rParsed.Usage.PromptTokensDetails != nil && rParsed.Usage.PromptTokensDetails.CachedTokens != nil {
						rCached = max(*rParsed.Usage.PromptTokensDetails.CachedTokens, 0)
					} else if rParsed.Usage.PromptCacheHitTokens != nil {
						rCached = max(*rParsed.Usage.PromptCacheHitTokens, 0)
					}
					recordUsageWithCache(
						p.costTracker,
						p.endpoint,
						providerLabel,
						p.model,
						rParsed.Usage.PromptTokens,
						rParsed.Usage.CompletionTokens,
						rCached,
						0,
						0,
					)
					meta.PromptTokens += max(rParsed.Usage.PromptTokens, 0)
					meta.OutputTokens += max(rParsed.Usage.CompletionTokens, 0)
					meta.CachedReadTokens += rCached
					if len(rParsed.Choices) > 0 {
						rescued := strings.TrimSpace(rParsed.Choices[0].Message.Content)
						if rescued != "" {
							meta.RawAssistantText = rescued
							return rescued, extraContent, meta, nil
						}
					}
				}
			}
		}
		if strings.EqualFold(strings.TrimSpace(parsed.Choices[0].FinishReason), "length") {
			return "", nil, meta, errors.New("classic openai: completion truncated by max_tokens during reasoning (finish_reason=length)")
		}
		return "", nil, meta, errors.New("classic openai: empty completion content")
	}
	return rawPlan, extraContent, meta, nil
}

// OpenAIResponsesPlanner implements Planner over OpenAI's /v1/responses API with mandatory
// "store": false, typed input_text/input_image items, strict refusal/incomplete/failed handling,
// and in-memory key zeroing on Close (v0.5.1 Batch 3.3).
type OpenAIResponsesPlanner struct {
	mu               sync.Mutex
	closed           bool
	endpoint         string
	model            string
	apiKey           []byte
	extraHeaders     map[string]string
	sendImage        bool
	maxTokens        int
	disableThinking  bool
	reasoningEffort  string
	userInstructions string
	serviceTier      string
	costTracker      *telemetry.CostTracker
	client           *http.Client
}

// NewOpenAIResponsesPlanner validates endpoint TLS/loopback rules and initializes an OpenAI Responses planner.
func NewOpenAIResponsesPlanner(cfg OpenAICompatConfig) (*OpenAIResponsesPlanner, error) {
	ep, err := decision.ValidateDecisionEndpointWithPolicy(strings.TrimSpace(cfg.Endpoint), cfg.AllowLANPlaintextHTTP)
	if err != nil {
		return nil, fmt.Errorf("classic openai_responses: %w", err)
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("classic openai_responses: model is required")
	}
	cli := cloneNoRedirectClient(cfg.HTTPClient, cfg.Timeout)
	hdrs := make(map[string]string, len(cfg.ExtraHeaders))
	for k, v := range cfg.ExtraHeaders {
		if strings.EqualFold(strings.TrimSpace(k), "Authorization") || strings.EqualFold(strings.TrimSpace(k), "Content-Type") {
			continue
		}
		hdrs[k] = v
	}
	var keyBuf []byte
	if len(cfg.APIKeyBytes) > 0 {
		keyBuf = bytes.Clone(bytes.TrimSpace(cfg.APIKeyBytes))
	} else if s := strings.TrimSpace(cfg.APIKey); s != "" {
		keyBuf = []byte(s)
	}
	maxTok := cfg.MaxTokens
	if maxTok <= 0 {
		maxTok = defaultClassicMaxTokens
	}
	disableThinking := true
	if cfg.DisableThinking != nil {
		disableThinking = *cfg.DisableThinking
	}
	return &OpenAIResponsesPlanner{
		endpoint:         ep,
		model:            model,
		apiKey:           keyBuf,
		extraHeaders:     hdrs,
		sendImage:        cfg.SendImage,
		maxTokens:        maxTok,
		disableThinking:  disableThinking,
		reasoningEffort:  strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort)),
		userInstructions: config.FormatUserInstructionsPromptSection(cfg.UserInstructions),
		serviceTier:      normalizeServiceTier(cfg.ServiceTier),
		costTracker:      cfg.CostTracker,
		client:           cli,
	}, nil
}

// Close zeroes in-memory API key bytes and marks the planner closed.
func (p *OpenAIResponsesPlanner) Close() {
	p.mu.Lock()
	clear(p.apiKey)
	p.apiKey = nil
	p.closed = true
	p.mu.Unlock()
}

func (p *OpenAIResponsesPlanner) Name() string { return "openai_responses:" + p.model }

// TargetKey returns the normalized (Protocol, Endpoint, Model) key used to gate raw replay.
func (p *OpenAIResponsesPlanner) TargetKey() PlannerTargetKey {
	return normalizePlannerTargetKey(PlannerTargetKey{
		Protocol: string(config.CustomProtocolOpenAIResponses),
		Endpoint: p.endpoint,
		Model:    p.model,
	})
}

func (p *OpenAIResponsesPlanner) Plan(ctx context.Context, req PlanRequest) (PlanDecision, error) {
	dec, _, err := p.execResponses(ctx, req, classicSystemPrompt+p.userInstructions, nil, false, req.OmitScreenshot)
	return dec, err
}

// PlanWithPrefix executes a read-only shared-prefix FAST_ACT request against OpenAI /v1/responses.
// Per GPT-6.2+ prompt caching rules, multi-turn mode places the immutable system prompt in
// input[0] with role "developer" and omits top-level "instructions".
func (p *OpenAIResponsesPlanner) PlanWithPrefix(ctx context.Context, req PrefixPlanRequest) (PlanDecision, PrefixCallMeta, error) {
	sysPrompt := req.SystemPrompt
	if sysPrompt == "" {
		sysPrompt = ImmutablePrefixSystemPrompt(p.userInstructions)
	}
	return p.execResponses(ctx, req.PlanRequest, sysPrompt, req.PrefixTurns, true, req.OmitScreenshot)
}

// ReflectWithPrefix executes a read-only same-prefix LOW_THINK_REFLECT request against OpenAI /v1/responses.
func (p *OpenAIResponsesPlanner) ReflectWithPrefix(ctx context.Context, req PrefixReflectRequest) (ReflectDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ReflectDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic openai_responses: planner closed")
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
	items, wireImages, wireImgBytes := p.buildResponsesInput(sysPrompt, req.PrefixTurns, reflectUserText, nil, imgBytes, true, req.OmitScreenshot)
	txt, refused, meta, err := p.sendResponsesPayload(reflectCtx, req.TaskID, sysPrompt, items, imgBytes, p.sendImage && !req.OmitScreenshot && len(imgBytes) > 0, true, true, wireImages, wireImgBytes, keyCopy)
	if err != nil {
		return ReflectDecision{}, meta, wrapReflectTimeoutErr(ctx, reflectCtx, err)
	}
	if refused {
		return ReflectDecision{}, meta, errors.New("classic openai_responses reflect: request refused")
	}
	dec, err := ParseReflectJSON(txt)
	if err != nil {
		return ReflectDecision{}, meta, fmt.Errorf("classic openai_responses reflect: %w", err)
	}
	return dec, meta, nil
}

func (p *OpenAIResponsesPlanner) buildResponsesInput(sysPrompt string, history []PrefixTurn, userText string, extraImg, activeImg []byte, isMultiTurn, omitImages bool) ([]map[string]any, int, int64) {
	myKey := p.TargetKey()
	allowImg := p.sendImage && !omitImages
	items := make([]map[string]any, 0, len(history)+2)
	if isMultiTurn {
		items = append(items, map[string]any{
			"type": "message",
			"role": "developer",
			"content": []map[string]any{
				{"type": "input_text", "text": sysPrompt},
			},
		})
	}
	wireImages := 0
	var wireImgBytes int64
	for _, turn := range history {
		switch turn.Role {
		case PrefixRoleUser:
			parts := []map[string]any{{"type": "input_text", "text": turn.Text}}
			if allowImg && !turn.SensitiveBlocked {
				if len(turn.ExtraImageJPEG) > 0 {
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ExtraImageJPEG)))
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(turn.ExtraImageJPEG),
					})
				}
				if len(turn.ImageJPEG) > 0 {
					wireImages++
					wireImgBytes += base64EncodedBytes(int64(len(turn.ImageJPEG)))
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(turn.ImageJPEG),
					})
				}
			}
			items = appendResponsesUserMessage(items, parts)
		case PrefixRoleAssistant:
			txt := sanitizePlannerText(turn.Text)
			if turn.Protocol != nil && turn.Protocol.Target.Equal(myKey) && turn.Protocol.RawAssistantText != "" {
				txt = turn.Protocol.RawAssistantText
			}
			if txt != "" {
				items = append(items, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": txt},
					},
				})
			}
		}
	}
	curParts := []map[string]any{{"type": "input_text", "text": userText}}
	if allowImg && len(activeImg) > 0 {
		if len(extraImg) > 0 {
			wireImages++
			wireImgBytes += base64EncodedBytes(int64(len(extraImg)))
			curParts = append(curParts, map[string]any{
				"type":      "input_image",
				"image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(extraImg),
			})
		}
		wireImages++
		wireImgBytes += base64EncodedBytes(int64(len(activeImg)))
		curParts = append(curParts, map[string]any{
			"type":      "input_image",
			"image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(activeImg),
		})
	}
	items = appendResponsesUserMessage(items, curParts)
	return items, wireImages, wireImgBytes
}

func (p *OpenAIResponsesPlanner) execResponses(ctx context.Context, req PlanRequest, sysPrompt string, history []PrefixTurn, isMultiTurn, omitImages bool) (PlanDecision, PrefixCallMeta, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return PlanDecision{}, PrefixCallMeta{Target: p.TargetKey()}, errors.New("classic openai_responses: planner closed")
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
	items, wireImages, wireImgBytes := p.buildResponsesInput(sysPrompt, history, userText, extraImg, imgBytes, isMultiTurn, omitImages)
	activeSentImg := p.sendImage && !omitImages && len(imgBytes) > 0
	txt, refused, meta, err := p.sendResponsesPayload(ctx, req.TaskID, sysPrompt, items, imgBytes, activeSentImg, isMultiTurn, false, wireImages, wireImgBytes, keyCopy)
	if err != nil {
		return PlanDecision{}, meta, err
	}
	if refused {
		return PlanDecision{Refused: true, Summary: "planner refused request"}, meta, nil
	}
	dec, err := ParsePlanJSON(txt)
	if err != nil {
		return PlanDecision{}, meta, fmt.Errorf("classic openai_responses: %w", err)
	}
	return dec, meta, nil
}

func (p *OpenAIResponsesPlanner) sendResponsesPayload(ctx context.Context, taskID, sysPrompt string, items []map[string]any, activeImg []byte, activeSentImg, isMultiTurn, isReflect bool, wireImages int, wireImgBytes int64, keyCopy []byte) (string, bool, PrefixCallMeta, error) {
	baseMeta := PrefixCallMeta{
		ImagesInWire:   wireImages,
		WireImageBytes: wireImgBytes,
		Target:         p.TargetKey(),
	}
	maxOutTok := p.maxTokens
	if isReflect && maxOutTok < 4096 {
		maxOutTok = 4096
	}
	bodyObj := map[string]any{
		"model":             p.model,
		"store":             false,
		"temperature":       0,
		"max_output_tokens": maxOutTok,
		"text": map[string]any{
			"format": map[string]string{"type": "json_object"},
		},
		"input": items,
	}
	if !isMultiTurn {
		bodyObj["instructions"] = sysPrompt
	}
	if config.IsOfficialOpenAIEndpoint(p.endpoint) {
		if key := config.StableAnonymousCacheKey("plan", taskID); key != "" {
			bodyObj["prompt_cache_key"] = key
		}
	}
	// Pass maxTokens=0 so max_output_tokens is preserved while temperature is stripped for o*/gpt-5*/gpt-6*.
	config.ApplyOpenAICompatModelParams(bodyObj, p.endpoint, p.model, 0, false)
	reasoningInjected := false
	if isReflect && (config.IsOpenAIMaxCompletionTokensModel(p.model) || (p.reasoningEffort != "" && !strings.EqualFold(strings.TrimSpace(p.reasoningEffort), "none"))) {
		effort := strings.ToLower(strings.TrimSpace(p.reasoningEffort))
		if effort != "medium" && effort != "high" {
			effort = "low"
		}
		bodyObj["reasoning"] = map[string]any{"effort": effort}
		reasoningInjected = true
	} else if !p.disableThinking && p.reasoningEffort != "" {
		bodyObj["reasoning"] = map[string]any{"effort": p.reasoningEffort}
		reasoningInjected = true
	}
	serviceTierSent := false
	if p.serviceTier != "" && !isServiceTierUnsupported(p.endpoint, p.model) {
		bodyObj["service_tier"] = p.serviceTier
		serviceTierSent = true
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
			httpReq.Header.Set("Authorization", "Bearer "+string(keyCopy))
		}
		for k, v := range p.extraHeaders {
			httpReq.Header.Set(k, v)
		}
		if hk, hv, ok := config.OpenCodeSessionHeader(p.endpoint, "plan", taskID); ok && httpReq.Header.Get(hk) == "" {
			httpReq.Header.Set(hk, hv)
		}
		resp, err := p.client.Do(httpReq)
		if err != nil {
			return 0, 0, nil, sanitizeClassicTransportErr(classicPlannerProviderLabel(p.endpoint, config.CustomProtocolOpenAIResponses), err)
		}
		defer func() { _ = resp.Body.Close() }()
		retryAfter := parseRetryAfterHeader(resp.Header)
		rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxClassicResponseBytes+1))
		if err != nil {
			return resp.StatusCode, retryAfter, nil, fmt.Errorf("classic openai_responses: read body: %w", err)
		}
		if len(rawResp) > maxClassicResponseBytes {
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return resp.StatusCode, retryAfter, nil, errors.New("classic openai_responses: response exceeds 256 KiB cap")
			}
			rawResp = rawResp[:min(len(rawResp), maxClassicResponseBytes)]
		}
		return resp.StatusCode, retryAfter, rawResp, nil
	}

	statusCode, retryAfter, rawResp, err := sendOnce(bodyObj)
	if err != nil {
		return "", false, baseMeta, err
	}
	providerLabel := classicPlannerProviderLabel(p.endpoint, config.CustomProtocolOpenAIResponses)
	if statusCode == http.StatusRequestEntityTooLarge && ctx.Err() == nil {
		if isMultiTurn {
			return "", false, baseMeta, fmt.Errorf("%w: %w", ErrPayloadTooLarge, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter})
		}
		if activeSentImg {
			if shrunkJPEG, ok := shrinkJPEGFor413SameDim(activeImg); ok {
				shrunkObj := clonePlannerBody(bodyObj)
				if inList, okIn := shrunkObj["input"].([]map[string]any); okIn && replaceLastUserImageResponses(inList, shrunkJPEG, false) {
					bodyObj = shrunkObj
					baseMeta.WireImageBytes += base64EncodedBytes(int64(len(shrunkJPEG)))
					statusCode, retryAfter, rawResp, err = sendOnce(shrunkObj)
					if err != nil {
						return "", false, baseMeta, err
					}
				}
			}
		}
	}
	if wireImages > 0 && config.IsLlamaCppMissingMMProjStatus(statusCode) && config.IsLlamaCppMissingMMProjError(rawResp) {
		return "", false, baseMeta, fmt.Errorf("classic %s: %s (HTTP %d)", providerLabel, config.ErrLlamaCppMMProjMissingMsg, statusCode)
	}
	if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && ctx.Err() == nil {
		errLower := strings.ToLower(string(rawResp))
		retryObj := clonePlannerBody(bodyObj)
		changed := false
		imagesStripped := false
		if wireImages > 0 && config.IsExplicitVisionUnsupportedError(rawResp) {
			if inList, ok := retryObj["input"].([]map[string]any); ok && stripAllUserImagesResponses(inList) {
				changed = true
				imagesStripped = true
			}
		}
		if serviceTierSent && strings.Contains(errLower, "service_tier") {
			markServiceTierUnsupported(p.endpoint, p.model)
			delete(retryObj, "service_tier")
			changed = true
		}
		if reasoningInjected && strings.Contains(errLower, "reasoning") {
			delete(retryObj, "reasoning")
			changed = true
		}
		if changed {
			if !imagesStripped {
				baseMeta.WireImageBytes += wireImgBytes
			} else {
				baseMeta.ImagesInWire = 0
			}
			statusCode, retryAfter, rawResp, err = sendOnce(retryObj)
			if err != nil {
				return "", false, baseMeta, err
			}
			if !imagesStripped && wireImages > 0 && statusCode >= 400 && ctx.Err() == nil {
				if config.IsLlamaCppMissingMMProjStatus(statusCode) && config.IsLlamaCppMissingMMProjError(rawResp) {
					return "", false, baseMeta, fmt.Errorf("classic %s: %s (HTTP %d)", providerLabel, config.ErrLlamaCppMMProjMissingMsg, statusCode)
				}
				if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && config.IsExplicitVisionUnsupportedError(rawResp) {
					stripObj := clonePlannerBody(retryObj)
					if inList, ok := stripObj["input"].([]map[string]any); ok && stripAllUserImagesResponses(inList) {
						baseMeta.ImagesInWire = 0
						statusCode, retryAfter, rawResp, err = sendOnce(stripObj)
						if err != nil {
							return "", false, baseMeta, err
						}
					}
				}
			}
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		return "", false, baseMeta, &PlannerHTTPError{Provider: providerLabel, StatusCode: statusCode, RetryAfter: retryAfter}
	}

	var parsed struct {
		Status string `json:"status"`
		Error  *struct {
			Code string `json:"code"`
		} `json:"error"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens *int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return "", false, baseMeta, fmt.Errorf("classic openai_responses: decode envelope: %w", err)
	}
	var cachedTok int64
	cacheKnown := false
	if parsed.Usage.InputTokensDetails != nil && parsed.Usage.InputTokensDetails.CachedTokens != nil {
		cachedTok = max(*parsed.Usage.InputTokensDetails.CachedTokens, 0)
		cacheKnown = true
	}
	recordUsageWithCache(
		p.costTracker,
		p.endpoint,
		"openai",
		p.model,
		parsed.Usage.InputTokens,
		parsed.Usage.OutputTokens,
		cachedTok,
		0,
		0,
	)
	meta := PrefixCallMeta{
		PromptTokens:     max(parsed.Usage.InputTokens, 0),
		CachedReadTokens: cachedTok,
		OutputTokens:     max(parsed.Usage.OutputTokens, 0),
		CacheUsageKnown:  cacheKnown,
		ImagesInWire:     baseMeta.ImagesInWire,
		WireImageBytes:   baseMeta.WireImageBytes,
		Target:           p.TargetKey(),
	}
	if parsed.Error != nil {
		return "", false, meta, errors.New("classic openai_responses: upstream returned error object")
	}
	switch strings.ToLower(strings.TrimSpace(parsed.Status)) {
	case "", "completed":
	case "incomplete", "failed", "cancelled":
		return "", false, meta, fmt.Errorf("classic openai_responses: terminal status %s", parsed.Status)
	default:
		return "", false, meta, fmt.Errorf("classic openai_responses: unexpected status %q", parsed.Status)
	}

	var content strings.Builder
	for _, item := range parsed.Output {
		for _, part := range item.Content {
			switch part.Type {
			case "refusal":
				return "", true, meta, nil
			case "output_text":
				content.WriteString(part.Text)
			}
		}
	}
	rawText := content.String()
	meta.RawAssistantText = rawText
	txt := strings.TrimSpace(rawText)
	if txt == "" {
		return "", false, meta, errors.New("classic openai_responses: empty output_text")
	}
	return txt, false, meta, nil
}
