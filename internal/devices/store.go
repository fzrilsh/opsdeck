package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"opsdeck/internal/db"
)

type storedDevice struct {
	device    Device
	tokenHash string
}

type storedEnrollment struct {
	tokenHash string
	deviceID  string
	expiresAt time.Time
	usedAt    *time.Time
	createdAt time.Time
}

// Store manages registered OpsDeck devices, per-device bearer tokens, and single-use enrollment tokens.
// When pg is nil, it uses a thread-safe in-memory fallback (for tests or standalone mode without DATABASE_URL).
type Store struct {
	pg *db.DB

	mu         sync.RWMutex
	memDevices map[string]*storedDevice
	memEnroll  map[string]*storedEnrollment
	now        func() time.Time
}

// NewStore creates a device registry Store backed by pg (or in-memory if pg is nil).
func NewStore(pg *db.DB) *Store {
	return &Store{
		pg:         pg,
		memDevices: make(map[string]*storedDevice),
		memEnroll:  make(map[string]*storedEnrollment),
		now:        func() time.Time { return time.Now().UTC() },
	}
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneDevice(d Device) Device {
	d.Capabilities = cloneStringSlice(d.Capabilities)
	d.Tags = cloneStringSlice(d.Tags)
	if d.LastSeenAt != nil {
		t := *d.LastSeenAt
		d.LastSeenAt = &t
	}
	return d
}

// EnsureSeedDevices ensures the local hub device exists and optionally seeds legacy
// macbook and oppo-a58 devices with legacy_secret_allowed=true when OPSDECK_AGENT_SECRET is present.
func (s *Store) EnsureSeedDevices(ctx context.Context, hubID, hubLabel string, legacyAgentSecretPresent bool) error {
	cleanHubID := SanitizeDeviceID(hubID)
	if cleanHubID == "" {
		cleanHubID = "neolite"
	}
	cleanHubLabel := strings.TrimSpace(hubLabel)
	if cleanHubLabel == "" {
		cleanHubLabel = cleanHubID
	}

	hubAlert := true
	hubThreshold := DefaultDiskThresholdGB
	if err := s.ensureDeviceIfMissing(ctx, CreateDeviceInput{
		ID:              cleanHubID,
		Name:            cleanHubLabel,
		Kind:            KindServer,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		Transport:       TransportLocal,
		AlertOffline:    &hubAlert,
		DiskThresholdGB: &hubThreshold,
		Capabilities:    []string{"telemetry", "docker", "hostServices", "ports"},
	}); err != nil {
		return fmt.Errorf("seed hub device: %w", err)
	}

	if legacyAgentSecretPresent {
		macAlert := false
		if err := s.ensureDeviceIfMissing(ctx, CreateDeviceInput{
			ID:                  "macbook",
			Name:                "MacBook Pro",
			Kind:                KindWorkstation,
			OS:                  "darwin",
			Transport:           TransportWS,
			LegacySecretAllowed: true,
			AlertOffline:        &macAlert,
			DiskThresholdGB:     &hubThreshold,
		}); err != nil {
			return fmt.Errorf("seed legacy macbook: %w", err)
		}

		hpAlert := true
		if err := s.ensureDeviceIfMissing(ctx, CreateDeviceInput{
			ID:                  "oppo-a58",
			Name:                "OPPO A58 Standby",
			Kind:                KindStandby,
			OS:                  "android",
			Arch:                "arm64",
			Transport:           TransportWS,
			LegacySecretAllowed: true,
			AlertOffline:        &hpAlert,
			DiskThresholdGB:     &hubThreshold,
		}); err != nil {
			return fmt.Errorf("seed legacy oppo-a58: %w", err)
		}
	}

	return nil
}

func (s *Store) ensureDeviceIfMissing(ctx context.Context, in CreateDeviceInput) error {
	_, err := s.CreateDevice(ctx, in)
	if errors.Is(err, ErrDeviceExists) {
		return nil
	}
	return err
}

func normalizeCreateInput(in CreateDeviceInput) (Device, error) {
	id := SanitizeDeviceID(in.ID)
	if id == "" {
		return Device{}, ErrInvalidDeviceID
	}
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = KindWorkstation
	}
	if !ValidKind(kind) {
		return Device{}, ErrInvalidKind
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = id
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport != TransportLocal {
		transport = TransportWS
	}
	alertOffline := DefaultAlertOffline(kind)
	if in.AlertOffline != nil {
		alertOffline = *in.AlertOffline
	}
	diskThreshold := DefaultDiskThresholdGB
	if in.DiskThresholdGB != nil && *in.DiskThresholdGB >= 0 {
		diskThreshold = *in.DiskThresholdGB
	}
	return Device{
		ID:                  id,
		Name:                name,
		Kind:                kind,
		OS:                  strings.TrimSpace(in.OS),
		Arch:                strings.TrimSpace(in.Arch),
		Transport:           transport,
		LegacySecretAllowed: in.LegacySecretAllowed,
		Capabilities:        cloneStringSlice(in.Capabilities),
		Tags:                cloneStringSlice(in.Tags),
		AlertOffline:        alertOffline,
		DiskThresholdGB:     diskThreshold,
		Enabled:             true,
	}, nil
}

// CreateDevice registers a new device with default alert rules for its kind.
func (s *Store) CreateDevice(ctx context.Context, in CreateDeviceInput) (Device, error) {
	dev, err := normalizeCreateInput(in)
	if err != nil {
		return Device{}, err
	}
	now := s.now()
	dev.CreatedAt = now
	dev.UpdatedAt = now

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, exists := s.memDevices[dev.ID]; exists {
			return Device{}, ErrDeviceExists
		}
		s.memDevices[dev.ID] = &storedDevice{device: cloneDevice(dev)}
		return cloneDevice(dev), nil
	}

	capsJSON, _ := json.Marshal(dev.Capabilities)
	tagsJSON, _ := json.Marshal(dev.Tags)
	tag, err := s.pg.Pool().Exec(
		ctx,
		`INSERT INTO devices (
			id, name, kind, os, arch, transport, token_hash, legacy_secret_allowed,
			capabilities, tags, alert_offline, disk_threshold_gb, enabled, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, '', $7, $8::jsonb, $9::jsonb, $10, $11, TRUE, $12, $13)
		ON CONFLICT (id) DO NOTHING`,
		dev.ID, dev.Name, dev.Kind, dev.OS, dev.Arch, dev.Transport, dev.LegacySecretAllowed,
		string(capsJSON), string(tagsJSON), dev.AlertOffline, dev.DiskThresholdGB, now, now,
	)
	if err != nil {
		return Device{}, err
	}
	if tag.RowsAffected() == 0 {
		return Device{}, ErrDeviceExists
	}
	return dev, nil
}

func scanPGDevice(row interface{ Scan(dest ...any) error }) (storedDevice, error) {
	var sd storedDevice
	var capsRaw, tagsRaw []byte
	var lastSeen *time.Time
	err := row.Scan(
		&sd.device.ID,
		&sd.device.Name,
		&sd.device.Kind,
		&sd.device.OS,
		&sd.device.Arch,
		&sd.device.Transport,
		&sd.tokenHash,
		&sd.device.LegacySecretAllowed,
		&capsRaw,
		&tagsRaw,
		&sd.device.AlertOffline,
		&sd.device.DiskThresholdGB,
		&sd.device.Enabled,
		&lastSeen,
		&sd.device.CreatedAt,
		&sd.device.UpdatedAt,
	)
	if err != nil {
		return storedDevice{}, err
	}
	sd.device.HasToken = sd.tokenHash != ""
	sd.device.Capabilities = []string{}
	if len(capsRaw) > 0 {
		_ = json.Unmarshal(capsRaw, &sd.device.Capabilities)
		if sd.device.Capabilities == nil {
			sd.device.Capabilities = []string{}
		}
	}
	sd.device.Tags = []string{}
	if len(tagsRaw) > 0 {
		_ = json.Unmarshal(tagsRaw, &sd.device.Tags)
		if sd.device.Tags == nil {
			sd.device.Tags = []string{}
		}
	}
	sd.device.LastSeenAt = lastSeen
	return sd, nil
}

func (s *Store) getStoredDevice(ctx context.Context, id string) (storedDevice, error) {
	cleanID := SanitizeDeviceID(id)
	if cleanID == "" {
		return storedDevice{}, ErrDeviceNotFound
	}
	if s.pg == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return storedDevice{}, ErrDeviceNotFound
		}
		return storedDevice{device: cloneDevice(sd.device), tokenHash: sd.tokenHash}, nil
	}

	row := s.pg.Pool().QueryRow(
		ctx,
		`SELECT id, name, kind, os, arch, transport, token_hash, legacy_secret_allowed,
		        capabilities, tags, alert_offline, disk_threshold_gb, enabled, last_seen_at, created_at, updated_at
		 FROM devices WHERE id = $1`,
		cleanID,
	)
	sd, err := scanPGDevice(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedDevice{}, ErrDeviceNotFound
	}
	if err != nil {
		return storedDevice{}, err
	}
	return sd, nil
}

// GetDevice returns a single registered device by ID.
func (s *Store) GetDevice(ctx context.Context, id string) (Device, error) {
	sd, err := s.getStoredDevice(ctx, id)
	if err != nil {
		return Device{}, err
	}
	return sd.device, nil
}

// ListDevices returns all registered devices sorted with local hub first, then created_at/id.
func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	if s.pg == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		out := make([]Device, 0, len(s.memDevices))
		for _, sd := range s.memDevices {
			out = append(out, cloneDevice(sd.device))
		}
		sort.Slice(out, func(i, j int) bool {
			if (out[i].Transport == TransportLocal) != (out[j].Transport == TransportLocal) {
				return out[i].Transport == TransportLocal
			}
			if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
				return out[i].CreatedAt.Before(out[j].CreatedAt)
			}
			return out[i].ID < out[j].ID
		})
		return out, nil
	}

	rows, err := s.pg.Pool().Query(
		ctx,
		`SELECT id, name, kind, os, arch, transport, token_hash, legacy_secret_allowed,
		        capabilities, tags, alert_offline, disk_threshold_gb, enabled, last_seen_at, created_at, updated_at
		 FROM devices
		 ORDER BY (transport = 'local') DESC, created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Device, 0)
	for rows.Next() {
		sd, err := scanPGDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sd.device)
	}
	return out, rows.Err()
}

// UpdateDevice applies mutable fields (name, alertOffline, diskThresholdGB, enabled, tags, etc.) to a device.
func (s *Store) UpdateDevice(ctx context.Context, id string, patch DevicePatch) (Device, error) {
	cleanID := SanitizeDeviceID(id)
	if cleanID == "" {
		return Device{}, ErrDeviceNotFound
	}
	if patch.Kind != nil && !ValidKind(*patch.Kind) {
		return Device{}, ErrInvalidKind
	}

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return Device{}, ErrDeviceNotFound
		}
		applyDevicePatch(&sd.device, patch, s.now())
		return cloneDevice(sd.device), nil
	}

	sd, err := s.getStoredDevice(ctx, cleanID)
	if err != nil {
		return Device{}, err
	}
	applyDevicePatch(&sd.device, patch, s.now())
	capsJSON, _ := json.Marshal(sd.device.Capabilities)
	tagsJSON, _ := json.Marshal(sd.device.Tags)

	_, err = s.pg.Pool().Exec(
		ctx,
		`UPDATE devices
		 SET name = $2, kind = $3, os = $4, arch = $5,
		     capabilities = $6::jsonb, tags = $7::jsonb,
		     alert_offline = $8, disk_threshold_gb = $9, enabled = $10,
		     legacy_secret_allowed = $11, updated_at = $12
		 WHERE id = $1`,
		sd.device.ID, sd.device.Name, sd.device.Kind, sd.device.OS, sd.device.Arch,
		string(capsJSON), string(tagsJSON),
		sd.device.AlertOffline, sd.device.DiskThresholdGB, sd.device.Enabled,
		sd.device.LegacySecretAllowed, sd.device.UpdatedAt,
	)
	if err != nil {
		return Device{}, err
	}
	return sd.device, nil
}

func applyDevicePatch(d *Device, patch DevicePatch, now time.Time) {
	if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
		d.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.Kind != nil {
		d.Kind = strings.ToLower(strings.TrimSpace(*patch.Kind))
	}
	if patch.OS != nil {
		d.OS = strings.TrimSpace(*patch.OS)
	}
	if patch.Arch != nil {
		d.Arch = strings.TrimSpace(*patch.Arch)
	}
	if patch.Capabilities != nil {
		d.Capabilities = cloneStringSlice(*patch.Capabilities)
	}
	if patch.AlertOffline != nil {
		d.AlertOffline = *patch.AlertOffline
	}
	if patch.DiskThresholdGB != nil && *patch.DiskThresholdGB >= 0 {
		d.DiskThresholdGB = *patch.DiskThresholdGB
	}
	if patch.Enabled != nil {
		d.Enabled = *patch.Enabled
	}
	if patch.Tags != nil {
		d.Tags = cloneStringSlice(*patch.Tags)
	}
	if patch.LegacySecretAllowed != nil {
		d.LegacySecretAllowed = *patch.LegacySecretAllowed
	}
	d.UpdatedAt = now
}

// DeleteDevice removes a device from the registry, refusing deletion of the local hub device.
func (s *Store) DeleteDevice(ctx context.Context, id string) error {
	cleanID := SanitizeDeviceID(id)
	if cleanID == "" {
		return ErrDeviceNotFound
	}
	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return ErrDeviceNotFound
		}
		if sd.device.Transport == TransportLocal {
			return ErrCannotDeleteLocalHub
		}
		delete(s.memDevices, cleanID)
		for tok, en := range s.memEnroll {
			if en.deviceID == cleanID {
				delete(s.memEnroll, tok)
			}
		}
		return nil
	}

	sd, err := s.getStoredDevice(ctx, cleanID)
	if err != nil {
		return err
	}
	if sd.device.Transport == TransportLocal {
		return ErrCannotDeleteLocalHub
	}
	tag, err := s.pg.Pool().Exec(ctx, `DELETE FROM devices WHERE id = $1`, cleanID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

// TouchLastSeen updates last_seen_at and optional runtime metadata (os, arch, capabilities) when a device connects.
func (s *Store) TouchLastSeen(ctx context.Context, id, osName, arch string, capabilities []string) error {
	cleanID := SanitizeDeviceID(id)
	if cleanID == "" {
		return ErrDeviceNotFound
	}
	now := s.now()
	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return ErrDeviceNotFound
		}
		t := now
		sd.device.LastSeenAt = &t
		if strings.TrimSpace(osName) != "" {
			sd.device.OS = strings.TrimSpace(osName)
		}
		if strings.TrimSpace(arch) != "" {
			sd.device.Arch = strings.TrimSpace(arch)
		}
		if capabilities != nil {
			sd.device.Capabilities = cloneStringSlice(capabilities)
		}
		sd.device.UpdatedAt = now
		return nil
	}

	var capsArg *string
	if capabilities != nil {
		b, _ := json.Marshal(cloneStringSlice(capabilities))
		str := string(b)
		capsArg = &str
	}
	tag, err := s.pg.Pool().Exec(
		ctx,
		`UPDATE devices
		 SET last_seen_at = $2,
		     os = CASE WHEN $3 <> '' THEN $3 ELSE os END,
		     arch = CASE WHEN $4 <> '' THEN $4 ELSE arch END,
		     capabilities = COALESCE($5::jsonb, capabilities),
		     updated_at = $2
		 WHERE id = $1`,
		cleanID, now, strings.TrimSpace(osName), strings.TrimSpace(arch), capsArg,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

// RotateToken generates a new persistent per-device token, stores its SHA-256 hash, and returns the raw token.
func (s *Store) RotateToken(ctx context.Context, deviceID string) (string, error) {
	cleanID := SanitizeDeviceID(deviceID)
	if cleanID == "" {
		return "", ErrDeviceNotFound
	}
	raw, hash, err := GenerateToken()
	if err != nil {
		return "", err
	}
	now := s.now()

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return "", ErrDeviceNotFound
		}
		sd.tokenHash = hash
		sd.device.HasToken = true
		sd.device.UpdatedAt = now
		return raw, nil
	}

	tag, err := s.pg.Pool().Exec(
		ctx,
		`UPDATE devices SET token_hash = $2, updated_at = $3 WHERE id = $1`,
		cleanID, hash, now,
	)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "", ErrDeviceNotFound
	}
	return raw, nil
}

// RevokeToken clears a device's persistent token and disables legacy secret auth for that device.
func (s *Store) RevokeToken(ctx context.Context, deviceID string) error {
	cleanID := SanitizeDeviceID(deviceID)
	if cleanID == "" {
		return ErrDeviceNotFound
	}
	now := s.now()

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		sd, ok := s.memDevices[cleanID]
		if !ok {
			return ErrDeviceNotFound
		}
		sd.tokenHash = ""
		sd.device.HasToken = false
		sd.device.LegacySecretAllowed = false
		sd.device.UpdatedAt = now
		return nil
	}

	tag, err := s.pg.Pool().Exec(
		ctx,
		`UPDATE devices SET token_hash = '', legacy_secret_allowed = FALSE, updated_at = $2 WHERE id = $1`,
		cleanID, now,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrDeviceNotFound
	}
	return nil
}

// CreateEnrollmentToken creates a single-use enrollment token for deviceID with ttl (default 15m).
func (s *Store) CreateEnrollmentToken(ctx context.Context, deviceID string, ttl time.Duration) (EnrollmentToken, error) {
	cleanID := SanitizeDeviceID(deviceID)
	if cleanID == "" {
		return EnrollmentToken{}, ErrDeviceNotFound
	}
	if ttl <= 0 {
		ttl = DefaultEnrollmentTTL
	}
	raw, hash, err := GenerateToken()
	if err != nil {
		return EnrollmentToken{}, err
	}
	now := s.now()
	expiresAt := now.Add(ttl)

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if _, ok := s.memDevices[cleanID]; !ok {
			return EnrollmentToken{}, ErrDeviceNotFound
		}
		s.memEnroll[hash] = &storedEnrollment{
			tokenHash: hash,
			deviceID:  cleanID,
			expiresAt: expiresAt,
			createdAt: now,
		}
		return EnrollmentToken{
			Token:     raw,
			DeviceID:  cleanID,
			ExpiresAt: expiresAt,
		}, nil
	}

	if _, err := s.GetDevice(ctx, cleanID); err != nil {
		return EnrollmentToken{}, err
	}
	_, err = s.pg.Pool().Exec(
		ctx,
		`INSERT INTO device_enrollment_tokens (token_hash, device_id, expires_at, created_at)
		 VALUES ($1, $2, $3, $4)`,
		hash, cleanID, expiresAt, now,
	)
	if err != nil {
		return EnrollmentToken{}, err
	}
	return EnrollmentToken{
		Token:     raw,
		DeviceID:  cleanID,
		ExpiresAt: expiresAt,
	}, nil
}

// ExchangeEnrollmentToken consumes a single-use enrollment token, rotates the device's
// persistent token, disables legacy shared secret fallback, and returns the new token and device.
func (s *Store) ExchangeEnrollmentToken(ctx context.Context, rawEnrollToken string) (ExchangeResult, error) {
	enrollHash := HashToken(rawEnrollToken)
	if enrollHash == "" {
		return ExchangeResult{}, ErrInvalidToken
	}
	devRaw, devHash, err := GenerateToken()
	if err != nil {
		return ExchangeResult{}, err
	}
	now := s.now()

	if s.pg == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		en, ok := s.memEnroll[enrollHash]
		if !ok {
			return ExchangeResult{}, ErrInvalidToken
		}
		if en.usedAt != nil {
			return ExchangeResult{}, ErrEnrollmentUsed
		}
		if now.After(en.expiresAt) {
			return ExchangeResult{}, ErrEnrollmentExpired
		}
		sd, ok := s.memDevices[en.deviceID]
		if !ok {
			return ExchangeResult{}, ErrDeviceNotFound
		}
		if !sd.device.Enabled {
			return ExchangeResult{}, ErrDeviceDisabled
		}
		used := now
		en.usedAt = &used
		sd.tokenHash = devHash
		sd.device.HasToken = true
		sd.device.LegacySecretAllowed = false
		sd.device.UpdatedAt = now
		return ExchangeResult{
			Device: cloneDevice(sd.device),
			Token:  devRaw,
		}, nil
	}

	tx, err := s.pg.Pool().Begin(ctx)
	if err != nil {
		return ExchangeResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var deviceID string
	var expiresAt time.Time
	var usedAt *time.Time
	err = tx.QueryRow(
		ctx,
		`SELECT device_id, expires_at, used_at
		 FROM device_enrollment_tokens
		 WHERE token_hash = $1
		 FOR UPDATE`,
		enrollHash,
	).Scan(&deviceID, &expiresAt, &usedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ExchangeResult{}, ErrInvalidToken
	}
	if err != nil {
		return ExchangeResult{}, err
	}
	if usedAt != nil {
		return ExchangeResult{}, ErrEnrollmentUsed
	}
	if now.After(expiresAt) {
		return ExchangeResult{}, ErrEnrollmentExpired
	}

	var enabled bool
	err = tx.QueryRow(ctx, `SELECT enabled FROM devices WHERE id = $1 FOR UPDATE`, deviceID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return ExchangeResult{}, ErrDeviceNotFound
	}
	if err != nil {
		return ExchangeResult{}, err
	}
	if !enabled {
		return ExchangeResult{}, ErrDeviceDisabled
	}

	if _, err := tx.Exec(ctx, `UPDATE device_enrollment_tokens SET used_at = $2 WHERE token_hash = $1`, enrollHash, now); err != nil {
		return ExchangeResult{}, err
	}
	row := tx.QueryRow(
		ctx,
		`UPDATE devices
		 SET token_hash = $2, legacy_secret_allowed = FALSE, updated_at = $3
		 WHERE id = $1
		 RETURNING id, name, kind, os, arch, transport, token_hash, legacy_secret_allowed,
		           capabilities, tags, alert_offline, disk_threshold_gb, enabled, last_seen_at, created_at, updated_at`,
		deviceID, devHash, now,
	)
	sd, err := scanPGDevice(row)
	if err != nil {
		return ExchangeResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ExchangeResult{}, err
	}
	return ExchangeResult{
		Device: sd.device,
		Token:  devRaw,
	}, nil
}

// VerifyDeviceToken validates bearerToken against the device's per-device token hash
// (or legacySecret if legacy_secret_allowed is true for that device).
func (s *Store) VerifyDeviceToken(ctx context.Context, deviceID, bearerToken, legacySecret string) (bool, error) {
	_, err := s.AuthenticateDevice(ctx, deviceID, bearerToken, legacySecret)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrDeviceNotFound) {
		return false, nil
	}
	return false, err
}

// AuthenticateDevice verifies the device's credentials and returns the Device record if valid and enabled.
func (s *Store) AuthenticateDevice(ctx context.Context, deviceID, bearerToken, legacySecret string) (Device, error) {
	sd, err := s.getStoredDevice(ctx, deviceID)
	if err != nil {
		return Device{}, err
	}
	if !sd.device.Enabled {
		return Device{}, ErrDeviceDisabled
	}
	tok := strings.TrimSpace(bearerToken)
	if tok == "" {
		return Device{}, ErrInvalidToken
	}
	if sd.tokenHash != "" && ConstantTimeHashEqual(HashToken(tok), sd.tokenHash) {
		return sd.device, nil
	}
	leg := strings.TrimSpace(legacySecret)
	if sd.device.LegacySecretAllowed && leg != "" && ConstantTimeHashEqual(tok, leg) {
		return sd.device, nil
	}
	return Device{}, ErrInvalidToken
}
