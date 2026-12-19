package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSentenceStreamerPreservesDecimalsAndIPs(t *testing.T) {
	var ss SentenceStreamer
	chunks := []string{
		"Server neolite (203.0",
		".113.10) pakai RAM ",
		"1.89 GB. ",
		"Cek https://opsdeck.",
		"example.com! ",
		"```go\nfmt.Println(1)\n```\n",
		"Semuanya berjalan lancar",
	}
	var got []string
	for _, ch := range chunks {
		got = append(got, ss.Push(ch)...)
	}
	if rem := ss.Flush(); rem != "" {
		got = append(got, rem)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 complete sentences, got %d: %#v", len(got), got)
	}
	if got[0] != "Server neolite (203.0.113.10) pakai RAM 1.89 GB." {
		t.Fatalf("unexpected first sentence: %q", got[0])
	}
	if got[1] != "Cek https://opsdeck.example.com!" {
		t.Fatalf("unexpected second sentence: %q", got[1])
	}
	if got[2] != "Semuanya berjalan lancar" {
		t.Fatalf("unexpected flushed sentence: %q", got[2])
	}
}

func TestTranscribeAudioGroqAndGeminiFallback(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	if _, err := store.CreateProviderKey(ProviderGroq, "q1", "gsk_test", 1); err != nil {
		t.Fatalf("CreateProviderKey groq: %v", err)
	}
	if _, err := store.CreateProviderKey(ProviderGoogle, "g1", "AIza_test", 1); err != nil {
		t.Fatalf("CreateProviderKey google: %v", err)
	}

	var seenModels []string
	groqFail := false
	groqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		if !strings.Contains(bodyStr, `name="language"`) || !strings.Contains(bodyStr, "\r\n\r\nid\r\n") {
			t.Fatalf("expected language=id field in Groq multipart request: %q", bodyStr)
		}
		if !strings.Contains(bodyStr, `name="temperature"`) || !strings.Contains(bodyStr, "\r\n\r\n0\r\n") {
			t.Fatalf("expected temperature=0 field in Groq multipart request: %q", bodyStr)
		}
		if strings.Contains(bodyStr, "whisper-large-v3-turbo") {
			seenModels = append(seenModels, "whisper-large-v3-turbo")
		} else if strings.Contains(bodyStr, "whisper-large-v3") {
			seenModels = append(seenModels, "whisper-large-v3")
		} else {
			t.Fatalf("unexpected Groq STT model in multipart request: %q", bodyStr)
		}
		if groqFail {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = fmt.Fprint(w, `{"error":{"message":"Please try again in 12s."}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"text":"cek status container neolite"}`)
	}))
	defer groqSrv.Close()

	googleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"audio/wav"`) {
			t.Fatalf("expected inline_data audio/wav in Gemini fallback: %s", string(raw))
		}
		_, _ = fmt.Fprint(w, `{"candidates":[{"content":{"parts":[{"text":"fallback gemini transkrip"}]}}]}`)
	}))
	defer googleSrv.Close()

	pool := NewProviderPool(store)
	pool.groqBaseURL = groqSrv.URL
	pool.googleBaseURL = googleSrv.URL

	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	got1, err := pool.TranscribeAudio(context.Background(), wav, "speech.wav", "audio/wav")
	if err != nil || got1 != "cek status container neolite" {
		t.Fatalf("expected Groq primary transcript, got %q err=%v", got1, err)
	}
	if len(seenModels) != 1 || seenModels[0] != "whisper-large-v3" {
		t.Fatalf("expected first Groq STT call to use whisper-large-v3, got %v", seenModels)
	}

	groqFail = true
	got2, err := pool.TranscribeAudio(context.Background(), wav, "speech.wav", "audio/wav")
	if err != nil || got2 != "fallback gemini transkrip" {
		t.Fatalf("expected Gemini fallback transcript on Groq 429, got %q err=%v", got2, err)
	}
	if len(seenModels) < 3 || seenModels[1] != "whisper-large-v3" || seenModels[2] != "whisper-large-v3-turbo" {
		t.Fatalf("expected Groq fallback order whisper-large-v3 -> whisper-large-v3-turbo, got %v", seenModels)
	}
}

func TestIsLikelySTTHallucination(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"", true},
		{"...", true},
		{"Terima kasih telah menonton.", true},
		{"Jangan lupa subscribe!", true},
		{"Terima kasih infonya.", false},
		{"Berapa balance PR Bot saat ini?", false},
	}
	for _, tc := range cases {
		if got := isLikelySTTHallucination(tc.text); got != tc.want {
			t.Errorf("isLikelySTTHallucination(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}
