package devices

import (
	"errors"
	"strings"
	"time"
)

const (
	KindWorkstation = "workstation"
	KindServer      = "server"
	KindStandby     = "standby"

	TransportLocal = "local"
	TransportWS    = "ws"

	DefaultDiskThresholdGB = 5.0
	DefaultEnrollmentTTL   = 15 * time.Minute
)

var (
	ErrDeviceNotFound       = errors.New("device not found")
	ErrDeviceExists         = errors.New("device already exists")
	ErrCannotDeleteLocalHub = errors.New("cannot delete local hub device")
	ErrInvalidDeviceID      = errors.New("invalid device ID")
	ErrInvalidKind          = errors.New("device kind must be workstation, server, or standby")
	ErrInvalidToken         = errors.New("invalid token")
	ErrEnrollmentExpired    = errors.New("enrollment token expired")
	ErrEnrollmentUsed       = errors.New("enrollment token already used")
	ErrDeviceDisabled       = errors.New("device is disabled")
)

type Device struct {
	ID                  string     `json:"id"`
	Name                string     `json:"name"`
	Kind                string     `json:"kind"`
	OS                  string     `json:"os"`
	Arch                string     `json:"arch"`
	Transport           string     `json:"transport"`
	HasToken            bool       `json:"hasToken"`
	LegacySecretAllowed bool       `json:"legacySecretAllowed"`
	Capabilities        []string   `json:"capabilities"`
	Tags                []string   `json:"tags"`
	AlertOffline        bool       `json:"alertOffline"`
	DiskThresholdGB     float64    `json:"diskThresholdGb"`
	Enabled             bool       `json:"enabled"`
	LastSeenAt          *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt           time.Time  `json:"createdAt"`
	UpdatedAt           time.Time  `json:"updatedAt"`
}

type CreateDeviceInput struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	Kind                string   `json:"kind"`
	OS                  string   `json:"os,omitempty"`
	Arch                string   `json:"arch,omitempty"`
	Transport           string   `json:"transport,omitempty"`
	LegacySecretAllowed bool     `json:"legacySecretAllowed,omitempty"`
	Capabilities        []string `json:"capabilities,omitempty"`
	Tags                []string `json:"tags,omitempty"`
	AlertOffline        *bool    `json:"alertOffline,omitempty"`
	DiskThresholdGB     *float64 `json:"diskThresholdGb,omitempty"`
}

type DevicePatch struct {
	Name                *string   `json:"name,omitempty"`
	Kind                *string   `json:"kind,omitempty"`
	OS                  *string   `json:"os,omitempty"`
	Arch                *string   `json:"arch,omitempty"`
	Capabilities        *[]string `json:"capabilities,omitempty"`
	AlertOffline        *bool     `json:"alertOffline,omitempty"`
	DiskThresholdGB     *float64  `json:"diskThresholdGb,omitempty"`
	Enabled             *bool     `json:"enabled,omitempty"`
	Tags                *[]string `json:"tags,omitempty"`
	LegacySecretAllowed *bool     `json:"legacySecretAllowed,omitempty"`
}

type EnrollmentToken struct {
	Token     string    `json:"token"`
	DeviceID  string    `json:"deviceId"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type ExchangeResult struct {
	Device Device `json:"device"`
	Token  string `json:"token"`
}

// ValidKind reports whether kind is one of workstation, server, or standby.
func ValidKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindWorkstation, KindServer, KindStandby:
		return true
	default:
		return false
	}
}

// DefaultAlertOffline returns true for server/standby devices and false for workstations.
func DefaultAlertOffline(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindServer, KindStandby:
		return true
	default:
		return false
	}
}

// SanitizeDeviceID normalizes a device identifier into a lowercase slug [a-z0-9_-].
func SanitizeDeviceID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	lastDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum || r == '_' {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 64 {
		out = strings.Trim(out[:64], "-_")
	}
	return out
}
