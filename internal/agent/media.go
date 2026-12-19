package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxMediaBytes        = 4 << 20  // 4 MiB per screenshot
	maxUploadBytes       = 10 << 20 // 10 MiB per uploaded file
	maxAttachmentsPerMsg = 4
	maxInlineBinaryBytes = 8 << 20 // 8 MiB max for inline Gemini base64
	maxTextExtractChars  = 16000
	maxMediaFiles        = 120
)

var validMediaIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

type MediaAttachment struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	MimeType  string `json:"mimeType"`
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"sizeBytes,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	Caption   string `json:"caption,omitempty"`
}

type uploadedMeta struct {
	ID         string `json:"id"`
	Filename   string `json:"filename"`
	MimeType   string `json:"mimeType"`
	Kind       string `json:"kind"`
	SizeBytes  int64  `json:"sizeBytes"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	StorageExt string `json:"storageExt"`
}

type MediaStore struct {
	dir string
	mu  sync.Mutex
}

func NewMediaStore(dataDir string) *MediaStore {
	dir := filepath.Join(dataDir, "agent-media")
	_ = os.MkdirAll(dir, 0o700)
	return &MediaStore{dir: dir}
}

type rawMediaPayload struct {
	MimeType   string `json:"mimeType"`
	Filename   string `json:"filename"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Caption    string `json:"caption"`
	DataBase64 string `json:"dataBase64"`
}

func (m *MediaStore) SaveFromToolOutput(raw string) (string, *MediaAttachment, error) {
	if m == nil {
		return raw, nil, nil
	}
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return raw, nil, nil
	}
	var env struct {
		Media   *rawMediaPayload `json:"__opsdeck_media__"`
		Summary string           `json:"summary"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil || env.Media == nil {
		return raw, nil, nil
	}

	mimeType := strings.ToLower(strings.TrimSpace(env.Media.MimeType))
	var ext string
	switch mimeType {
	case "image/jpeg", "image/jpg":
		mimeType = "image/jpeg"
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	default:
		return "", nil, errors.New("unsupported screenshot media type")
	}

	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(env.Media.DataBase64))
	if err != nil {
		return "", nil, fmt.Errorf("invalid screenshot encoding: %w", err)
	}
	if len(data) == 0 || len(data) > maxMediaBytes {
		return "", nil, errors.New("screenshot payload empty or exceeds 4 MiB limit")
	}

	id := NewID("img")
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return "", nil, err
	}
	target := filepath.Join(m.dir, id+ext)
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return "", nil, err
	}
	m.pruneLocked()

	filename := strings.TrimSpace(env.Media.Filename)
	if filename == "" {
		filename = id + ext
	}
	att := &MediaAttachment{
		ID:        id,
		URL:       "/api/agent/media/" + id,
		MimeType:  mimeType,
		Filename:  filename,
		SizeBytes: int64(len(data)),
		Kind:      "image",
		Width:     env.Media.Width,
		Height:    env.Media.Height,
		Caption:   strings.TrimSpace(env.Media.Caption),
	}

	summary := strings.TrimSpace(env.Summary)
	if summary == "" {
		summary = "Screenshot captured cleanly."
	}
	cleaned := fmt.Sprintf("%s Image (%s, %dx%d, %d KB) saved (%s) and already attached automatically; do not output Markdown image syntax.", summary, mimeType, att.Width, att.Height, len(data)/1024, att.URL)
	return cleaned, att, nil
}

var uploadExtMime = map[string]string{
	".md":         "text/markdown",
	".txt":        "text/plain",
	".csv":        "text/csv",
	".tsv":        "text/tab-separated-values",
	".json":       "application/json",
	".yaml":       "application/x-yaml",
	".yml":        "application/x-yaml",
	".toml":       "text/plain",
	".xml":        "application/xml",
	".log":        "text/plain",
	".sql":        "text/plain",
	".sh":         "text/plain",
	".zsh":        "text/plain",
	".bash":       "text/plain",
	".go":         "text/plain",
	".ts":         "text/plain",
	".tsx":        "text/plain",
	".js":         "application/javascript",
	".jsx":        "text/plain",
	".py":         "text/plain",
	".rs":         "text/plain",
	".java":       "text/plain",
	".c":          "text/plain",
	".cpp":        "text/plain",
	".h":          "text/plain",
	".css":        "text/css",
	".html":       "text/html",
	".htm":        "text/html",
	".svg":        "image/svg+xml",
	".env":        "text/plain",
	".conf":       "text/plain",
	".ini":        "text/plain",
	".dockerfile": "text/plain",
	".pdf":        "application/pdf",
	".png":        "image/png",
	".jpg":        "image/jpeg",
	".jpeg":       "image/jpeg",
	".webp":       "image/webp",
	".gif":        "image/gif",
	".mp3":        "audio/mpeg",
	".wav":        "audio/wav",
	".m4a":        "audio/mp4",
	".ogg":        "audio/ogg",
	".webm":       "audio/webm",
	".pkt":        "application/octet-stream",
}

func sanitizeUploadFilename(name string) string {
	normalized := strings.ReplaceAll(name, "\\", "/")
	base := filepath.Base(normalized)
	if base == "." || base == "/" || base == ".." {
		base = ""
	}
	var b strings.Builder
	b.Grow(len(base))
	for _, r := range base {
		if r < 0x20 || r == 0x7f || r == '"' || r == '/' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" || clean == "." || clean == ".." {
		return "attachment"
	}
	if len(clean) > 180 {
		clean = clean[:180]
	}
	return clean
}

func baseMimeType(raw string) string {
	base := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.Index(base, ";"); idx != -1 {
		base = strings.TrimSpace(base[:idx])
	}
	return base
}

func isLikelyUTF8Text(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	for _, b := range sample {
		if b == 0 {
			return false
		}
	}
	return utf8.Valid(data)
}

func detectUploadMimeAndKind(filename, declaredMime string, data []byte) (string, string) {
	ext := strings.ToLower(filepath.Ext(filename))
	mimeType := ""
	if ext == "" && strings.EqualFold(filename, "Dockerfile") {
		mimeType = "text/plain"
	} else if ext != "" {
		mimeType = uploadExtMime[ext]
	}
	if mimeType == "" {
		detected := baseMimeType(http.DetectContentType(data))
		if detected != "" && detected != "application/octet-stream" {
			mimeType = detected
		} else if decl := baseMimeType(declaredMime); decl != "" && decl != "application/octet-stream" {
			mimeType = decl
		} else if isLikelyUTF8Text(data) {
			mimeType = "text/plain; charset=utf-8"
		} else {
			mimeType = "application/octet-stream"
		}
	} else if mimeType == "text/plain" || mimeType == "text/markdown" || mimeType == "text/csv" {
		if !isLikelyUTF8Text(data) {
			detected := baseMimeType(http.DetectContentType(data))
			if detected != "" {
				mimeType = detected
			} else {
				mimeType = "application/octet-stream"
			}
		}
	}

	base := baseMimeType(mimeType)
	var kind string
	switch base {
	case "image/jpeg", "image/jpg":
		mimeType = "image/jpeg"
		kind = "image"
	case "image/png", "image/webp", "image/gif":
		kind = "image"
	case "application/pdf":
		kind = "pdf"
	case "application/json", "application/xml", "application/javascript", "application/x-yaml", "image/svg+xml":
		kind = "text"
	default:
		switch {
		case strings.HasPrefix(base, "audio/"):
			kind = "audio"
		case strings.HasPrefix(base, "text/"):
			kind = "text"
		case ext != ".pkt" && isLikelyUTF8Text(data) && base == "application/octet-stream":
			mimeType = "text/plain; charset=utf-8"
			kind = "text"
		default:
			kind = "file"
		}
	}
	return mimeType, kind
}

func (m *MediaStore) SaveUploadedFile(filename, declaredMime string, data []byte) (*MediaAttachment, error) {
	if m == nil {
		return nil, errors.New("media store unavailable")
	}
	if len(data) == 0 {
		return nil, errors.New("uploaded file is empty")
	}
	if len(data) > maxUploadBytes {
		return nil, fmt.Errorf("file exceeds %d MiB limit", maxUploadBytes>>20)
	}

	cleanName := sanitizeUploadFilename(filename)
	mimeType, kind := detectUploadMimeAndKind(cleanName, declaredMime, data)

	var width, height int
	if kind == "image" {
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			width = cfg.Width
			height = cfg.Height
		}
	}

	id := NewID("att")
	meta := uploadedMeta{
		ID:         id,
		Filename:   cleanName,
		MimeType:   mimeType,
		Kind:       kind,
		SizeBytes:  int64(len(data)),
		Width:      width,
		Height:     height,
		StorageExt: ".data",
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	dataPath := filepath.Join(m.dir, id+meta.StorageExt)
	metaPath := filepath.Join(m.dir, id+".meta.json")
	if err := os.WriteFile(dataPath, data, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(metaPath, metaBytes, 0o600); err != nil {
		_ = os.Remove(dataPath)
		return nil, err
	}
	m.pruneLocked()

	return &MediaAttachment{
		ID:        id,
		URL:       "/api/agent/media/" + id,
		MimeType:  mimeType,
		Filename:  cleanName,
		SizeBytes: meta.SizeBytes,
		Kind:      kind,
		Width:     width,
		Height:    height,
	}, nil
}

func (m *MediaStore) ReadWithMeta(id string) ([]byte, MediaAttachment, error) {
	if m == nil {
		return nil, MediaAttachment{}, errors.New("media store unavailable")
	}
	id = strings.TrimSpace(id)
	if id == "" || !validMediaIDRe.MatchString(id) {
		return nil, MediaAttachment{}, errors.New("invalid media ID")
	}

	metaPath := filepath.Join(m.dir, id+".meta.json")
	if metaRaw, err := os.ReadFile(metaPath); err == nil {
		var meta uploadedMeta
		if uerr := json.Unmarshal(metaRaw, &meta); uerr == nil {
			ext := meta.StorageExt
			if ext == "" {
				ext = ".data"
			}
			data, derr := os.ReadFile(filepath.Join(m.dir, id+ext))
			if derr != nil {
				return nil, MediaAttachment{}, derr
			}
			att := MediaAttachment{
				ID:        id,
				URL:       "/api/agent/media/" + id,
				MimeType:  meta.MimeType,
				Filename:  meta.Filename,
				SizeBytes: meta.SizeBytes,
				Kind:      meta.Kind,
				Width:     meta.Width,
				Height:    meta.Height,
			}
			if att.SizeBytes == 0 {
				att.SizeBytes = int64(len(data))
			}
			return data, att, nil
		}
	}

	for _, item := range []struct {
		ext  string
		mime string
	}{
		{".jpg", "image/jpeg"},
		{".png", "image/png"},
	} {
		path := filepath.Join(m.dir, id+item.ext)
		data, err := os.ReadFile(path)
		if err == nil {
			return data, MediaAttachment{
				ID:        id,
				URL:       "/api/agent/media/" + id,
				MimeType:  item.mime,
				Filename:  id + item.ext,
				SizeBytes: int64(len(data)),
				Kind:      "image",
			}, nil
		}
	}
	return nil, MediaAttachment{}, os.ErrNotExist
}

func (m *MediaStore) Read(id string) ([]byte, string, error) {
	data, att, err := m.ReadWithMeta(id)
	if err != nil {
		return nil, "", err
	}
	return data, att.MimeType, nil
}

func (m *MediaStore) ResolveAttachments(ids []string) ([]MediaAttachment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(ids))
	out := make([]MediaAttachment, 0, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if len(out) >= maxAttachmentsPerMsg {
			return nil, fmt.Errorf("at most %d attachments are allowed per message", maxAttachmentsPerMsg)
		}
		_, att, err := m.ReadWithMeta(id)
		if err != nil {
			return nil, fmt.Errorf("attachment %q not found or invalid", id)
		}
		out = append(out, att)
	}
	return out, nil
}

func logicalMediaID(filename string) string {
	switch {
	case strings.HasSuffix(filename, ".meta.json"):
		return strings.TrimSuffix(filename, ".meta.json")
	case strings.HasSuffix(filename, ".data"):
		return strings.TrimSuffix(filename, ".data")
	case strings.HasSuffix(filename, ".jpg"):
		return strings.TrimSuffix(filename, ".jpg")
	case strings.HasSuffix(filename, ".png"):
		return strings.TrimSuffix(filename, ".png")
	default:
		return filename
	}
}

func (m *MediaStore) pruneLocked() {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	type itemGroup struct {
		modTime int64
		files   []string
	}
	groups := make(map[string]*itemGroup, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		id := logicalMediaID(e.Name())
		g, ok := groups[id]
		if !ok {
			g = &itemGroup{modTime: info.ModTime().UnixNano()}
			groups[id] = g
		} else if info.ModTime().UnixNano() > g.modTime {
			g.modTime = info.ModTime().UnixNano()
		}
		g.files = append(g.files, e.Name())
	}
	if len(groups) <= maxMediaFiles {
		return
	}
	sorted := make([]*itemGroup, 0, len(groups))
	for _, g := range groups {
		sorted = append(sorted, g)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].modTime < sorted[j].modTime
	})
	for i := 0; i < len(sorted)-maxMediaFiles; i++ {
		for _, name := range sorted[i].files {
			_ = os.Remove(filepath.Join(m.dir, name))
		}
	}
}
