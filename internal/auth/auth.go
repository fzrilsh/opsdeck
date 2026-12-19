package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"opsdeck/internal/db"
)

const (
	CookieName        = "opsdeck_session"
	SessionTTLSeconds = 30 * 24 * 60 * 60
	MaxAttempts       = 10
	RateWindow        = 5 * time.Minute
	pinAuthSettingKey = "pin_auth"
)

var (
	ErrInvalidCurrentPin = errors.New("current PIN is incorrect")
	ErrInvalidNewPin     = errors.New("new PIN must be 4 to 12 digits")
	ErrSamePin           = errors.New("new PIN must be different from current PIN")
	validPinRe           = regexp.MustCompile(`^[0-9]{4,12}$`)
)

type persistedAuthState struct {
	PinHash     string `json:"pinHash"`
	SessionSalt string `json:"sessionSalt"`
	UpdatedAt   string `json:"updatedAt"`
}

type attemptRecord struct {
	count   int
	resetAt time.Time
}

type Manager struct {
	pin           string
	pinHash       string
	sessionSecret string
	sessionSalt   string
	statePath     string
	pg            *db.DB
	mu            sync.Mutex
	attempts      map[string]*attemptRecord
}

func NewManager(pin, sessionSecret string) *Manager {
	return NewManagerWithDataDir(pin, sessionSecret, "")
}

func NewManagerWithDataDir(pin, sessionSecret, dataDir string) *Manager {
	if strings.TrimSpace(sessionSecret) == "" {
		sessionSecret = "opsdeck-fallback-secret"
	}
	var statePath string
	if strings.TrimSpace(dataDir) != "" {
		statePath = filepath.Join(strings.TrimSpace(dataDir), "auth-state.json")
	}
	m := &Manager{
		pin:           strings.TrimSpace(pin),
		sessionSecret: sessionSecret,
		statePath:     statePath,
		attempts:      make(map[string]*attemptRecord),
	}
	m.loadAuthState()
	return m
}

// SetDB attaches a PostgreSQL *db.DB backend for persistent PIN hash & session salt storage.
func (m *Manager) SetDB(pgDB *db.DB) error {
	m.mu.Lock()
	m.pg = pgDB
	if pgDB == nil {
		m.mu.Unlock()
		return nil
	}
	localHash := m.pinHash
	localSalt := m.sessionSalt
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var st persistedAuthState
	found, err := pgDB.GetSetting(ctx, pinAuthSettingKey, &st)
	if err != nil {
		return err
	}
	if found {
		m.mu.Lock()
		if strings.TrimSpace(st.PinHash) != "" {
			m.pinHash = strings.TrimSpace(st.PinHash)
		}
		if strings.TrimSpace(st.SessionSalt) != "" {
			m.sessionSalt = strings.TrimSpace(st.SessionSalt)
		}
		m.mu.Unlock()
		return nil
	}

	if localHash != "" || localSalt != "" {
		_ = pgDB.SetSetting(ctx, pinAuthSettingKey, persistedAuthState{
			PinHash:     localHash,
			SessionSalt: localSalt,
			UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
	}
	return nil
}

func (m *Manager) loadAuthState() {
	if m.statePath == "" {
		return
	}
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var st persistedAuthState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	if strings.TrimSpace(st.PinHash) != "" {
		m.pinHash = strings.TrimSpace(st.PinHash)
	}
	if strings.TrimSpace(st.SessionSalt) != "" {
		m.sessionSalt = strings.TrimSpace(st.SessionSalt)
	}
}

func (m *Manager) signingKey() []byte {
	m.mu.Lock()
	salt := m.sessionSalt
	m.mu.Unlock()
	if salt == "" {
		return []byte(m.sessionSecret)
	}
	return []byte(m.sessionSecret + ":" + salt)
}

func (m *Manager) signPayload(payload string) string {
	mac := hmac.New(sha256.New, m.signingKey())
	_, _ = mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) CreateSessionToken() (string, error) {
	exp := time.Now().Unix() + SessionTTLSeconds
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	nonce := hex.EncodeToString(buf)
	payload := strconv.FormatInt(exp, 10) + "." + nonce
	sig := m.signPayload(payload)
	return payload + "." + sig, nil
}

func (m *Manager) VerifySessionToken(token string) bool {
	if token == "" {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	expStr, nonce, sig := parts[0], parts[1], parts[2]
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp < time.Now().Unix() {
		return false
	}
	expected := m.signPayload(expStr + "." + nonce)
	if len(sig) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sig), []byte(expected)) == 1
}

func (m *Manager) VerifyPin(candidate string) bool {
	m.mu.Lock()
	pinHash := m.pinHash
	pin := m.pin
	m.mu.Unlock()

	if pinHash != "" {
		return bcrypt.CompareHashAndPassword([]byte(pinHash), []byte(candidate)) == nil
	}
	if pin == "" {
		return false
	}
	if len(candidate) != len(pin) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(pin)) == 1
}

func ValidateNewPin(pin string) error {
	if !validPinRe.MatchString(pin) {
		return ErrInvalidNewPin
	}
	return nil
}

func (m *Manager) ChangePin(currentPin, newPin string) error {
	currentPin = strings.TrimSpace(currentPin)
	newPin = strings.TrimSpace(newPin)
	if !m.VerifyPin(currentPin) {
		return ErrInvalidCurrentPin
	}
	if err := ValidateNewPin(newPin); err != nil {
		return err
	}
	if currentPin == newPin {
		return ErrSamePin
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPin), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	saltBuf := make([]byte, 16)
	if _, err := rand.Read(saltBuf); err != nil {
		return err
	}
	newSalt := hex.EncodeToString(saltBuf)

	state := persistedAuthState{
		PinHash:     string(hash),
		SessionSalt: newSalt,
		UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	m.mu.Lock()
	pg := m.pg
	statePath := m.statePath
	m.mu.Unlock()

	if pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := pg.SetSetting(ctx, pinAuthSettingKey, state)
		cancel()
		if err != nil {
			return err
		}
	}

	if statePath != "" {
		if err := os.MkdirAll(filepath.Dir(statePath), 0o755); err != nil {
			return err
		}
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		tmp := statePath + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, statePath); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.pinHash = string(hash)
	m.pin = ""
	m.sessionSalt = newSalt
	m.mu.Unlock()
	return nil
}

func (m *Manager) CheckRateLimit(ip string) (allowed bool, retryAfterSec int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	rec, ok := m.attempts[ip]
	if !ok || !rec.resetAt.After(now) {
		return true, 0
	}
	if rec.count >= MaxAttempts {
		sec := int(rec.resetAt.Sub(now).Seconds())
		if rec.resetAt.Sub(now)%time.Second > 0 {
			sec++
		}
		if sec < 1 {
			sec = 1
		}
		return false, sec
	}
	return true, 0
}

func (m *Manager) RecordFailedAttempt(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	rec, ok := m.attempts[ip]
	if !ok || !rec.resetAt.After(now) {
		m.attempts[ip] = &attemptRecord{
			count:   1,
			resetAt: now.Add(RateWindow),
		}
		return
	}
	rec.count++
}

func (m *Manager) ClearAttempts(ip string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.attempts, ip)
}

func ClientIP(r *http.Request) string {
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		return cf
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		first := strings.TrimSpace(strings.Split(xff, ",")[0])
		if first != "" {
			return first
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "unknown"
}

func SetSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   SessionTTLSeconds,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS,
	})
}

func ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (m *Manager) IsAuthenticated(r *http.Request) bool {
	cookie, err := r.Cookie(CookieName)
	if err != nil {
		return false
	}
	return m.VerifySessionToken(cookie.Value)
}

func (m *Manager) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !m.IsAuthenticated(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "Authentication required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
