//go:build darwin

package main

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestSanitizeTTSTextAndClauseSplitting(t *testing.T) {
	raw := "## Ringkasan **neolite**\nContainer `opsdeck` aktif di [OpsDeck](https://opsdeck.example.com) dengan IP 203.0.113.10 dan pemakaian memori 1.89 GB.\n```bash\ndocker ps\n```\nSemua layanan aman, silakan lanjutkan."
	cleaned := sanitizeTTSText(raw)
	if strings.Contains(cleaned, "**") || strings.Contains(cleaned, "docker ps") || strings.Contains(cleaned, "https://") {
		t.Fatalf("expected markdown/code/URL stripped cleanly, got: %q", cleaned)
	}
	if !strings.Contains(cleaned, "satu koma delapan sembilan GB") || !strings.Contains(cleaned, "203.0.113.10") {
		t.Fatalf("expected normalized GB metric and preserved IP, got: %q", cleaned)
	}

	clauses := splitTTSClauses(cleaned, 6)
	if len(clauses) < 2 {
		t.Fatalf("expected >= 2 clauses split cleanly, got %+v", clauses)
	}
	for _, c := range clauses {
		if strings.HasSuffix(c.Text, "1.") || strings.HasSuffix(c.Text, "203.") {
			t.Fatalf("clause incorrectly split inside decimal or IP: %+v", clauses)
		}
		if wc := len(strings.Fields(c.Text)); wc > ttsMaxWords {
			t.Fatalf("clause exceeded max words (%d > %d): %+v", wc, ttsMaxWords, c)
		}
	}
}

func TestNormalizeIndonesianNumbersAndMaxWordsClauseSplit(t *testing.T) {
	in := "Saldo PR Bot saat ini $0.9795 dengan pendapatan hari ini $1.50 dari 413 tugas selesai, CPU 85%, pakai model gpt-oss-20b di 203.0.113.10."
	got := sanitizeTTSText(in)
	for _, want := range []string{
		"nol koma sembilan delapan dolar",
		"satu koma lima dolar",
		"empat ratus tiga belas tugas",
		"delapan puluh lima persen",
		"gpt-oss-20b",
		"203.0.113.10",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in normalized TTS text, got: %q", want, got)
		}
	}

	if w := indonesianIntToWords(1999); w != "seribu sembilan ratus sembilan puluh sembilan" {
		t.Fatalf("unexpected indonesianIntToWords(1999): %q", w)
	}

	longSentence := "Saldo PR Bot saat ini sekitar nol koma sembilan delapan dolar dengan pendapatan hari ini sekitar nol koma sembilan delapan dolar dari empat ratus tiga belas tugas selesai tanpa kendala"
	clauses := splitTTSClauses(longSentence, 6)
	if len(clauses) < 2 {
		t.Fatalf("expected long unpunctuated sentence to split into >= 2 clauses, got %+v", clauses)
	}
	for _, c := range clauses {
		if wc := len(strings.Fields(c.Text)); wc > ttsMaxWords {
			t.Fatalf("clause exceeded %d words (%d): %q", ttsMaxWords, wc, c.Text)
		}
	}
}

func TestAntiClickFadeAndBinaryFrame(t *testing.T) {
	samples := []float32{0.8, 0.8, 0.8, 0.8, 0.8}
	fadedIn := applyFadeIn(samples, 3)
	if fadedIn[0] != 0 || fadedIn[2] <= fadedIn[1] || fadedIn[4] != 0.8 {
		t.Fatalf("unexpected fadeIn ramp: %v", fadedIn)
	}
	fadedOut := applyFadeOut(samples, 3)
	if fadedOut[0] != 0.8 || fadedOut[4] != 0 || fadedOut[2] <= fadedOut[3] {
		t.Fatalf("unexpected fadeOut ramp: %v", fadedOut)
	}

	pcm := float32ToPCM16LE([]float32{2.0, -2.0, 0.0})
	if len(pcm) != 6 {
		t.Fatalf("expected 6 PCM bytes, got %d", len(pcm))
	}
	if got := int16(binary.LittleEndian.Uint16(pcm[0:2])); got != 32767 {
		t.Fatalf("expected clamped +32767, got %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(pcm[2:4])); got != -32767 {
		t.Fatalf("expected clamped -32767, got %d", got)
	}

	frame := encodeTTSBinaryFrame("0123456789abcdef", ttsFlagFinal, pcm)
	if len(frame) != 18+len(pcm) {
		t.Fatalf("expected frame length %d, got %d", 18+len(pcm), len(frame))
	}
	if string(frame[:16]) != "0123456789abcdef" {
		t.Fatalf("unexpected streamID header: %q", string(frame[:16]))
	}
	if flags := binary.BigEndian.Uint16(frame[16:18]); flags != ttsFlagFinal {
		t.Fatalf("expected flags=0x0002, got 0x%04x", flags)
	}
}
