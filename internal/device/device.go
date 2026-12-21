// Derived from Aragonite Alexandria Server internal/boox/{service,config,identity}.go, Apache-2.0.
// Package device implements the tablet-facing API: enrollment, the account
// endpoints, OSS object storage and the authenticated BLIP sync endpoint.
package device

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type Device struct {
	bun.BaseModel     `bun:"table:devices,alias:d"`
	ID                string `bun:",pk"`
	UserID            string
	Name, Model, Mac  string
	TokenHash         string `bun:",nullzero"`
	IdentityHint      string
	Account           string
	LoginHash         string
	CompanionHash     string
	BearerHash        string `bun:",nullzero"`
	BearerExpires     int64  `bun:",nullzero"`
	InstallationID    string `bun:",nullzero"`
	RequestedChannels string
	CreatedAt         int64
	LastSeenAt        int64
}

type EnrollmentCode struct {
	bun.BaseModel `bun:"table:enrollment_codes"`
	CodeHash      string `bun:",pk"`
	UserID        string
	ExpiresAt     int64
	UsedAt        int64  `bun:",nullzero"`
	DeviceID      string `bun:",nullzero"` // the tablet that redeemed it
	OpenedAt      int64  `bun:",nullzero"` // first visit to its /p/ page
}

type Grant struct {
	bun.BaseModel `bun:"table:device_grants"`
	ID            string `bun:",pk"`
	DeviceID      string
	Kind          string
	Secret        string
	SecurityToken string
	ExpiresAt     int64
}

var ErrAuth = errors.New("invalid device capability")

// errUIDTaken reports a well-formed native UID another Floox user already owns.
var errUIDTaken = errors.New("native identity already owned")

// TokenHash stores only the digest of long-lived capabilities.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// GeneratedUID is a per-user BOOX owner namespace of 24 lowercase hex chars.
func GeneratedUID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

type userRow struct {
	bun.BaseModel `bun:"table:users,alias:u"`
	ID            string `bun:",pk"`
	BooxUID       string `bun:",nullzero"`
}

// EnsureUID assigns the user a boox_uid once; the returned value is never empty.
func EnsureUID(ctx context.Context, db bun.IDB, userID string) (string, error) {
	return ensureUID(ctx, db, userID, "")
}

// ensureUID adopts prefer as the user's boox_uid when the user has none yet
// and no other user owns it; an empty prefer generates a fresh UID instead.
func ensureUID(ctx context.Context, db bun.IDB, userID, prefer string) (string, error) {
	uid, err := loadUID(ctx, db, userID)
	if err != nil {
		return "", err
	}
	if uid != "" {
		return uid, nil
	}
	if prefer != "" {
		owner, err := uidOwner(ctx, db, prefer)
		if err != nil {
			return "", err
		}
		if owner != "" {
			return "", errUIDTaken
		}
		result, err := db.NewUpdate().Model((*userRow)(nil)).
			Set("boox_uid = ?", prefer).
			Where("id = ? AND (boox_uid IS NULL OR boox_uid = '')", userID).
			Exec(ctx)
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n == 1 {
			return prefer, nil
		}
		// A concurrent enrollment of the same user won the assignment.
		return loadUID(ctx, db, userID)
	}
	for attempt := 0; attempt < 5; attempt++ {
		candidate := GeneratedUID()
		result, err := db.NewUpdate().Model((*userRow)(nil)).
			Set("boox_uid = ?", candidate).
			Where("id = ? AND (boox_uid IS NULL OR boox_uid = '')", userID).
			Exec(ctx)
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n == 1 {
			return candidate, nil
		}
		if uid, err = loadUID(ctx, db, userID); err != nil {
			return "", err
		}
		if uid != "" {
			return uid, nil
		}
	}
	return "", errors.New("device: could not allocate boox uid")
}

func loadUID(ctx context.Context, db bun.IDB, userID string) (string, error) {
	row := new(userRow)
	err := db.NewSelect().Model(row).Column("boox_uid").Where("id = ?", userID).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("device: unknown user")
	}
	return row.BooxUID, err
}

// uidOwner returns the user id that owns uid, or "" when it is free.
func uidOwner(ctx context.Context, db bun.IDB, uid string) (string, error) {
	row := new(userRow)
	err := db.NewSelect().Model(row).Column("id").Where("boox_uid = ?", uid).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return row.ID, err
}

// validNativeUID accepts exactly the account ID format Floox itself issues:
// 24 lowercase hex characters.
func validNativeUID(uid string) bool {
	if len(uid) != 24 {
		return false
	}
	for _, c := range uid {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Authenticate maps a tablet capability to its user and device. It is the hook
// other tablet-facing endpoints (outside this package) reuse.
func (s *Service) Authenticate(r *http.Request) (userID, deviceID string, ok bool) {
	if r.Header.Get("Authorization") != "" {
		d, err := s.auth(r.Context(), "native", nativeBearer(r.Header.Get("Authorization")))
		if err != nil {
			return "", "", false
		}
		return d.UserID, d.ID, true
	}
	mac := strings.ToLower(strings.TrimSpace(r.Header.Get("Mac")))
	if mac == "" || len(mac) > 200 {
		return "", "", false
	}
	// Some native endpoints send only the identity bound during sign-in. An
	// entry that signed out no longer speaks for it, so the tablet can move to
	// another account.
	var devices []Device
	err := s.DB.NewSelect().Model(&devices).Where("bearer_hash IS NOT NULL").
		Where("(mac = ? OR token_hash = ?)", mac, TokenHash(mac)).Limit(2).Scan(r.Context())
	if err != nil || len(devices) != 1 {
		return "", "", false
	}
	return devices[0].UserID, devices[0].ID, true
}

func fingerprintValue(r *http.Request) string {
	v := r.Header.Get("DeviceUniqueId")
	if v == "" {
		v = r.Header.Get("Mac")
	}
	return strings.ToLower(strings.TrimSpace(v))
}

// fingerprint is the storage-stable device binding ksync presents. An absent
// binding stays absent for requests that do not need it, as the SDK omits it.
func fingerprint(r *http.Request) (string, error) {
	v := fingerprintValue(r)
	if v == "" || len(v) > 200 {
		return "", ErrAuth
	}
	return TokenHash(v), nil
}

func (s *Service) auth(ctx context.Context, kind, capability string) (Device, error) {
	var d Device
	var err error
	switch kind {
	case "companion":
		err = s.DB.NewSelect().Model(&d).Where("companion_hash = ?", TokenHash(capability)).Limit(1).Scan(ctx)
	case "native", "refresh":
		query := s.DB.NewSelect().Model(&d).Where("bearer_hash = ?", TokenHash(capability)).Limit(1)
		if kind != "refresh" {
			query = query.Where("bearer_expires > ?", time.Now().UnixMilli())
		}
		err = query.Scan(ctx)
	default:
		return Device{}, ErrAuth
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrAuth
	}
	if err != nil {
		return Device{}, err
	}
	return d, nil
}

func bearer(header string) string {
	if strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}
	return ""
}

// nativeBearer also accepts the same capability without a scheme, which is how
// Onyx's storage SDK sends it. Companion APIs always require the scheme.
func nativeBearer(header string) string {
	if v := bearer(header); v != "" {
		return v
	}
	if len(header) != 43 {
		return ""
	}
	for _, c := range header {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return ""
		}
	}
	return header
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func nowMillis() int64 { return time.Now().UnixMilli() }
