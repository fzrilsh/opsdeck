//go:build darwin

package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed tts_worker.py
var ttsWorkerScript string

const (
	ttsFlagChunk uint16 = 0x0001
	ttsFlagFinal uint16 = 0x0002

	ttsCommaPauseMs  = 140
	ttsPeriodPauseMs = 280
	ttsTailSilenceMs = 250
	ttsFadeInMs      = 20
	ttsFadeOutMs     = 35
	ttsMaxWords      = 14
)

var (
	mdFenceRe    = regexp.MustCompile("(?s)```.*?```")
	mdLinkRe     = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	mdHeadingRe  = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdBulletRe   = regexp.MustCompile(`(?m)^\s*([-*+]|\d+\.)\s+`)
	mdMultiNewRe = regexp.MustCompile(`\n+`)
	multiSpaceRe = regexp.MustCompile(`[ \t]{2,}`)
)

type ttsClause struct {
	Text    string
	PauseMs int
}

// sanitizeTTSText strips markdown/code formatting so Pocket-TTS speaks natural prose.
func sanitizeTTSText(input string) string {
	s := strings.ReplaceAll(input, "\r\n", "\n")
	s = mdFenceRe.ReplaceAllString(s, " ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "~~", "")
	s = mdHeadingRe.ReplaceAllString(s, "")
	s = mdBulletRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "*", "")
	s = mdMultiNewRe.ReplaceAllString(s, ". ")
	s = multiSpaceRe.ReplaceAllString(s, " ")
	s = strings.ReplaceAll(s, "..", ".")
	s = strings.TrimSpace(s)
	return normalizeIndonesianNumbersForTTS(s)
}

var idSingleDigits = []string{
	"nol", "satu", "dua", "tiga", "empat", "lima", "enam", "tujuh", "delapan", "sembilan",
}

func indonesianIntToWords(n int64) string {
	if n < 0 {
		return "minus " + indonesianIntToWords(-n)
	}
	if n < 10 {
		return idSingleDigits[n]
	}
	if n == 10 {
		return "sepuluh"
	}
	if n == 11 {
		return "sebelas"
	}
	if n < 20 {
		return idSingleDigits[n-10] + " belas"
	}
	if n < 100 {
		tens := idSingleDigits[n/10] + " puluh"
		if rem := n % 10; rem > 0 {
			return tens + " " + idSingleDigits[rem]
		}
		return tens
	}
	if n < 200 {
		if rem := n % 100; rem > 0 {
			return "seratus " + indonesianIntToWords(rem)
		}
		return "seratus"
	}
	if n < 1000 {
		head := idSingleDigits[n/100] + " ratus"
		if rem := n % 100; rem > 0 {
			return head + " " + indonesianIntToWords(rem)
		}
		return head
	}
	if n < 2000 {
		if rem := n % 1000; rem > 0 {
			return "seribu " + indonesianIntToWords(rem)
		}
		return "seribu"
	}
	if n < 1_000_000 {
		head := indonesianIntToWords(n/1000) + " ribu"
		if rem := n % 1000; rem > 0 {
			return head + " " + indonesianIntToWords(rem)
		}
		return head
	}
	if n < 1_000_000_000 {
		head := indonesianIntToWords(n/1_000_000) + " juta"
		if rem := n % 1_000_000; rem > 0 {
			return head + " " + indonesianIntToWords(rem)
		}
		return head
	}
	if n < 1_000_000_000_000 {
		head := indonesianIntToWords(n/1_000_000_000) + " miliar"
		if rem := n % 1_000_000_000; rem > 0 {
			return head + " " + indonesianIntToWords(rem)
		}
		return head
	}
	return strconv.FormatInt(n, 10)
}

func roundDecimalForTTS(intStr, fracStr string, maxFrac int) (int64, string) {
	intVal, err := strconv.ParseInt(intStr, 10, 64)
	if err != nil {
		intVal = 0
	}
	if len(fracStr) <= maxFrac {
		trimmed := strings.TrimRight(fracStr, "0")
		return intVal, trimmed
	}

	digits := []byte(fracStr[:maxFrac])
	roundUp := fracStr[maxFrac] >= '5'
	for i := len(digits) - 1; i >= 0 && roundUp; i-- {
		if digits[i] < '9' {
			digits[i]++
			roundUp = false
		} else {
			digits[i] = '0'
		}
	}
	if roundUp {
		intVal++
	}
	trimmed := strings.TrimRight(string(digits), "0")
	return intVal, trimmed
}

func speakDecimalIndonesian(intStr, fracStr string) string {
	intVal, frac := roundDecimalForTTS(intStr, fracStr, 2)
	head := indonesianIntToWords(intVal)
	if frac == "" {
		return head
	}
	parts := make([]string, 0, 2+len(frac))
	parts = append(parts, head, "koma")
	for i := 0; i < len(frac); i++ {
		d := frac[i] - '0'
		if d <= 9 {
			parts = append(parts, idSingleDigits[d])
		}
	}
	return strings.Join(parts, " ")
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isTTSNumLeftBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '(' || b == '[' || b == '"' || b == '\''
}

func isTTSNumRightBoundary(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == ',' || b == '.' || b == ';' || b == '?' || b == '!' || b == ')' || b == ']' || b == '"' || b == '\''
}

// normalizeIndonesianNumbersForTTS converts currency, percentages, decimals, and integers
// into spoken Indonesian words while preserving IPs, versions, and model/code identifiers.
func normalizeIndonesianNumbersForTTS(text string) string {
	if text == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(text) + 32)

	i := 0
	for i < len(text) {
		// Currency: "$0.98", "$12,50", or "USD 0.98"
		if text[i] == '$' && (i == 0 || isTTSNumLeftBoundary(text[i-1])) && i+1 < len(text) && isASCIIDigit(text[i+1]) {
			if spoken, endIdx, ok := parseNumberSpanForTTS(text, i+1); ok {
				out.WriteString(spoken)
				out.WriteString(" dolar")
				i = endIdx
				continue
			}
		}
		if (text[i] == 'U' || text[i] == 'u') && (i == 0 || isTTSNumLeftBoundary(text[i-1])) && i+4 < len(text) &&
			strings.EqualFold(text[i:i+3], "usd") && text[i+3] == ' ' && isASCIIDigit(text[i+4]) {
			if spoken, endIdx, ok := parseNumberSpanForTTS(text, i+4); ok {
				out.WriteString(spoken)
				out.WriteString(" dolar")
				i = endIdx
				continue
			}
		}

		// Standalone digits (integers, decimals, percentages).
		if isASCIIDigit(text[i]) && (i == 0 || isTTSNumLeftBoundary(text[i-1])) {
			if spoken, endIdx, ok := parseNumberSpanForTTS(text, i); ok {
				out.WriteString(spoken)
				i = endIdx
				continue
			}
			// Preserve non-spoken numeric spans (IPs, version/model strings, huge IDs) verbatim.
			j := i
			for j < len(text) && text[j] != ' ' && text[j] != '\t' && text[j] != '\n' {
				j++
			}
			out.WriteString(text[i:j])
			i = j
			continue
		}

		out.WriteByte(text[i])
		i++
	}
	return out.String()
}

func parseNumberSpanForTTS(text string, start int) (string, int, bool) {
	j := start
	for j < len(text) && isASCIIDigit(text[j]) {
		j++
	}
	if j == start {
		return "", start, false
	}
	intStr := text[start:j]
	fracStr := ""

	if j+1 < len(text) && (text[j] == '.' || text[j] == ',') && isASCIIDigit(text[j+1]) {
		k := j + 1
		for k < len(text) && isASCIIDigit(text[k]) {
			k++
		}
		// Reject dotted multi-part strings like IP addresses (203.0.113.10) or semver (1.2.3).
		if k < len(text) && (text[k] == '.' || text[k] == ',') && k+1 < len(text) && isASCIIDigit(text[k+1]) {
			return "", start, false
		}
		fracStr = text[j+1 : k]
		j = k
	}

	isPercent := false
	if j < len(text) && text[j] == '%' {
		isPercent = true
		j++
	}

	if j < len(text) && !isTTSNumRightBoundary(text[j]) {
		return "", start, false
	}

	var spoken string
	if fracStr != "" {
		spoken = speakDecimalIndonesian(intStr, fracStr)
	} else {
		val, err := strconv.ParseInt(intStr, 10, 64)
		if err != nil || val > 999_999_999_999 {
			return "", start, false
		}
		spoken = indonesianIntToWords(val)
	}
	if isPercent {
		spoken += " persen"
	}
	return spoken, j, true
}

func isWordBoundaryDelim(s string, idx int) (delimLen int, pauseMs int, ok bool) {
	ch := s[idx]
	switch ch {
	case ',', ';':
		if idx+1 == len(s) || s[idx+1] == ' ' || s[idx+1] == '\t' || s[idx+1] == '\n' {
			return 1, ttsCommaPauseMs, true
		}
		return 0, 0, false
	case '.', '?', '!':
		end := idx + 1
		for end < len(s) && (s[end] == '.' || s[end] == '?' || s[end] == '!') {
			end++
		}
		if end == len(s) || s[end] == ' ' || s[end] == '\t' || s[end] == '\n' {
			return end - idx, ttsPeriodPauseMs, true
		}
		return 0, 0, false
	default:
		return 0, 0, false
	}
}

// splitTTSClauses splits text only on punctuation followed by whitespace or end-of-string,
// keeping decimals (1.89), IP addresses (203.0.113.10), and domains intact.
func splitTTSClauses(text string, minWords int) []ttsClause {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	if minWords <= 0 {
		minWords = 6
	}

	raw := make([]ttsClause, 0, 8)
	start := 0
	for i := 0; i < len(trimmed); {
		if dLen, pauseMs, ok := isWordBoundaryDelim(trimmed, i); ok {
			seg := strings.TrimSpace(trimmed[start : i+dLen])
			if seg != "" {
				raw = append(raw, ttsClause{Text: seg, PauseMs: pauseMs})
			}
			i += dLen
			for i < len(trimmed) && (trimmed[i] == ' ' || trimmed[i] == '\t' || trimmed[i] == '\n') {
				i++
			}
			start = i
			continue
		}
		i++
	}
	if start < len(trimmed) {
		if tail := strings.TrimSpace(trimmed[start:]); tail != "" {
			raw = append(raw, ttsClause{Text: tail, PauseMs: 0})
		}
	}

	merged := make([]ttsClause, 0, len(raw))
	var buf string
	for _, c := range raw {
		combined := c.Text
		if buf != "" {
			combined = buf + " " + c.Text
		}
		isSentenceEnd := c.PauseMs == ttsPeriodPauseMs
		if len(strings.Fields(combined)) < minWords && !isSentenceEnd {
			buf = combined
		} else {
			merged = append(merged, ttsClause{Text: combined, PauseMs: c.PauseMs})
			buf = ""
		}
	}
	if buf != "" {
		if len(merged) > 0 {
			merged[len(merged)-1].Text = merged[len(merged)-1].Text + " " + buf
			merged[len(merged)-1].PauseMs = 0
		} else {
			merged = append(merged, ttsClause{Text: buf, PauseMs: 0})
		}
	}

	bounded := make([]ttsClause, 0, len(merged))
	for _, c := range merged {
		bounded = append(bounded, splitLongTTSClause(c, ttsMaxWords)...)
	}
	return bounded
}

func isTTSSplitConjunction(word string) bool {
	cleaned := strings.ToLower(strings.Trim(word, ",.;:!?\"'()"))
	switch cleaned {
	case "dengan", "dan", "yang", "dari", "untuk", "karena", "tapi", "tetapi", "lalu", "serta", "sedangkan", "sementara":
		return true
	default:
		return false
	}
}

// splitLongTTSClause keeps every clause within maxWords so compact Indonesian
// Pocket-TTS models stay intelligible instead of garbling long unpunctuated runs.
func splitLongTTSClause(c ttsClause, maxWords int) []ttsClause {
	words := strings.Fields(c.Text)
	if maxWords <= 0 || len(words) <= maxWords {
		return []ttsClause{c}
	}

	out := make([]ttsClause, 0, (len(words)+maxWords-1)/maxWords)
	for len(words) > maxWords {
		cut := maxWords
		for k := maxWords; k >= 5; k-- {
			if isTTSSplitConjunction(words[k]) {
				cut = k
				break
			}
		}
		if cut == maxWords && len(words)-cut < 3 && len(words)/2 >= 5 {
			cut = len(words) / 2
		}
		out = append(out, ttsClause{
			Text:    strings.Join(words[:cut], " "),
			PauseMs: ttsCommaPauseMs,
		})
		words = words[cut:]
	}
	out = append(out, ttsClause{
		Text:    strings.Join(words, " "),
		PauseMs: c.PauseMs,
	})
	return out
}

func applyFadeIn(pcm []float32, fadeSamples int) []float32 {
	if len(pcm) == 0 || fadeSamples <= 0 {
		return pcm
	}
	out := make([]float32, len(pcm))
	copy(out, pcm)
	n := fadeSamples
	if len(out) < n {
		n = len(out)
	}
	if n == 1 {
		out[0] = 0
		return out
	}
	for i := 0; i < n; i++ {
		out[i] *= float32(i) / float32(n-1)
	}
	return out
}

func applyFadeOut(pcm []float32, fadeSamples int) []float32 {
	if len(pcm) == 0 || fadeSamples <= 0 {
		return pcm
	}
	out := make([]float32, len(pcm))
	copy(out, pcm)
	n := fadeSamples
	if len(out) < n {
		n = len(out)
	}
	if n == 1 {
		out[len(out)-1] = 0
		return out
	}
	start := len(out) - n
	for i := 0; i < n; i++ {
		scale := 1.0 - float32(i)/float32(n-1)
		out[start+i] *= scale
	}
	return out
}

func float32ToPCM16LE(pcm []float32) []byte {
	out := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		if s > 1.0 {
			s = 1.0
		} else if s < -1.0 {
			s = -1.0
		}
		v := int16(math.Round(float64(s) * 32767.0))
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(v))
	}
	return out
}

func silencePCM16(sampleRate, durationMs int) []byte {
	if sampleRate <= 0 || durationMs <= 0 {
		return nil
	}
	samples := int(float64(sampleRate) * (float64(durationMs) / 1000.0))
	if samples <= 0 {
		return nil
	}
	return make([]byte, samples*2)
}

func encodeTTSBinaryFrame(streamID string, flags uint16, pcm []byte) []byte {
	return encodeStreamBinaryFrame(streamID, flags, pcm)
}

func bytesToFloat32LE(raw []byte) []float32 {
	n := len(raw) / 4
	if n == 0 {
		return nil
	}
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		bits := binary.LittleEndian.Uint32(raw[i*4 : i*4+4])
		out[i] = math.Float32frombits(bits)
	}
	return out
}

type ttsWorkerEvent struct {
	tag     byte
	payload []byte
}

type localTTSEngine struct {
	uvBin     string
	ttsConfig string
	ttsVoice  string
	ttsSteps  int

	mu               sync.Mutex
	stdinMu          sync.Mutex
	ready            bool
	sampleRate       int
	scriptPath       string
	stdin            io.WriteCloser
	cmd              *exec.Cmd
	activeJobID      string
	activeStreamID   string
	activeEventCh    chan ttsWorkerEvent
	activeCancel     context.CancelFunc
	cancelledStreams map[string]time.Time

	synthMu sync.Mutex
}

func newLocalTTSEngine(uvBin, ttsConfig, ttsVoice string, ttsSteps int) *localTTSEngine {
	if ttsSteps <= 0 {
		ttsSteps = 1
	}
	return &localTTSEngine{
		uvBin:            uvBin,
		ttsConfig:        ttsConfig,
		ttsVoice:         ttsVoice,
		ttsSteps:         ttsSteps,
		cancelledStreams: make(map[string]time.Time),
	}
}

func (e *localTTSEngine) Status() (bool, int) {
	if e == nil {
		return false, 0
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.ready, e.sampleRate
}

func (e *localTTSEngine) StartAsync(ctx context.Context, onReady func(sampleRate int)) {
	go func() {
		if _, err := os.Stat(e.uvBin); err != nil {
			log.Printf("[opsdeck-tts] uv binary not found at %s; local TTS disabled (%v)", e.uvBin, err)
			return
		}
		if _, err := os.Stat(e.ttsVoice); err != nil {
			log.Printf("[opsdeck-tts] voice WAV not found at %s; local TTS disabled (%v)", e.ttsVoice, err)
			return
		}

		f, err := os.CreateTemp("", "opsdeck-tts-worker-*.py")
		if err != nil {
			log.Printf("[opsdeck-tts] failed to write worker script: %v", err)
			return
		}
		scriptPath := f.Name()
		_, werr := f.WriteString(ttsWorkerScript)
		_ = f.Close()
		if werr != nil {
			_ = os.Remove(scriptPath)
			log.Printf("[opsdeck-tts] failed to populate worker script: %v", werr)
			return
		}

		e.mu.Lock()
		e.scriptPath = scriptPath
		e.mu.Unlock()

		// Try cached offline uv run first so startup is instant, then online uv run if needed.
		for _, offline := range []bool{true, false} {
			if ctx.Err() != nil {
				return
			}
			sr, err := e.runWorkerProcess(ctx, scriptPath, offline, onReady)
			if err == nil {
				log.Printf("[opsdeck-tts] worker exited cleanly (sampleRate=%d)", sr)
				return
			}
			log.Printf("[opsdeck-tts] worker (offline=%v) ended: %v", offline, err)
			if sr > 0 || ctx.Err() != nil {
				return
			}
		}
	}()
}

func (e *localTTSEngine) runWorkerProcess(ctx context.Context, scriptPath string, offline bool, onReady func(int)) (int, error) {
	args := []string{"run"}
	if offline {
		args = append(args, "--offline")
	}
	args = append(args, "--python", "3.11", "--with", "pocket-tts", "--with", "numpy", "python", "-u", scriptPath)

	cmd := exec.CommandContext(ctx, e.uvBin, args...)
	home, _ := os.UserHomeDir()
	if home == "" {
		home = os.Getenv("HOME")
	}
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"PATH="+home+"/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin",
		"TTS_CONFIG="+e.ttsConfig,
		"TTS_VOICE="+e.ttsVoice,
		fmt.Sprintf("TTS_STEPS=%d", e.ttsSteps),
	)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return 0, err
	}

	if err := cmd.Start(); err != nil {
		return 0, err
	}

	go func() {
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 0, 8192), 64*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" && (strings.Contains(line, "Error") || strings.Contains(line, "Traceback")) {
				log.Printf("[opsdeck-tts-py] %s", line)
			}
		}
	}()

	e.mu.Lock()
	e.stdin = stdin
	e.cmd = cmd
	e.mu.Unlock()

	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
		e.mu.Lock()
		if e.cmd == cmd {
			e.ready = false
			e.stdin = nil
			e.cmd = nil
			if e.activeEventCh != nil {
				close(e.activeEventCh)
				e.activeEventCh = nil
			}
		}
		e.mu.Unlock()
	}()

	sampleRate := 0
	hdr := make([]byte, 5)
	for {
		if _, err := io.ReadFull(stdout, hdr); err != nil {
			return sampleRate, err
		}
		tag := hdr[0]
		sz := binary.BigEndian.Uint32(hdr[1:5])
		if sz > 16<<20 {
			return sampleRate, fmt.Errorf("invalid worker frame size %d", sz)
		}
		var payload []byte
		if sz > 0 {
			payload = make([]byte, sz)
			if _, err := io.ReadFull(stdout, payload); err != nil {
				return sampleRate, err
			}
		}

		if tag == 'R' {
			var info struct {
				SampleRate int `json:"sample_rate"`
			}
			if err := json.Unmarshal(payload, &info); err == nil && info.SampleRate > 0 {
				sampleRate = info.SampleRate
				e.mu.Lock()
				e.ready = true
				e.sampleRate = sampleRate
				e.mu.Unlock()
				log.Printf("[opsdeck-tts] Pocket-TTS ready (sampleRate=%d)", sampleRate)
				if onReady != nil {
					go onReady(sampleRate)
				}
			}
			continue
		}

		e.mu.Lock()
		ch := e.activeEventCh
		e.mu.Unlock()
		if ch != nil {
			ch <- ttsWorkerEvent{tag: tag, payload: payload}
		}
	}
}

func (e *localTTSEngine) writeWorkerLine(payload any) error {
	e.mu.Lock()
	stdin := e.stdin
	e.mu.Unlock()
	if stdin == nil {
		return errors.New("TTS worker stdin unavailable")
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	e.stdinMu.Lock()
	_, werr := stdin.Write(append(b, '\n'))
	e.stdinMu.Unlock()
	return werr
}

func (e *localTTSEngine) Shutdown() {
	e.mu.Lock()
	stdin := e.stdin
	scriptPath := e.scriptPath
	e.scriptPath = ""
	e.mu.Unlock()

	if stdin != nil {
		e.stdinMu.Lock()
		_, _ = io.WriteString(stdin, "{\"cmd\":\"quit\"}\n")
		_ = stdin.Close()
		e.stdinMu.Unlock()
	}
	if scriptPath != "" {
		_ = os.Remove(scriptPath)
	}
}

func (e *localTTSEngine) Cancel(streamID string) {
	if e == nil || streamID == "" {
		return
	}
	e.mu.Lock()
	e.cancelledStreams[streamID] = time.Now()
	if len(e.cancelledStreams) > 64 {
		cutoff := time.Now().Add(-10 * time.Minute)
		for k, ts := range e.cancelledStreams {
			if ts.Before(cutoff) {
				delete(e.cancelledStreams, k)
			}
		}
	}
	activeJob := ""
	var cancelFn context.CancelFunc
	if e.activeStreamID == streamID {
		activeJob = e.activeJobID
		cancelFn = e.activeCancel
	}
	e.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	if activeJob != "" {
		_ = e.writeWorkerLine(map[string]string{"cmd": "cancel", "id": activeJob})
	}
}

func (e *localTTSEngine) isStreamCancelled(streamID string) bool {
	e.mu.Lock()
	_, cancelled := e.cancelledStreams[streamID]
	e.mu.Unlock()
	return cancelled
}

func (e *localTTSEngine) Synthesize(
	ctx context.Context,
	streamID string,
	seq int,
	text string,
	isFinal bool,
	emitPCM func(flags uint16, pcm []byte) error,
) error {
	if e.isStreamCancelled(streamID) || ctx.Err() != nil {
		return context.Canceled
	}

	e.synthMu.Lock()
	defer e.synthMu.Unlock()

	if e.isStreamCancelled(streamID) || ctx.Err() != nil {
		return context.Canceled
	}

	e.mu.Lock()
	ready := e.ready
	sampleRate := e.sampleRate
	stdin := e.stdin
	e.mu.Unlock()
	if !ready || stdin == nil || sampleRate <= 0 {
		return errors.New("Pocket-TTS worker is still warming up or offline")
	}

	cleaned := sanitizeTTSText(text)
	clauses := splitTTSClauses(cleaned, 6)
	if len(clauses) == 0 {
		if isFinal {
			return emitPCM(ttsFlagFinal, silencePCM16(sampleRate, 60))
		}
		return nil
	}

	fadeInSamples := int(float64(sampleRate) * (float64(ttsFadeInMs) / 1000.0))
	fadeOutSamples := int(float64(sampleRate) * (float64(ttsFadeOutMs) / 1000.0))

	for idx, clause := range clauses {
		if e.isStreamCancelled(streamID) || ctx.Err() != nil {
			return context.Canceled
		}
		isLastClause := idx == len(clauses)-1
		framesAfterEOS := 3
		if isFinal && isLastClause {
			framesAfterEOS = 4
		}
		jobID := fmt.Sprintf("%s_%d_%d", streamID, seq, idx)
		evCh := make(chan ttsWorkerEvent, 64)
		jobCtx, jobCancel := context.WithCancel(ctx)

		e.mu.Lock()
		e.activeStreamID = streamID
		e.activeJobID = jobID
		e.activeEventCh = evCh
		e.activeCancel = jobCancel
		e.mu.Unlock()

		if err := e.writeWorkerLine(map[string]any{
			"cmd":              "synth",
			"id":               jobID,
			"text":             clause.Text,
			"frames_after_eos": framesAfterEOS,
		}); err != nil {
			jobCancel()
			e.clearActiveJob()
			return err
		}

		var prevChunk []float32
		isFirst := true
		cancelled := false

	chunkLoop:
		for {
			select {
			case <-jobCtx.Done():
				_ = e.writeWorkerLine(map[string]string{"cmd": "cancel", "id": jobID})
				cancelled = true
				break chunkLoop
			case ev, ok := <-evCh:
				if !ok {
					jobCancel()
					e.clearActiveJob()
					return errors.New("TTS worker disconnected unexpectedly")
				}
				switch ev.tag {
				case 'C':
					if e.isStreamCancelled(streamID) {
						cancelled = true
						break chunkLoop
					}
					arr := bytesToFloat32LE(ev.payload)
					if len(arr) == 0 {
						continue
					}
					if isFirst {
						arr = applyFadeIn(arr, fadeInSamples)
						isFirst = false
					}
					if prevChunk != nil {
						if err := emitPCM(ttsFlagChunk, float32ToPCM16LE(prevChunk)); err != nil {
							jobCancel()
							e.clearActiveJob()
							return err
						}
					}
					prevChunk = arr
				case 'D':
					var done struct {
						ID        string `json:"id"`
						Cancelled bool   `json:"cancelled"`
					}
					_ = json.Unmarshal(ev.payload, &done)
					if done.Cancelled || e.isStreamCancelled(streamID) {
						cancelled = true
					}
					break chunkLoop
				case 'E':
					var errMsg struct {
						Error string `json:"error"`
					}
					_ = json.Unmarshal(ev.payload, &errMsg)
					jobCancel()
					e.clearActiveJob()
					return fmt.Errorf("pocket-tts error: %s", errMsg.Error)
				}
			}
		}

		jobCancel()
		e.clearActiveJob()
		if cancelled || e.isStreamCancelled(streamID) {
			return context.Canceled
		}

		if prevChunk != nil {
			faded := applyFadeOut(prevChunk, fadeOutSamples)
			flag := ttsFlagChunk
			pcm := float32ToPCM16LE(faded)
			if isFinal && isLastClause {
				tail := silencePCM16(sampleRate, ttsTailSilenceMs)
				pcm = append(pcm, tail...)
				flag = ttsFlagFinal
			}
			if err := emitPCM(flag, pcm); err != nil {
				return err
			}
		} else if isFinal && isLastClause {
			if err := emitPCM(ttsFlagFinal, silencePCM16(sampleRate, ttsTailSilenceMs)); err != nil {
				return err
			}
		}

		if !isLastClause && clause.PauseMs > 0 {
			if err := emitPCM(ttsFlagChunk, silencePCM16(sampleRate, clause.PauseMs)); err != nil {
				return err
			}
		} else if isLastClause && !isFinal && clause.PauseMs > 0 {
			if err := emitPCM(ttsFlagChunk, silencePCM16(sampleRate, clause.PauseMs)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *localTTSEngine) clearActiveJob() {
	e.mu.Lock()
	e.activeJobID = ""
	e.activeStreamID = ""
	e.activeEventCh = nil
	e.activeCancel = nil
	e.mu.Unlock()
}
