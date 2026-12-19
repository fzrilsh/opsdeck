package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

const sttGlossaryPrompt = "Halo, berapa saldo balance PR Bot saat ini? Cek status server neolite, MacBook, Docker, Antigravity, GitHub, Cloudflare, OpsDeck."

// TranscribeAudio transcribes spoken PCM/WAV/WebM audio using Groq Whisper primary
// (`whisper-large-v3`, falling back to `whisper-large-v3-turbo`) and falls back to Gemini
// multimodal transcription on failure.
func (p *ProviderPool) TranscribeAudio(ctx context.Context, audioBytes []byte, filename, mimeType string) (string, error) {
	if len(audioBytes) == 0 {
		return "", errors.New("empty audio segment")
	}
	if strings.TrimSpace(filename) == "" {
		filename = "speech.wav"
	}
	if strings.TrimSpace(mimeType) == "" {
		mimeType = "audio/wav"
	}

	var errs []string
	attempted := 0

	// 1. Primary: Groq Whisper (`whisper-large-v3`, then `whisper-large-v3-turbo`)
	if qKeys, err := p.store.ListUsableKeys(ProviderGroq); err == nil {
		groqModels := []string{"whisper-large-v3", "whisper-large-v3-turbo"}
		for _, groqModel := range groqModels {
			for _, k := range qKeys {
				if p.isCoolingDown(k.ID, groqModel) {
					continue
				}
				attempted++
				txt, callErr := p.transcribeGroq(ctx, k.APIKey, groqModel, audioBytes, filename)
				if callErr == nil {
					p.store.MarkProviderKeyStatus(k.ID, "", "")
					return strings.TrimSpace(txt), nil
				}
				errs = append(errs, fmt.Sprintf("groq/%s (%s): %v", groqModel, k.Label, callErr))
				p.recordSTTErrorCooldown(k.ID, groqModel, callErr)
			}
		}
	}

	// 2. Fallback: Google Gemini audio transcription
	if gKeys, err := p.store.ListUsableKeys(ProviderGoogle); err == nil {
		const googleModel = "gemini-3.5-flash-lite"
		for _, k := range gKeys {
			if p.isCoolingDown(k.ID, googleModel) {
				continue
			}
			attempted++
			txt, callErr := p.transcribeGoogle(ctx, k.APIKey, googleModel, audioBytes, mimeType)
			if callErr == nil {
				p.store.MarkProviderKeyStatus(k.ID, "", "")
				return strings.TrimSpace(txt), nil
			}
			errs = append(errs, fmt.Sprintf("google/%s (%s): %v", googleModel, k.Label, callErr))
			p.recordSTTErrorCooldown(k.ID, googleModel, callErr)
		}
	}

	if attempted == 0 {
		return "", errors.New("no available Groq or Google API keys for speech transcription (check Agent Settings)")
	}
	return "", fmt.Errorf("speech transcription failed: %s", strings.Join(errs, " | "))
}

func (p *ProviderPool) recordSTTErrorCooldown(keyID, model string, err error) {
	var stErr *httpStatusError
	if errors.As(err, &stErr) {
		switch {
		case stErr.statusCode == http.StatusTooManyRequests:
			d := parseRetryAfterCooldown(stErr.Error())
			p.setCooldown(keyID, model, d)
			p.store.MarkProviderKeyStatus(keyID, truncateText(stErr.Error(), 240), time.Now().Add(d).UTC().Format(time.RFC3339))
		case stErr.statusCode == http.StatusUnauthorized || stErr.statusCode == http.StatusForbidden:
			d := 5 * time.Minute
			p.setCooldown(keyID, model, d)
			p.store.MarkProviderKeyStatus(keyID, truncateText(stErr.Error(), 240), time.Now().Add(d).UTC().Format(time.RFC3339))
		default:
			p.setCooldown(keyID, model, 20*time.Second)
			p.store.MarkProviderKeyStatus(keyID, truncateText(stErr.Error(), 240), "")
		}
		return
	}
	p.store.MarkProviderKeyStatus(keyID, truncateText(err.Error(), 240), "")
}

func (p *ProviderPool) transcribeGroq(ctx context.Context, apiKey, model string, audioBytes []byte, filename string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(audioBytes); err != nil {
		return "", err
	}
	_ = mw.WriteField("model", model)
	_ = mw.WriteField("language", "id")
	_ = mw.WriteField("temperature", "0")
	_ = mw.WriteField("response_format", "json")
	_ = mw.WriteField("prompt", sttGlossaryPrompt)
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.groqBaseURL+"/v1/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", &httpStatusError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(raw))}
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	return strings.TrimSpace(parsed.Text), nil
}

func (p *ProviderPool) transcribeGoogle(ctx context.Context, apiKey, model string, audioBytes []byte, mimeType string) (string, error) {
	payload := map[string]any{
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]any{
					{
						"text": "Transcribe this spoken audio verbatim in Indonesian (preserving English OpsDeck terms like OpsDeck, PR Bot, balance, saldo, neolite, MacBook, Docker, Antigravity, GitHub, Cloudflare). Output only the spoken transcript, with no quotes or commentary.",
					},
					{
						"inline_data": map[string]any{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(audioBytes),
						},
					},
				},
			},
		},
	}
	rawReq, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	url := fmt.Sprintf("%s/v1beta/models/%s:generateContent", p.googleBaseURL, model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(rawReq))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", apiKey)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", &httpStatusError{statusCode: resp.StatusCode, body: strings.TrimSpace(string(raw))}
	}
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Candidates) == 0 {
		return "", nil
	}
	var out strings.Builder
	for _, part := range parsed.Candidates[0].Content.Parts {
		out.WriteString(part.Text)
	}
	return strings.TrimSpace(out.String()), nil
}
