package ui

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

	"github.com/web-casa/divemakeup/internal/config"
)

const (
	readOnlyVisionQAMaxResponseBytes = 512 * 1024
	readOnlyVisionQAMaxTokens        = 320
	readOnlyVisionQATemperature      = 0.1
	readOnlyQwenVisionModel          = "qwen3-vl-plus"
	readOnlyQwenBaseURLCN            = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	readOnlyQwenBaseURLIntl          = "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
)

// resolveReadOnlyQATarget resolves the multimodal endpoint and credential used for read-only
// screen QA and Tier-2 speculative prefill. It delegates first to resolveVisionProbeTarget and
// adds built-in Alibaba Cloud Bailian/DashScope (ProviderQwen) support without inventing
// unverified endpoints or crossing the Doubao Voice / Volcengine Ark key boundary.
func resolveReadOnlyQATarget(cfg config.Config, secrets config.SecretReader) (visionProbeTarget, bool) {
	if target, ok := resolveVisionProbeTarget(cfg, secrets); ok {
		return target, true
	}
	if cfg.Provider.Active == config.ProviderQwen {
		var baseURL string
		switch cfg.Provider.QwenRegion {
		case "", config.QwenRegionCN:
			baseURL = readOnlyQwenBaseURLCN
		case config.QwenRegionIntl:
			baseURL = readOnlyQwenBaseURLIntl
		default:
			return visionProbeTarget{}, false
		}
		if secrets == nil {
			return visionProbeTarget{}, false
		}
		k, err := secrets.Get(config.SecretKeyQwenAPIKey)
		if err != nil || len(bytes.TrimSpace(k)) == 0 {
			config.ZeroBytes(k)
			return visionProbeTarget{}, false
		}
		return visionProbeTarget{
			protocol: config.CustomProtocolOpenAI,
			baseURL:  baseURL,
			model:    readOnlyQwenVisionModel,
			apiKey:   k,
		}, true
	}
	// ProviderDoubao uses SecretKeyDoubaoAPIKey exclusively for Voice Realtime
	// (openspeech.bytedance.com); Volcengine Ark vision requires an explicit Planner
	// configuration using SecretKeyVolcArkAPIKey, already handled by resolveVisionProbeTarget.
	return visionProbeTarget{}, false
}

func hasReadOnlyQAScreenConsent(_ config.Config, _ visionProbeTarget) bool {
	// Zero-nag v0.11.0 (ADR-0007): configuring a provider, key, endpoint, or CLI bridge
	// constitutes user consent to send prompts/captures to that target.
	return true
}

func hasReadOnlyQAScreenConsentForConfig(_ config.Config, _ config.SecretReader) bool {
	return true
}

func readOnlyQASystemInstruction(lang Language) string {
	switch NormalizeLanguage(string(lang)) {
	case LangZH:
		return "你是只读屏幕问答助手。请根据截图用简体中文简洁回答用户的问题（1-3句话）。严禁提议、规划或执行任何系统操作、点击或修改。"
	case LangZHTW:
		return "你是唯讀螢幕問答助手。請根據截圖用繁體中文簡潔回答使用者的問題（1-3句話）。嚴禁提議、規劃或執行任何系統操作、點擊或修改。"
	case LangJA:
		return "あなたは読み取り専用の画面QAアシスタントです。スクリーンショットに基づき、ユーザーの質問に日本語で1〜3文で簡潔に答えてください。操作の提案・計画・実行は絶対に行わないでください。"
	case LangDE:
		return "Du bist ein schreibgeschützter Bildschirm-QA-Assistent. Beantworte die Frage des Nutzers zum Screenshot prägnant in 1–3 Sätzen auf Deutsch. Schlage niemals Aktionen oder Eingriffe vor."
	case LangKO:
		return "당신은 읽기 전용 화면 QA 도우미입니다. 스크린샷을 바탕으로 사용자 질문에 한국어 1~3문장으로 간결하게 답하세요. 어떤 시스템 조작이나 실행도 제안하거나 수행하지 마세요."
	case LangES:
		return "Eres un asistente de preguntas y respuestas de pantalla de solo lectura. Responde de forma concisa en 1–3 frases en español según la captura. Nunca propongas ni ejecutes acciones del sistema."
	case LangFR:
		return "Vous êtes un assistant Q&R d'écran en lecture seule. Répondez de façon concise en 1 à 3 phrases en français d'après la capture. Ne proposez ni n'exécutez jamais d'action système."
	default:
		return "You are a read-only screen Q&A assistant. Answer the user's observational question about the attached screenshot concisely in 1-3 sentences in English. Never propose, plan, or execute OS actions."
	}
}

// RunReadOnlyScreenVisionQA sends a single privacy-screened screenshot and observational question
// to the configured multimodal model endpoint across all 4 supported HTTP protocols.
// Unconfigured targets return errAINotConnected, and diagnostics never leak API keys, URLs, or response bodies.
func RunReadOnlyScreenVisionQA(
	ctx context.Context,
	cfg config.Config,
	secrets config.SecretReader,
	frameJPEG []byte,
	question string,
	lang Language,
	httpClient *http.Client,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(frameJPEG) == 0 {
		return "", errors.New("readonly_qa: empty frame")
	}
	trimmedQ := strings.TrimSpace(question)
	if trimmedQ == "" {
		return "", errors.New("readonly_qa: empty question")
	}

	target, ok := resolveReadOnlyQATarget(cfg, secrets)
	if !ok {
		return "", errAINotConnected
	}
	defer config.ZeroBytes(target.apiKey)

	cleanBase, err := config.VerifyCustomHTTPEndpointWithPolicy(target.baseURL, cfg.Privacy.AllowLANPlaintextHTTP)
	if err != nil {
		return "", errors.New("readonly_qa: endpoint rejected by policy")
	}
	cleanBase = strings.TrimRight(cleanBase, "/")

	sysPrompt := readOnlyQASystemInstruction(lang)
	b64 := base64.StdEncoding.EncodeToString(frameJPEG)

	var (
		endpoint         string
		bodyObj          map[string]any
		thinkingInjected bool
	)
	switch {
	case target.isGemini:
		endpoint = fmt.Sprintf("%s/models/%s:generateContent", cleanBase, target.model)
		bodyObj = map[string]any{
			"systemInstruction": map[string]any{
				"parts": []map[string]any{{"text": sysPrompt}},
			},
			"contents": []map[string]any{
				{
					"role": "user",
					"parts": []map[string]any{
						{"text": trimmedQ},
						{"inline_data": map[string]string{"mime_type": "image/jpeg", "data": b64}},
					},
				},
			},
			"generationConfig": map[string]any{
				"maxOutputTokens": readOnlyVisionQAMaxTokens,
				"temperature":     readOnlyVisionQATemperature,
			},
		}
	case target.protocol == config.CustomProtocolAnthropic:
		if strings.HasSuffix(cleanBase, "/messages") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/messages"
		}
		bodyObj = map[string]any{
			"model":       target.model,
			"max_tokens":  readOnlyVisionQAMaxTokens,
			"temperature": readOnlyVisionQATemperature,
			"system":      sysPrompt,
			"messages": []map[string]any{
				{
					"role": "user",
					"content": []map[string]any{
						{"type": "text", "text": trimmedQ},
						{"type": "image", "source": map[string]string{"type": "base64", "media_type": "image/jpeg", "data": b64}},
					},
				},
			},
		}
	case target.protocol == config.CustomProtocolOpenAIResponses:
		if strings.HasSuffix(cleanBase, "/responses") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/responses"
		}
		bodyObj = map[string]any{
			"model":             target.model,
			"instructions":      sysPrompt,
			"max_output_tokens": readOnlyVisionQAMaxTokens,
			"temperature":       readOnlyVisionQATemperature,
			"input": []map[string]any{
				{
					"role": "user",
					"content": []map[string]any{
						{"type": "input_text", "text": trimmedQ},
						{"type": "input_image", "image_url": "data:image/jpeg;base64," + b64},
					},
				},
			},
		}
	default:
		if strings.HasSuffix(cleanBase, "/chat/completions") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/chat/completions"
		}
		bodyObj = map[string]any{
			"model":       target.model,
			"max_tokens":  readOnlyVisionQAMaxTokens,
			"temperature": readOnlyVisionQATemperature,
			"messages": []map[string]any{
				{"role": "system", "content": sysPrompt},
				{
					"role": "user",
					"content": []map[string]any{
						{"type": "text", "text": trimmedQ},
						{"type": "image_url", "image_url": map[string]string{"url": "data:image/jpeg;base64," + b64}},
					},
				},
			},
		}
		thinkingInjected = config.ApplyDisableThinkingForModel(bodyObj, endpoint, target.model, cfg.LocalLLM)
	}

	cli := httpClient
	if cli == nil {
		cli = newVisionProbeHTTPClient()
	}
	send := func(obj map[string]any) (int, []byte, error) {
		payload, mErr := json.Marshal(obj)
		if mErr != nil {
			return 0, nil, errors.New("readonly_qa: request encode failed")
		}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if rErr != nil {
			return 0, nil, errors.New("readonly_qa: request build failed")
		}
		req.Header.Set("Content-Type", "application/json")
		if trimmedKey := bytes.TrimSpace(target.apiKey); len(trimmedKey) > 0 {
			switch {
			case target.isGemini:
				req.Header.Set("x-goog-api-key", string(trimmedKey))
			case target.protocol == config.CustomProtocolAnthropic:
				req.Header.Set("x-api-key", string(trimmedKey))
				req.Header.Set("anthropic-version", "2023-06-01")
			default:
				req.Header.Set("Authorization", "Bearer "+string(trimmedKey))
			}
		}
		resp, dErr := cli.Do(req)
		if dErr != nil {
			if ctx.Err() != nil {
				return 0, nil, ctx.Err()
			}
			return 0, nil, errors.New("readonly_qa: request failed")
		}
		defer resp.Body.Close()
		raw, ioErr := io.ReadAll(io.LimitReader(resp.Body, readOnlyVisionQAMaxResponseBytes+1))
		if ioErr != nil || len(raw) > readOnlyVisionQAMaxResponseBytes {
			return resp.StatusCode, nil, errors.New("readonly_qa: response read failed")
		}
		return resp.StatusCode, raw, nil
	}

	statusCode, raw, err := send(bodyObj)
	if err != nil {
		return "", err
	}
	if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) &&
		thinkingInjected && !config.IsExplicitVisionUnsupportedError(raw) && ctx.Err() == nil {
		config.StripInjectedDisableThinkingPayload(bodyObj, !config.IsOpenCodeEndpoint(endpoint))
		statusCode, raw, err = send(bodyObj)
		if err != nil {
			return "", err
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		return "", fmt.Errorf("readonly_qa: unexpected status %d", statusCode)
	}

	replyText := config.StripThinkBlocksOutsideQuotes(extractVisionProbeReplyText(raw))
	replyText = strings.TrimSpace(replyText)
	if replyText == "" {
		return "", errors.New("readonly_qa: empty reply")
	}
	return replyText, nil
}

// RunReadOnlyTextCompletion sends a text-only completion request (e.g., voice dictation polish
// or Copilot Notes summarization) through the configured read-only HTTP AI target using the
// same endpoint policy, zero-key-leak cleanup, and thinking-block stripping as vision QA.
func RunReadOnlyTextCompletion(
	ctx context.Context,
	cfg config.Config,
	secrets config.SecretReader,
	sysPrompt, userPrompt string,
	maxTokens int,
	httpClient *http.Client,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmedUser := strings.TrimSpace(userPrompt)
	if trimmedUser == "" {
		return "", errors.New("readonly_text: empty prompt")
	}
	if maxTokens <= 0 || maxTokens > 2048 {
		maxTokens = 512
	}
	target, ok := resolveReadOnlyQATarget(cfg, secrets)
	if !ok {
		return "", errAINotConnected
	}
	defer config.ZeroBytes(target.apiKey)

	cleanBase, err := config.VerifyCustomHTTPEndpointWithPolicy(target.baseURL, cfg.Privacy.AllowLANPlaintextHTTP)
	if err != nil {
		return "", errors.New("readonly_text: endpoint rejected by policy")
	}
	cleanBase = strings.TrimRight(cleanBase, "/")
	trimmedSys := strings.TrimSpace(sysPrompt)

	var (
		endpoint         string
		bodyObj          map[string]any
		thinkingInjected bool
	)
	switch {
	case target.isGemini:
		endpoint = fmt.Sprintf("%s/models/%s:generateContent", cleanBase, target.model)
		bodyObj = map[string]any{
			"contents": []map[string]any{
				{
					"role":  "user",
					"parts": []map[string]any{{"text": trimmedUser}},
				},
			},
			"generationConfig": map[string]any{
				"maxOutputTokens": maxTokens,
				"temperature":     0.2,
			},
		}
		if trimmedSys != "" {
			bodyObj["systemInstruction"] = map[string]any{
				"parts": []map[string]any{{"text": trimmedSys}},
			}
		}
	case target.protocol == config.CustomProtocolAnthropic:
		if strings.HasSuffix(cleanBase, "/messages") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/messages"
		}
		bodyObj = map[string]any{
			"model":       target.model,
			"max_tokens":  maxTokens,
			"temperature": 0.2,
			"messages": []map[string]any{
				{"role": "user", "content": trimmedUser},
			},
		}
		if trimmedSys != "" {
			bodyObj["system"] = trimmedSys
		}
	case target.protocol == config.CustomProtocolOpenAIResponses:
		if strings.HasSuffix(cleanBase, "/responses") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/responses"
		}
		bodyObj = map[string]any{
			"model":             target.model,
			"max_output_tokens": maxTokens,
			"temperature":       0.2,
			"input": []map[string]any{
				{
					"role":    "user",
					"content": []map[string]any{{"type": "input_text", "text": trimmedUser}},
				},
			},
		}
		if trimmedSys != "" {
			bodyObj["instructions"] = trimmedSys
		}
	default:
		if strings.HasSuffix(cleanBase, "/chat/completions") {
			endpoint = cleanBase
		} else {
			endpoint = cleanBase + "/chat/completions"
		}
		msgs := make([]map[string]any, 0, 2)
		if trimmedSys != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": trimmedSys})
		}
		msgs = append(msgs, map[string]any{"role": "user", "content": trimmedUser})
		bodyObj = map[string]any{
			"model":       target.model,
			"max_tokens":  maxTokens,
			"temperature": 0.2,
			"messages":    msgs,
		}
		thinkingInjected = config.ApplyDisableThinkingForModel(bodyObj, endpoint, target.model, cfg.LocalLLM)
	}

	cli := httpClient
	if cli == nil {
		cli = newVisionProbeHTTPClient()
	}
	send := func(obj map[string]any) (int, []byte, error) {
		payload, mErr := json.Marshal(obj)
		if mErr != nil {
			return 0, nil, errors.New("readonly_text: request encode failed")
		}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if rErr != nil {
			return 0, nil, errors.New("readonly_text: request build failed")
		}
		req.Header.Set("Content-Type", "application/json")
		if trimmedKey := bytes.TrimSpace(target.apiKey); len(trimmedKey) > 0 {
			switch {
			case target.isGemini:
				req.Header.Set("x-goog-api-key", string(trimmedKey))
			case target.protocol == config.CustomProtocolAnthropic:
				req.Header.Set("x-api-key", string(trimmedKey))
				req.Header.Set("anthropic-version", "2023-06-01")
			default:
				req.Header.Set("Authorization", "Bearer "+string(trimmedKey))
			}
		}
		resp, dErr := cli.Do(req)
		if dErr != nil {
			if ctx.Err() != nil {
				return 0, nil, ctx.Err()
			}
			return 0, nil, errors.New("readonly_text: request failed")
		}
		defer resp.Body.Close()
		raw, ioErr := io.ReadAll(io.LimitReader(resp.Body, readOnlyVisionQAMaxResponseBytes+1))
		if ioErr != nil || len(raw) > readOnlyVisionQAMaxResponseBytes {
			return resp.StatusCode, nil, errors.New("readonly_text: response read failed")
		}
		return resp.StatusCode, raw, nil
	}

	statusCode, raw, err := send(bodyObj)
	if err != nil {
		return "", err
	}
	if (statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) &&
		thinkingInjected && ctx.Err() == nil {
		config.StripInjectedDisableThinkingPayload(bodyObj, !config.IsOpenCodeEndpoint(endpoint))
		statusCode, raw, err = send(bodyObj)
		if err != nil {
			return "", err
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		return "", fmt.Errorf("readonly_text: unexpected status %d", statusCode)
	}

	replyText := config.StripThinkBlocksOutsideQuotes(extractVisionProbeReplyText(raw))
	replyText = strings.TrimSpace(replyText)
	if replyText == "" {
		return "", errors.New("readonly_text: empty reply")
	}
	return replyText, nil
}
