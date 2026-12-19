package devices

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSeedDevicesAndAlertDefaults(t *testing.T) {
	ctx := context.Background()
	st := NewStore(nil)

	if err := st.EnsureSeedDevices(ctx, "My Hub", "Primary Server"); err != nil {
		t.Fatalf("EnsureSeedDevices failed: %v", err)
	}

	hub, err := st.GetDevice(ctx, "my-hub")
	if err != nil {
		t.Fatalf("GetDevice hub failed: %v", err)
	}
	if hub.Transport != TransportLocal || hub.Kind != KindServer || !hub.AlertOffline || hub.DiskThresholdGB != 5.0 {
		t.Fatalf("unexpected hub device: %+v", hub)
	}

	// Hardcoded legacy devices must not be seeded automatically.
	if _, err := st.GetDevice(ctx, "macbook"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("expected macbook not to be auto-seeded, got %v", err)
	}
	if _, err := st.GetDevice(ctx, "oppo-a58"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("expected oppo-a58 not to be auto-seeded, got %v", err)
	}

	// Default fallback hub ID when empty.
	emptyStore := NewStore(nil)
	if err := emptyStore.EnsureSeedDevices(ctx, "", ""); err != nil {
		t.Fatalf("EnsureSeedDevices with empty hubID failed: %v", err)
	}
	if _, err := emptyStore.GetDevice(ctx, "hub"); err != nil {
		t.Fatalf("expected fallback hub device id 'hub', got %v", err)
	}

	// Deleting a remote device and calling EnsureSeedDevices again must not resurrect it.
	if _, err := st.CreateDevice(ctx, CreateDeviceInput{ID: "oppo-a58", Name: "Standby Phone", Kind: KindStandby}); err != nil {
		t.Fatalf("CreateDevice oppo-a58 failed: %v", err)
	}
	if err := st.DeleteDevice(ctx, "oppo-a58"); err != nil {
		t.Fatalf("DeleteDevice oppo-a58 failed: %v", err)
	}
	if err := st.EnsureSeedDevices(ctx, "My Hub", "Primary Server"); err != nil {
		t.Fatalf("EnsureSeedDevices after delete failed: %v", err)
	}
	if _, err := st.GetDevice(ctx, "oppo-a58"); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("expected deleted oppo-a58 not to reappear after EnsureSeedDevices, got %v", err)
	}

	// Refusing deletion of local hub device
	if err := st.DeleteDevice(ctx, "my-hub"); !errors.Is(err, ErrCannotDeleteLocalHub) {
		t.Fatalf("expected ErrCannotDeleteLocalHub, got %v", err)
	}

	// Default alert rules on newly created devices
	ws, err := st.CreateDevice(ctx, CreateDeviceInput{ID: "win-pc", Name: "Windows PC", Kind: KindWorkstation})
	if err != nil {
		t.Fatalf("CreateDevice workstation failed: %v", err)
	}
	if ws.AlertOffline || ws.DiskThresholdGB != 5.0 {
		t.Fatalf("expected workstation alertOffline=false disk=5, got %+v", ws)
	}
	srv, err := st.CreateDevice(ctx, CreateDeviceInput{ID: "db-box", Name: "DB Box", Kind: KindServer})
	if err != nil {
		t.Fatalf("CreateDevice server failed: %v", err)
	}
	if !srv.AlertOffline || srv.DiskThresholdGB != 5.0 {
		t.Fatalf("expected server alertOffline=true disk=5, got %+v", srv)
	}
}

func TestTokenLifecycleAndEnrollmentExchange(t *testing.T) {
	ctx := context.Background()
	st := NewStore(nil)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }

	if err := st.EnsureSeedDevices(ctx, "neolite", "Neolite"); err != nil {
		t.Fatalf("seed failed: %v", err)
	}
	if _, err := st.CreateDevice(ctx, CreateDeviceInput{
		ID:                  "macbook",
		Name:                "MacBook Pro",
		Kind:                KindWorkstation,
		OS:                  "darwin",
		Transport:           TransportWS,
		LegacySecretAllowed: true,
	}); err != nil {
		t.Fatalf("create macbook failed: %v", err)
	}

	// Legacy secret works for seeded macbook
	ok, err := st.VerifyDeviceToken(ctx, "macbook", "legacy-secret-123", "legacy-secret-123")
	if err != nil || !ok {
		t.Fatalf("expected legacy secret to verify, ok=%v err=%v", ok, err)
	}
	bad, err := st.VerifyDeviceToken(ctx, "macbook", "wrong-secret", "legacy-secret-123")
	if err != nil || bad {
		t.Fatalf("expected wrong secret to fail, bad=%v err=%v", bad, err)
	}

	// Enrollment token single-use & exchange
	en, err := st.CreateEnrollmentToken(ctx, "macbook", 0)
	if err != nil {
		t.Fatalf("CreateEnrollmentToken failed: %v", err)
	}
	if en.ExpiresAt.Sub(now) != DefaultEnrollmentTTL {
		t.Fatalf("expected default 15m TTL, got %v", en.ExpiresAt.Sub(now))
	}

	res, err := st.ExchangeEnrollmentToken(ctx, en.Token)
	if err != nil {
		t.Fatalf("ExchangeEnrollmentToken failed: %v", err)
	}
	if res.Token == "" || !res.Device.HasToken || res.Device.LegacySecretAllowed {
		t.Fatalf("unexpected exchange result: %+v", res)
	}

	// Second exchange of same enrollment token must fail
	if _, err := st.ExchangeEnrollmentToken(ctx, en.Token); !errors.Is(err, ErrEnrollmentUsed) {
		t.Fatalf("expected ErrEnrollmentUsed, got %v", err)
	}

	// Per-device token verifies; legacy secret no longer works after enrollment exchange
	if ok, err := st.VerifyDeviceToken(ctx, "macbook", res.Token, "legacy-secret-123"); err != nil || !ok {
		t.Fatalf("expected new per-device token to verify, ok=%v err=%v", ok, err)
	}
	if ok, err := st.VerifyDeviceToken(ctx, "macbook", "legacy-secret-123", "legacy-secret-123"); err != nil || ok {
		t.Fatalf("expected legacy secret to be disabled after enrollment exchange")
	}

	// Rotate invalidates old token
	rotated, err := st.RotateToken(ctx, "macbook")
	if err != nil {
		t.Fatalf("RotateToken failed: %v", err)
	}
	if ok, _ := st.VerifyDeviceToken(ctx, "macbook", res.Token, ""); ok {
		t.Fatal("expected pre-rotation token to stop verifying")
	}
	if ok, _ := st.VerifyDeviceToken(ctx, "macbook", rotated, ""); !ok {
		t.Fatal("expected rotated token to verify")
	}

	// Revoke invalidates rotated token
	if err := st.RevokeToken(ctx, "macbook"); err != nil {
		t.Fatalf("RevokeToken failed: %v", err)
	}
	if ok, _ := st.VerifyDeviceToken(ctx, "macbook", rotated, ""); ok {
		t.Fatal("expected revoked token to fail")
	}

	// Expired enrollment token
	enExp, err := st.CreateEnrollmentToken(ctx, "macbook", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateEnrollmentToken failed: %v", err)
	}
	now = now.Add(6 * time.Minute)
	if _, err := st.ExchangeEnrollmentToken(ctx, enExp.Token); !errors.Is(err, ErrEnrollmentExpired) {
		t.Fatalf("expected ErrEnrollmentExpired, got %v", err)
	}
}

func TestUpdateAndDisableDevice(t *testing.T) {
	ctx := context.Background()
	st := NewStore(nil)
	_, err := st.CreateDevice(ctx, CreateDeviceInput{ID: "linux-1", Name: "Worker 1", Kind: KindServer})
	if err != nil {
		t.Fatalf("CreateDevice failed: %v", err)
	}
	tok, err := st.RotateToken(ctx, "linux-1")
	if err != nil {
		t.Fatalf("RotateToken failed: %v", err)
	}

	newName := "Worker Prod"
	disabled := false
	thresh := 12.5
	tags := []string{"prod", "eu"}
	updated, err := st.UpdateDevice(ctx, "linux-1", DevicePatch{
		Name:            &newName,
		Enabled:         &disabled,
		DiskThresholdGB: &thresh,
		Tags:            &tags,
	})
	if err != nil {
		t.Fatalf("UpdateDevice failed: %v", err)
	}
	if updated.Name != "Worker Prod" || updated.Enabled || updated.DiskThresholdGB != 12.5 || len(updated.Tags) != 2 {
		t.Fatalf("unexpected updated device: %+v", updated)
	}

	ok, err := st.VerifyDeviceToken(ctx, "linux-1", tok, "")
	if ok || !errors.Is(err, ErrDeviceDisabled) {
		t.Fatalf("expected ErrDeviceDisabled for disabled device, ok=%v err=%v", ok, err)
	}
}
