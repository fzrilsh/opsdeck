package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultGoogleBaseURL = "https://generativelanguage.googleapis.com"
	defaultGroqBaseURL   = "https://api.groq.com/openai"
)

type ToolSpec struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	ParametersSchema     json.RawMessage `json:"parametersSchema"`
	RequiresConfirmation bool            `json:"requiresConfirmation"`
	Source               string          `json:"source"`
	DeviceID             string          `json:"deviceId,omitempty"`
}

type PromptAttachment struct {
	ID        string
	Filename  string
	MimeType  string
	Kind      string
	SizeBytes int64
	Data      []byte
}

type ChatMessage struct {
	Role        string
	Content     string
	Attachments []PromptAttachment
	Images      []PromptAttachment
	ToolCalls   []ToolCallRecord
	ToolCallID  string
	ToolName    string
}

func hasToolImages(messages []ChatMessage) bool {
	for _, m := range messages {
		if m.Role == "tool" && len(m.Images) > 0 {
			for _, img := range m.Images {
				if len(img.Data) > 0 {
					return true
				}
			}
		}
	}
	return false
}

type StreamResult struct {
	Content      string
	ToolCalls    []ToolCallRecord
	ModelUsed    string
	Provider     string
	FinishReason string
}

type cooldownEntry struct {
	until time.Time
}

type httpStatusError struct {
	statusCode int
	body       string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("provider returned HTTP %d: %s", e.statusCode, e.body)
}

type ProviderPool struct {
	store         *Store
	httpClient    *http.Client
	googleBaseURL string
	groqBaseURL   string

	mu        sync.Mutex
	cooldowns map[string]cooldownEntry // key = keyID + ":" + model
}

func NewProviderPool(store *Store) *ProviderPool {
	return &ProviderPool{
		store: store,
		httpClient: &http.Client{
			Timeout: 90 * time.Second,
		},
		googleBaseURL: defaultGoogleBaseURL,
		groqBaseURL:   defaultGroqBaseURL,
		cooldowns:     make(map[string]cooldownEntry),
	}
}

func (p *ProviderPool) isCoolingDown(keyID, model string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.cooldowns[keyID+":"+model]
	if !ok {
		return false
	}
	if time.Now().After(entry.until) {
		delete(p.cooldowns, keyID+":"+model)
		return false
	}
	return true
}

func (p *ProviderPool) setCooldown(keyID, model string, d time.Duration) {
	p.mu.Lock()
	p.cooldowns[keyID+":"+model] = cooldownEntry{until: time.Now().Add(d)}
	p.mu.Unlock()
}

func (p *ProviderPool) ClearKeyCooldowns(keyID string) {
	p.mu.Lock()
	for k := range p.cooldowns {
		if strings.HasPrefix(k, keyID+":") {
			delete(p.cooldowns, k)
		}
	}
	p.mu.Unlock()
}

func (p *ProviderPool) ConfiguredProviders() (googleReady, groqReady bool) {
	if gKeys, err := p.store.ListUsableKeys(ProviderGoogle); err == nil && len(gKeys) > 0 {
		googleReady = true
	}
	if qKeys, err := p.store.ListUsableKeys(ProviderGroq); err == nil && len(qKeys) > 0 {
		groqReady = true
	}
	return googleReady, groqReady
}

func (p *ProviderPool) StreamChat(
	ctx context.Context,
	tier string,
	systemPrompt string,
	messages []ChatMessage,
	tools []ToolSpec,
	onToken func(string),
) (StreamResult, error) {
	cfg := LoadConfigSnapshot(p.store)
	specs := cfg.Pools[tier]
	if len(specs) == 0 {
		specs = cfg.Pools[TierT2Default]
	}

	var errs []string
	attempted := 0
	skipGroq := hasToolImages(messages)

	for _, spec := range specs {
		if skipGroq && spec.Provider == ProviderGroq {
			continue
		}
		keys, err := p.store.ListUsableKeys(spec.Provider)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if len(keys) == 0 {
			continue
		}
		for _, k := range keys {
			if p.isCoolingDown(k.ID, spec.Model) {
				continue
			}
			attempted++
			var res StreamResult
			var callErr error
			emittedAny := false
			wrappedToken := func(delta string) {
				if delta != "" {
					emittedAny = true
					if onToken != nil {
						onToken(delta)
					}
				}
			}

			switch spec.Provider {
			case ProviderGoogle:
				res, callErr = p.streamGoogle(ctx, k.APIKey, spec.Model, systemPrompt, messages, tools, wrappedToken)
			case ProviderGroq:
				res, callErr = p.streamGroq(ctx, k.APIKey, spec.Model, systemPrompt, messages, tools, wrappedToken)
			default:
				callErr = fmt.Errorf("unsupported provider: %s", spec.Provider)
			}

			if callErr == nil {
				res.ModelUsed = spec.Model
				res.Provider = spec.Provider
				p.store.MarkProviderKeyStatus(k.ID, "", "")
				return res, nil
			}

			errs = append(errs, fmt.Sprintf("%s/%s (%s): %v", spec.Provider, spec.Model, k.Label, callErr))
			var stErr *httpStatusError
			if errors.As(callErr, &stErr) {
				if stErr.statusCode == http.StatusTooManyRequests {
					cooldown := parseRetryAfterCooldown(stErr.Error())
					until := time.Now().Add(cooldown).UTC().Format(time.RFC3339)
					p.setCooldown(k.ID, spec.Model, cooldown)
					p.store.MarkProviderKeyStatus(k.ID, truncateText(stErr.Error(), 240), until)
					continue
				}
				if stErr.statusCode == http.StatusUnauthorized || stErr.statusCode == http.StatusForbidden {
					until := time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
					p.setCooldown(k.ID, spec.Model, 5*time.Minute)
					p.store.MarkProviderKeyStatus(k.ID, truncateText(stErr.Error(), 240), until)
					continue
				}
				if stErr.statusCode >= 500 || stErr.statusCode == http.StatusNotFound || stErr.statusCode == http.StatusBadRequest {
					if !emittedAny {
						p.setCooldown(k.ID, spec.Model, 20*time.Second)
						p.store.MarkProviderKeyStatus(k.ID, truncateText(stErr.Error(), 240), "")
						continue
					}
				}
			}
			if !emittedAny && ctx.Err() == nil {
				p.store.MarkProviderKeyStatus(k.ID, truncateText(callErr.Error(), 240), "")
				continue
			}
			return StreamResult{}, callErr
		}
	}

	if attempted == 0 {
		return StreamResult{}, errors.New("No active API key configured for this model pool (or all keys are temporarily cooling down). Add a Google AI Studio or Groq key in Agent Settings.")
	}
	return StreamResult{}, fmt.Errorf("all provider attempts failed: %s", strings.Join(errs, " | "))
}

func (p *ProviderPool) Embed(ctx context.Context, text string) ([]float32, string, error) {
	cfg := LoadConfigSnapshot(p.store)
	specs := cfg.Pools[TierEmbedding]
	if len(specs) == 0 {
		specs = DefaultPools()[TierEmbedding]
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, "", errors.New("empty text")
	}

	for _, spec := range specs {
		if spec.Provider != ProviderGoogle {
			continue
		}
		keys, err := p.store.ListUsableKeys(ProviderGoogle)
		if err != nil || len(keys) == 0 {
			continue
		}
		for _, k := range keys {
			if p.isCoolingDown(k.ID, spec.Model) {
				continue
			}
			vec, err := p.callGoogleEmbed(ctx, k.APIKey, spec.Model, text)
			if err == nil && len(vec) > 0 {
				return vec, spec.Model, nil
			}
			var stErr *httpStatusError
			if errors.As(err, &stErr) && stErr.statusCode == http.StatusTooManyRequests {
				p.setCooldown(k.ID, spec.Model, 60*time.Second)
			}
		}
	}
	return nil, "", errors.New("embedding unavailable")
}

func (p *ProviderPool) TestKey(ctx context.Context, provider, apiKey string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return "", errors.New("empty API key")
	}
	switch provider {
	case ProviderGoogle:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.googleBaseURL+"/v1beta/models?pageSize=5", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("x-goog-api-key", apiKey)
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 300 {
			return "", &httpStatusError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(body))}
		}
		return "Google AI Studio key verified.", nil
	case ProviderGroq:
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.groqBaseURL+"/v1/models", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode >= 300 {
			return "", &httpStatusError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(body))}
		}
		return "Groq API key verified.", nil
	default:
		return "", errors.New("unsupported provider")
	}
}

func (p *ProviderPool) callGoogleEmbed(ctx context.Context, apiKey, model, text string) ([]float32, error) {
	payload := map[string]any{
		"model": "models/" + model,
		"content": map[string]any{
			"parts": []map[string]any{
				{"text": text},
			},
		},
	}
	b, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s/v1beta/models/%s:embedContent", p.googleBaseURL, model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, &httpStatusError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(body))}
	}
	var parsed struct {
		Embedding struct {
			Values []float32 `json:"values"`
		} `json:"embedding"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	return parsed.Embedding.Values, nil
}

func sanitizeGeminiSchema(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{"type": "object"}
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return map[string]any{"type": "object"}
	}
	delete(obj, "$schema")
	delete(obj, "additionalProperties")
	if props, ok := obj["properties"].(map[string]any); ok {
		if len(props) == 0 {
			delete(obj, "properties")
		} else {
			for k, v := range props {
				if sub, ok := v.(map[string]any); ok {
					delete(sub, "additionalProperties")
					props[k] = sub
				}
			}
		}
	}
	if _, ok := obj["type"]; !ok {
		obj["type"] = "object"
	}
	return obj
}

func (p *ProviderPool) streamGoogle(
	ctx context.Context,
	apiKey string,
	model string,
	systemPrompt string,
	messages []ChatMessage,
	tools []ToolSpec,
	onToken func(string),
) (StreamResult, error) {
	type geminiPart map[string]any
	type geminiContent struct {
		Role  string       `json:"role"`
		Parts []geminiPart `json:"parts"`
	}

	totalToolImages := 0
	for _, m := range messages {
		if m.Role == "tool" {
			for _, img := range m.Images {
				if len(img.Data) > 0 && len(img.Data) <= maxInlineBinaryBytes {
					totalToolImages++
				}
			}
		}
	}
	seenToolImages := 0

	contents := make([]geminiContent, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		m := messages[i]
		switch m.Role {
		case "user":
			parts := make([]geminiPart, 0, 1+len(m.Attachments))
			userText := strings.TrimSpace(m.Content)
			if userText == "" && len(m.Attachments) > 0 {
				userText = "Please inspect and answer based on the attached file(s)."
			}
			if userText != "" {
				parts = append(parts, geminiPart{"text": userText})
			}
			for _, att := range m.Attachments {
				parts = append(parts, geminiPart{
					"text": fmt.Sprintf("[Attachment: id=%s, filename=%q, kind=%s, mime=%s, size=%s]", att.ID, att.Filename, att.Kind, att.MimeType, formatByteCount(att.SizeBytes)),
				})
				switch {
				case (att.Kind == "image" || att.Kind == "pdf" || att.Kind == "audio") && len(att.Data) > 0 && len(att.Data) <= maxInlineBinaryBytes:
					parts = append(parts, geminiPart{
						"inline_data": map[string]any{
							"mime_type": att.MimeType,
							"data":      base64.StdEncoding.EncodeToString(att.Data),
						},
					})
				case att.Kind == "text" && len(att.Data) > 0:
					parts = append(parts, geminiPart{"text": formatTextAttachment(att, maxTextExtractChars)})
				default:
					parts = append(parts, geminiPart{"text": formatBinaryAttachmentNote(att)})
				}
			}
			contents = append(contents, geminiContent{
				Role:  "user",
				Parts: parts,
			})
		case "assistant":
			parts := make([]geminiPart, 0, 1+len(m.ToolCalls))
			if strings.TrimSpace(m.Content) != "" {
				parts = append(parts, geminiPart{"text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var args any = map[string]any{}
				if len(tc.Args) > 0 {
					var tmp any
					if err := json.Unmarshal(tc.Args, &tmp); err == nil && tmp != nil {
						args = tmp
					}
				}
				part := geminiPart{
					"functionCall": map[string]any{
						"name": tc.Name,
						"args": args,
					},
				}
				if tc.Thought != "" {
					part["thoughtSignature"] = tc.Thought
				}
				parts = append(parts, part)
			}
			if len(parts) > 0 {
				contents = append(contents, geminiContent{Role: "model", Parts: parts})
			}
		case "tool":
			parts := make([]geminiPart, 0, 2)
			for j := i; j < len(messages) && messages[j].Role == "tool"; j++ {
				tm := messages[j]
				name := tm.ToolName
				if name == "" {
					name = "tool"
				}
				parts = append(parts, geminiPart{
					"functionResponse": map[string]any{
						"name":     name,
						"response": map[string]any{"result": tm.Content},
					},
				})
				for _, img := range tm.Images {
					if len(img.Data) == 0 || len(img.Data) > maxInlineBinaryBytes {
						continue
					}
					if seenToolImages >= totalToolImages-2 {
						mimeType := strings.TrimSpace(img.MimeType)
						if mimeType == "" {
							mimeType = "image/jpeg"
						}
						parts = append(parts, geminiPart{
							"inline_data": map[string]any{
								"mime_type": mimeType,
								"data":      base64.StdEncoding.EncodeToString(img.Data),
							},
						})
					} else {
						parts = append(parts, geminiPart{
							"text": "[Earlier screenshot omitted to save tokens]",
						})
					}
					seenToolImages++
				}
				i = j
			}
			contents = append(contents, geminiContent{Role: "user", Parts: parts})
		}
	}

	payload := map[string]any{
		"contents": contents,
		"generationConfig": map[string]any{
			"maxOutputTokens": 4096,
		},
		"safetySettings": []map[string]string{
			{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_ONLY_HIGH"},
			{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_ONLY_HIGH"},
			{"category": "HARM_CATEGORY_SEXUALLY_EXPLICIT", "threshold": "BLOCK_ONLY_HIGH"},
			{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "BLOCK_ONLY_HIGH"},
		},
	}
	if strings.TrimSpace(systemPrompt) != "" {
		payload["system_instruction"] = map[string]any{
			"parts": []map[string]any{{"text": systemPrompt}},
		}
	}
	if len(tools) > 0 {
		decls := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			decls = append(decls, map[string]any{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  sanitizeGeminiSchema(t.ParametersSchema),
			})
		}
		payload["tools"] = []map[string]any{
			{"function_declarations": decls},
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return StreamResult{}, err
	}

	url := fmt.Sprintf("%s/v1beta/models/%s:streamGenerateContent?alt=sse", p.googleBaseURL, model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return StreamResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return StreamResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return StreamResult{}, &httpStatusError{
			statusCode: resp.StatusCode,
			body:       strings.TrimSpace(string(errBody)),
		}
	}

	var outText strings.Builder
	var toolCalls []ToolCallRecord
	var finishReason string
	var blockReason string
	var promptTokens, candTokens, thoughtTokens int

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		dataStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if dataStr == "" || dataStr == "[DONE]" {
			continue
		}

		var chunk struct {
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Status  string `json:"status"`
			} `json:"error"`
			PromptFeedback *struct {
				BlockReason string `json:"blockReason"`
			} `json:"promptFeedback"`
			UsageMetadata *struct {
				PromptTokenCount     int `json:"promptTokenCount"`
				CandidatesTokenCount int `json:"candidatesTokenCount"`
				ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
			} `json:"usageMetadata"`
			Candidates []struct {
				FinishReason string `json:"finishReason"`
				Content      struct {
					Parts []struct {
						Text             string `json:"text"`
						Thought          bool   `json:"thought"`
						ThoughtSignature string `json:"thoughtSignature"`
						FunctionCall     *struct {
							Name string          `json:"name"`
							Args json.RawMessage `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(dataStr), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil && (chunk.Error.Code != 0 || chunk.Error.Message != "") {
			code := chunk.Error.Code
			if code == 0 {
				code = http.StatusBadGateway
			}
			return StreamResult{}, &httpStatusError{
				statusCode: code,
				body:       strings.TrimSpace(chunk.Error.Message),
			}
		}
		if chunk.PromptFeedback != nil && chunk.PromptFeedback.BlockReason != "" {
			blockReason = chunk.PromptFeedback.BlockReason
		}
		if chunk.UsageMetadata != nil {
			if chunk.UsageMetadata.PromptTokenCount > 0 {
				promptTokens = chunk.UsageMetadata.PromptTokenCount
			}
			if chunk.UsageMetadata.CandidatesTokenCount > 0 {
				candTokens = chunk.UsageMetadata.CandidatesTokenCount
			}
			if chunk.UsageMetadata.ThoughtsTokenCount > 0 {
				thoughtTokens = chunk.UsageMetadata.ThoughtsTokenCount
			}
		}
		if len(chunk.Candidates) == 0 {
			continue
		}
		if fr := strings.TrimSpace(chunk.Candidates[0].FinishReason); fr != "" {
			finishReason = fr
		}
		for _, part := range chunk.Candidates[0].Content.Parts {
			if part.FunctionCall != nil && part.FunctionCall.Name != "" {
				args := part.FunctionCall.Args
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				toolCalls = append(toolCalls, ToolCallRecord{
					ID:      NewID("call"),
					Name:    part.FunctionCall.Name,
					Args:    args,
					Thought: part.ThoughtSignature,
					Status:  "pending",
				})
				continue
			}
			if part.Thought {
				continue
			}
			if part.Text != "" {
				outText.WriteString(part.Text)
				if onToken != nil {
					onToken(part.Text)
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return StreamResult{}, err
	}

	if finishReason == "" && blockReason != "" {
		finishReason = blockReason
	}
	if (finishReason != "" && finishReason != "STOP") || (len(toolCalls) == 0 && outText.Len() < 24) {
		log.Printf("[agent/google] model=%s finish=%q block=%q outChars=%d toolCalls=%d promptTok=%d candTok=%d thoughtTok=%d",
			model, finishReason, blockReason, outText.Len(), len(toolCalls), promptTokens, candTokens, thoughtTokens)
	}

	return StreamResult{
		Content:      outText.String(),
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
	}, nil
}

func (p *ProviderPool) streamGroq(
	ctx context.Context,
	apiKey string,
	model string,
	systemPrompt string,
	messages []ChatMessage,
	tools []ToolSpec,
	onToken func(string),
) (StreamResult, error) {
	openAIMsgs := make([]map[string]any, 0, len(messages)+1)
	if strings.TrimSpace(systemPrompt) != "" {
		openAIMsgs = append(openAIMsgs, map[string]any{
			"role":    "system",
			"content": systemPrompt,
		})
	}
	for _, m := range messages {
		switch m.Role {
		case "user":
			var buf strings.Builder
			if strings.TrimSpace(m.Content) != "" {
				buf.WriteString(m.Content)
			}
			for _, att := range m.Attachments {
				if buf.Len() > 0 {
					buf.WriteString("\n\n")
				}
				if att.Kind == "text" && len(att.Data) > 0 {
					buf.WriteString(formatTextAttachment(att, 6000))
				} else {
					buf.WriteString(fmt.Sprintf("[Attached %s file %q (id: %s, mime: %s, size: %s) — binary/visual inspection requires a multimodal Gemini model]", att.Kind, att.Filename, att.ID, att.MimeType, formatByteCount(att.SizeBytes)))
				}
			}
			content := strings.TrimSpace(buf.String())
			if content == "" && len(m.Attachments) > 0 {
				content = "Please inspect the attached file(s)."
			}
			openAIMsgs = append(openAIMsgs, map[string]any{
				"role":    "user",
				"content": content,
			})
		case "assistant":
			entry := map[string]any{
				"role":    "assistant",
				"content": m.Content,
			}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					argStr := string(tc.Args)
					if argStr == "" {
						argStr = "{}"
					}
					tcs = append(tcs, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": argStr,
						},
					})
				}
				entry["tool_calls"] = tcs
			}
			openAIMsgs = append(openAIMsgs, entry)
		case "tool":
			openAIMsgs = append(openAIMsgs, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			})
		}
	}

	payload := map[string]any{
		"model":    model,
		"messages": openAIMsgs,
		"stream":   true,
	}
	if len(tools) > 0 {
		openAITools := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			openAITools = append(openAITools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  sanitizeGeminiSchema(t.ParametersSchema),
				},
			})
		}
		payload["tools"] = openAITools
		payload["tool_choice"] = "auto"
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return StreamResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.groqBaseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return StreamResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return StreamResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return StreamResult{}, &httpStatusError{
			statusCode: resp.StatusCode,
			body:       strings.TrimSpace(string(errBody)),
		}
	}

	type accCall struct {
		id   string
		name string
		args strings.Builder
	}
	accByIndex := make(map[int]*accCall)
	maxIdx := -1
	var outText strings.Builder
	var finishReason string

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		dataStr := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if dataStr == "" {
			continue
		}
		if dataStr == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(dataStr), &chunk); err != nil || len(chunk.Choices) == 0 {
			continue
		}
		if fr := strings.TrimSpace(chunk.Choices[0].FinishReason); fr != "" {
			finishReason = fr
		}
		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			outText.WriteString(delta.Content)
			if onToken != nil {
				onToken(delta.Content)
			}
		}
		for _, tc := range delta.ToolCalls {
			entry, ok := accByIndex[tc.Index]
			if !ok {
				entry = &accCall{}
				accByIndex[tc.Index] = entry
			}
			if tc.Index > maxIdx {
				maxIdx = tc.Index
			}
			if tc.ID != "" {
				entry.id = tc.ID
			}
			if tc.Function.Name != "" {
				entry.name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				entry.args.WriteString(tc.Function.Arguments)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return StreamResult{}, err
	}

	toolCalls := make([]ToolCallRecord, 0, len(accByIndex))
	for i := 0; i <= maxIdx; i++ {
		entry, ok := accByIndex[i]
		if !ok || entry.name == "" {
			continue
		}
		rawArgs := strings.TrimSpace(entry.args.String())
		if rawArgs == "" {
			rawArgs = "{}"
		}
		id := entry.id
		if id == "" {
			id = NewID("call")
		}
		toolCalls = append(toolCalls, ToolCallRecord{
			ID:     id,
			Name:   entry.name,
			Args:   json.RawMessage(rawArgs),
			Status: "pending",
		})
	}

	return StreamResult{
		Content:      outText.String(),
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
	}, nil
}

func truncateRunes(s string, maxChars int) string {
	if maxChars <= 0 || utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxChars {
			return s[:idx] + fmt.Sprintf("\n... [truncated, %d total chars]", len(s))
		}
		count++
	}
	return s
}

func formatByteCount(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func formatTextAttachment(att PromptAttachment, maxChars int) string {
	body := truncateRunes(string(att.Data), maxChars)
	return fmt.Sprintf("Attached file: %s (id: %s, mime: %s, size: %s)\n```\n%s\n```", att.Filename, att.ID, att.MimeType, formatByteCount(att.SizeBytes), body)
}

func formatBinaryAttachmentNote(att PromptAttachment) string {
	return fmt.Sprintf("[Attached binary file: %q (mime: %s, size: %s, id: %s, url: /api/agent/media/%s)]", att.Filename, att.MimeType, formatByteCount(att.SizeBytes), att.ID, att.ID)
}

func truncateText(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	return s[:maxChars] + fmt.Sprintf("\n... [truncated, %d total chars]", len(s))
}

var retryAfterHintRe = regexp.MustCompile(`(?i)try again in ([0-9]+(?:\.[0-9]+)?)\s*s\b`)

// parseRetryAfterCooldown extracts Groq/provider retry-after durations like
// "Please try again in 16.23s." and clamps them to [10s, 60s].
func parseRetryAfterCooldown(msg string) time.Duration {
	const defaultCooldown = 60 * time.Second
	m := retryAfterHintRe.FindStringSubmatch(msg)
	if len(m) < 2 {
		return defaultCooldown
	}
	secs, err := strconv.ParseFloat(m[1], 64)
	if err != nil || secs <= 0 {
		return defaultCooldown
	}
	d := time.Duration(math.Ceil(secs)) * time.Second
	if d < 10*time.Second {
		return 10 * time.Second
	}
	if d > defaultCooldown {
		return defaultCooldown
	}
	return d
}
