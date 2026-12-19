package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"opsdeck/internal/db"
)

const vapidSettingKey = "vapid_keys"

type SubscriptionInput struct {
	Endpoint       string  `json:"endpoint"`
	ExpirationTime *int64  `json:"expirationTime"`
	Keys           SubKeys `json:"keys"`
}

type SubKeys struct {
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
}

type StoredSubscription struct {
	Endpoint       string  `json:"endpoint"`
	ExpirationTime *int64  `json:"expirationTime"`
	Keys           SubKeys `json:"keys"`
	UserAgent      string  `json:"userAgent,omitempty"`
	CreatedAt      string  `json:"createdAt"`
}

type VapidKeys struct {
	PublicKey  string `json:"publicKey"`
	PrivateKey string `json:"privateKey"`
}

type Payload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	URL   string `json:"url"`
}

type SendResult struct {
	Sent    int      `json:"sent"`
	Failed  int      `json:"failed"`
	Removed int      `json:"removed"`
	Errors  []string `json:"errors"`
}

type Manager struct {
	vapidFile string
	subsFile  string
	subject   string
	pg        *db.DB
	mu        sync.Mutex
	vapidKeys *VapidKeys
}

func NewManager(dataDir, subject string) *Manager {
	sub := strings.TrimSpace(subject)
	if sub == "" {
		sub = "admin@example.com"
	}
	// webpush-go prepends "mailto:" internally unless subscriber starts with "https:".
	if !strings.HasPrefix(sub, "https:") {
		sub = strings.TrimPrefix(sub, "mailto:")
	}
	var vapidFile, subsFile string
	if strings.TrimSpace(dataDir) != "" {
		vapidFile = filepath.Join(dataDir, "vapid.json")
		subsFile = filepath.Join(dataDir, "push-subscriptions.json")
	}
	return &Manager{
		vapidFile: vapidFile,
		subsFile:  subsFile,
		subject:   sub,
	}
}

// SetDB attaches a PostgreSQL *db.DB backend for VAPID keys and push subscriptions.
func (m *Manager) SetDB(pgDB *db.DB) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pg = pgDB
	if pgDB == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var k VapidKeys
	found, err := pgDB.GetSetting(ctx, vapidSettingKey, &k)
	if err != nil {
		return err
	}
	if found && k.PublicKey != "" && k.PrivateKey != "" {
		m.vapidKeys = &k
		return nil
	}

	if m.vapidFile != "" {
		if raw, err := os.ReadFile(m.vapidFile); err == nil {
			if json.Unmarshal(raw, &k) == nil && k.PublicKey != "" && k.PrivateKey != "" {
				m.vapidKeys = &k
				_ = pgDB.SetSetting(ctx, vapidSettingKey, k)
			}
		}
	}
	return nil
}

func (m *Manager) ensureVapidLocked() (VapidKeys, error) {
	if m.vapidKeys != nil {
		return *m.vapidKeys, nil
	}
	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var k VapidKeys
		found, err := m.pg.GetSetting(ctx, vapidSettingKey, &k)
		cancel()
		if err == nil && found && k.PublicKey != "" && k.PrivateKey != "" {
			m.vapidKeys = &k
			return k, nil
		}
	}
	if m.vapidFile != "" {
		if raw, err := os.ReadFile(m.vapidFile); err == nil {
			var k VapidKeys
			if json.Unmarshal(raw, &k) == nil && k.PublicKey != "" && k.PrivateKey != "" {
				m.vapidKeys = &k
				if m.pg != nil {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					_ = m.pg.SetSetting(ctx, vapidSettingKey, k)
					cancel()
				}
				return k, nil
			}
		}
	}
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		return VapidKeys{}, err
	}
	k := VapidKeys{PublicKey: pub, PrivateKey: priv}
	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := m.pg.SetSetting(ctx, vapidSettingKey, k)
		cancel()
		if err != nil {
			return VapidKeys{}, err
		}
	}
	if m.vapidFile != "" {
		if err := os.MkdirAll(filepath.Dir(m.vapidFile), 0o755); err != nil {
			if m.pg == nil {
				return VapidKeys{}, err
			}
		} else {
			data, _ := json.MarshalIndent(k, "", "  ")
			if err := os.WriteFile(m.vapidFile, data, 0o600); err != nil && m.pg == nil {
				return VapidKeys{}, err
			}
		}
	}
	m.vapidKeys = &k
	return k, nil
}

func (m *Manager) readSubsLocked() []StoredSubscription {
	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rows, err := m.pg.Pool().Query(
			ctx,
			`SELECT endpoint, p256dh, auth, expiration_time, user_agent, created_at
			 FROM push_subscriptions ORDER BY created_at ASC`,
		)
		if err != nil {
			return make([]StoredSubscription, 0)
		}
		defer rows.Close()
		out := make([]StoredSubscription, 0)
		for rows.Next() {
			var s StoredSubscription
			var createdAt time.Time
			if err := rows.Scan(&s.Endpoint, &s.Keys.P256dh, &s.Keys.Auth, &s.ExpirationTime, &s.UserAgent, &createdAt); err == nil {
				s.CreatedAt = createdAt.UTC().Format(time.RFC3339Nano)
				out = append(out, s)
			}
		}
		return out
	}

	if m.subsFile == "" {
		return make([]StoredSubscription, 0)
	}
	raw, err := os.ReadFile(m.subsFile)
	if err != nil {
		return make([]StoredSubscription, 0)
	}
	var subs []StoredSubscription
	if err := json.Unmarshal(raw, &subs); err != nil || subs == nil {
		return make([]StoredSubscription, 0)
	}
	return subs
}

func (m *Manager) writeSubsLocked(subs []StoredSubscription) error {
	if m.subsFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.subsFile), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(subs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.subsFile, data, 0o600)
}

func (m *Manager) GetPublicKey() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, err := m.ensureVapidLocked()
	return k.PublicKey, err
}

func (m *Manager) GetSubscriptionCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var n int
		if err := m.pg.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&n); err == nil {
			return n
		}
	}
	return len(m.readSubsLocked())
}

func (m *Manager) AddSubscription(sub SubscriptionInput, userAgent string) (int, error) {
	if sub.Endpoint == "" || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
		return 0, errors.New("invalid push subscription payload")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.ensureVapidLocked(); err != nil {
		return 0, err
	}

	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := m.pg.Pool().Exec(
			ctx,
			`INSERT INTO push_subscriptions (endpoint, p256dh, auth, expiration_time, user_agent, created_at)
			 VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (endpoint) DO UPDATE SET
				p256dh = excluded.p256dh,
				auth = excluded.auth,
				expiration_time = excluded.expiration_time,
				user_agent = excluded.user_agent,
				created_at = excluded.created_at`,
			sub.Endpoint, sub.Keys.P256dh, sub.Keys.Auth, sub.ExpirationTime, userAgent, time.Now().UTC(),
		)
		if err != nil {
			return 0, err
		}
		var count int
		if err := m.pg.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&count); err != nil {
			return 0, err
		}
		return count, nil
	}

	subs := m.readSubsLocked()
	filtered := make([]StoredSubscription, 0, len(subs)+1)
	for _, s := range subs {
		if s.Endpoint != sub.Endpoint {
			filtered = append(filtered, s)
		}
	}
	filtered = append(filtered, StoredSubscription{
		Endpoint:       sub.Endpoint,
		ExpirationTime: sub.ExpirationTime,
		Keys:           sub.Keys,
		UserAgent:      userAgent,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err := m.writeSubsLocked(filtered); err != nil {
		return 0, err
	}
	return len(filtered), nil
}

func (m *Manager) RemoveSubscription(endpoint string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pg != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := m.pg.Pool().Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = $1`, endpoint); err != nil {
			return 0, err
		}
		var count int
		if err := m.pg.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM push_subscriptions`).Scan(&count); err != nil {
			return 0, err
		}
		return count, nil
	}

	subs := m.readSubsLocked()
	filtered := make([]StoredSubscription, 0, len(subs))
	for _, s := range subs {
		if s.Endpoint != endpoint {
			filtered = append(filtered, s)
		}
	}
	if err := m.writeSubsLocked(filtered); err != nil {
		return 0, err
	}
	return len(filtered), nil
}

func (m *Manager) SendToAll(p Payload) (SendResult, error) {
	m.mu.Lock()
	keys, err := m.ensureVapidLocked()
	subs := m.readSubsLocked()
	m.mu.Unlock()
	if err != nil {
		return SendResult{Errors: []string{err.Error()}}, err
	}
	if len(subs) == 0 {
		return SendResult{Errors: make([]string, 0)}, nil
	}

	if p.URL == "" {
		p.URL = "/"
	}
	bodyBytes, _ := json.Marshal(p)

	var (
		wg         sync.WaitGroup
		resMu      sync.Mutex
		stale      = make(map[string]bool)
		errorsList = make([]string, 0)
		sent       int
		failed     int
	)

	for _, s := range subs {
		sub := s
		wg.Add(1)
		go func() {
			defer wg.Done()
			wpSub := &webpush.Subscription{
				Endpoint: sub.Endpoint,
				Keys: webpush.Keys{
					P256dh: sub.Keys.P256dh,
					Auth:   sub.Keys.Auth,
				},
			}
			resp, err := webpush.SendNotification(bodyBytes, wpSub, &webpush.Options{
				Subscriber:      m.subject,
				VAPIDPublicKey:  keys.PublicKey,
				VAPIDPrivateKey: keys.PrivateKey,
				TTL:             86400,
				Urgency:         webpush.UrgencyHigh,
			})
			if err != nil {
				resMu.Lock()
				failed++
				errorsList = append(errorsList, err.Error())
				resMu.Unlock()
				return
			}
			defer resp.Body.Close()

			if resp.StatusCode == 404 || resp.StatusCode == 410 {
				resMu.Lock()
				stale[sub.Endpoint] = true
				resMu.Unlock()
				return
			}
			if resp.StatusCode >= 400 {
				rb, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
				summary := fmt.Sprintf("HTTP %d", resp.StatusCode)
				if msg := strings.TrimSpace(string(rb)); msg != "" {
					summary += ": " + msg
				}
				resMu.Lock()
				failed++
				errorsList = append(errorsList, summary)
				resMu.Unlock()
				return
			}

			resMu.Lock()
			sent++
			resMu.Unlock()
		}()
	}
	wg.Wait()

	removed := 0
	if len(stale) > 0 {
		m.mu.Lock()
		if m.pg != nil {
			endpoints := make([]string, 0, len(stale))
			for ep := range stale {
				endpoints = append(endpoints, ep)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			tag, delErr := m.pg.Pool().Exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ANY($1)`, endpoints)
			cancel()
			if delErr == nil {
				removed = int(tag.RowsAffected())
			}
		} else {
			curr := m.readSubsLocked()
			kept := make([]StoredSubscription, 0, len(curr))
			for _, item := range curr {
				if stale[item.Endpoint] {
					removed++
				} else {
					kept = append(kept, item)
				}
			}
			_ = m.writeSubsLocked(kept)
		}
		m.mu.Unlock()
	}

	return SendResult{
		Sent:    sent,
		Failed:  failed,
		Removed: removed,
		Errors:  errorsList,
	}, nil
}
