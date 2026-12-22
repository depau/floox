// Derived from Aragonite Alexandria Server internal/boox/service.go, Apache-2.0.
package device

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// Human-entered enrollment codes are separate from long-lived native tokens.
const enrollmentAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

const (
	enrollmentTTL  = 30 * 60 * 1000 // milliseconds
	enrollmentSize = 8
)

func enrollmentCode() (string, error) {
	code := make([]byte, enrollmentSize)
	if _, err := randomSymbols(code, enrollmentAlphabet); err != nil {
		return "", err
	}
	return string(code), nil
}

func normalizeEnrollmentCode(code string) string {
	code = strings.TrimSpace(code)
	if len(code) == enrollmentSize {
		return strings.ToUpper(code)
	}
	return code
}

// IssueCode mints one pairing code bound to the user, valid 30 minutes.
func (s *Service) IssueCode(ctx context.Context, userID string) (string, error) {
	for range 5 {
		code, err := enrollmentCode()
		if err != nil {
			return "", err
		}
		result, err := s.DB.NewInsert().Model(&EnrollmentCode{
			CodeHash: TokenHash(code), UserID: userID, ExpiresAt: nowMillis() + enrollmentTTL,
		}).Ignore().Exec(ctx)
		if err != nil {
			return "", err
		}
		if n, _ := result.RowsAffected(); n == 1 {
			return code, nil
		}
	}
	return "", errors.New("device: could not allocate enrollment code")
}

type enrollInput struct {
	Code                   string `json:"code"`
	InstallationID         string `json:"installationId"`
	NativeDeviceID         string `json:"nativeDeviceId"`
	Model                  string `json:"model"`
	NativeUID              string `json:"nativeUid"`
	PreserveNativeIdentity bool   `json:"preserveNativeIdentity"`
}

var (
	errCodeUsed              = errors.New("enrollment code already used or expired")
	errIdentityMismatch      = errors.New("native identity mismatch")
	errInvalidEnrollmentCode = errors.New("invalid enrollment")
)

// enroll implements PowerSync's redeem call. An empty nativeUid never fails
// with 409: the user gets a generated boox_uid, whatever preserveNativeIdentity says.
// A user without another tablet adopts the tablet's own account ID, unless another
// user already owns it.
func (s *Service) enroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		reply(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	var input enrollInput
	if decode(r, &input) != nil || len(input.Code) > 128 || len(input.NativeDeviceID) > 200 || len(input.Model) > 100 {
		reply(w, 400, map[string]string{"error": "invalid enrollment"})
		return
	}
	input.Code = normalizeEnrollmentCode(input.Code)
	if _, err := uuid.Parse(input.InstallationID); err != nil {
		reply(w, 400, map[string]string{"error": "invalid installation"})
		return
	}
	if input.NativeUID != "" && !validNativeUID(input.NativeUID) {
		reply(w, 400, map[string]string{"error": "invalid native identity"})
		return
	}
	profile, err := s.redeem(r, input)
	if err != nil {
		switch {
		case errors.Is(err, errCodeUsed), errors.Is(err, ErrAuth):
			s.failure(w, "enroll", ErrAuth)
		// The code stays unused, so the tablet can enroll again without its
		// account ID and move its notes over. Not offered for a taken ID: those
		// notes belong to another user of this server.
		case errors.Is(err, errIdentityMismatch):
			reply(w, 409, map[string]any{"error": "native_identity_mismatch", "canMoveNotes": true})
		case errors.Is(err, errUIDTaken):
			reply(w, 409, map[string]string{"error": "native_identity_taken"})
		default:
			s.failure(w, "enroll", err)
		}
		return
	}
	reply(w, 200, profile)
}

func (s *Service) redeem(r *http.Request, input enrollInput) (map[string]any, error) {
	var profile map[string]any
	ctx := r.Context()
	err := s.DB.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		code := new(EnrollmentCode)
		err := tx.NewSelect().Model(code).Where("code_hash = ?", TokenHash(input.Code)).Limit(1).Scan(ctx)
		if err != nil || code.UsedAt != 0 || code.ExpiresAt < nowMillis() {
			return errCodeUsed
		}
		// The guarded update atomically consumes the code; a concurrent
		// redemption of the same code fails here.
		result, err := tx.NewUpdate().Model((*EnrollmentCode)(nil)).
			Set("used_at = ?", nowMillis()).
			Where("code_hash = ?", code.CodeHash).
			Where("used_at IS NULL OR used_at = 0").
			Where("expires_at > ?", nowMillis()).
			Exec(ctx)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return errCodeUsed
		}
		uid, err := ensureUID(ctx, tx, code.UserID, input.NativeUID)
		if err != nil {
			return err
		}
		if input.NativeUID != "" && input.NativeUID != uid {
			// The account may already have one from adding books on the web.
			if err = adoptUID(ctx, tx, code.UserID, uid, input.NativeUID, input.NativeDeviceID); err != nil {
				return err
			}
			uid = input.NativeUID
		}
		device, login, companion, err := upsertDevice(ctx, tx, code.UserID, input, uid)
		if err != nil {
			return err
		}
		if _, err = tx.NewUpdate().Model((*EnrollmentCode)(nil)).Set("device_id = ?", device.ID).
			Where("code_hash = ?", code.CodeHash).Exec(ctx); err != nil {
			return err
		}
		profile = map[string]any{
			"version": 1, "libraryId": device.UserID, "deviceId": device.ID, "nativeUid": uid,
			"companionToken": companion,
			"account":        map[string]string{"account": device.Account, "code": login},
			"cluster":        s.Cluster(uid),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return profile, nil
}

// upsertDevice re-enrolls a known installation (rotating its capabilities) or
// records a new device for the user.
func upsertDevice(ctx context.Context, tx bun.Tx, userID string, input enrollInput, uid string) (Device, string, string, error) {
	device := new(Device)
	err := tx.NewSelect().Model(device).Where("installation_id = ?", input.InstallationID).Limit(1).Scan(ctx)
	if err == nil && device.IdentityHint != "" && device.IdentityHint != TokenHash(input.NativeDeviceID) {
		return Device{}, "", "", ErrAuth
	}
	if err == nil && device.UserID != userID {
		// The tablet moves to another user, who gets an entry of their own.
		if _, err = tx.NewUpdate().Model((*Device)(nil)).Set("installation_id = NULL").Where("id = ?", device.ID).Exec(ctx); err != nil {
			return Device{}, "", "", err
		}
		err = sql.ErrNoRows
	}
	if err == nil {
		login, companion := token(), token()
		device.Model, device.Name = input.Model, DeviceName(input.Model)
		device.LoginHash, device.CompanionHash = TokenHash(login), TokenHash(companion)
		device.BearerHash, device.BearerExpires, device.TokenHash = "", 0, ""
		device.LastSeenAt = nowMillis()
		if _, err = tx.NewUpdate().Model(device).
			Column("model", "name", "login_hash", "companion_hash", "bearer_hash", "bearer_expires", "token_hash", "identity_hint", "last_seen_at").
			WherePK().Exec(ctx); err != nil {
			return Device{}, "", "", err
		}
		if _, err = tx.NewDelete().Model((*Grant)(nil)).Where("device_id = ?", device.ID).Exec(ctx); err != nil {
			return Device{}, "", "", err
		}
		return *device, login, companion, nil
	}
	login, companion := token(), token()
	device = &Device{
		ID: newID(), UserID: userID, Name: DeviceName(input.Model), Model: input.Model,
		Account:   "device-" + strings.ReplaceAll(newID(), "-", "") + "@floox.invalid",
		LoginHash: TokenHash(login), CompanionHash: TokenHash(companion),
		InstallationID: input.InstallationID, RequestedChannels: "[]",
		CreatedAt: nowMillis(), LastSeenAt: nowMillis(),
	}
	device.IdentityHint = TokenHash(input.NativeDeviceID)
	if _, err = tx.NewInsert().Model(device).Exec(ctx); err != nil {
		return Device{}, "", "", err
	}
	return *device, login, companion, nil
}

// DeviceName shows the model, or a generic label, in the devices list.
func DeviceName(model string) string {
	if model == "" {
		return "Tablet"
	}
	return model
}

// randomSymbols fills out with uniform draws from alphabet via rejection
// sampling, avoiding modulo bias without pulling in math/big.
func randomSymbols(out []byte, alphabet string) (int, error) {
	const maxByte = 255
	limit := maxByte - maxByte%len(alphabet)
	b := make([]byte, len(out)*2)
	n := 0
	for n < len(out) {
		if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
			return n, err
		}
		for _, v := range b {
			if int(v) >= limit {
				continue
			}
			out[n] = alphabet[int(v)%len(alphabet)]
			n++
			if n == len(out) {
				break
			}
		}
	}
	return n, nil
}
