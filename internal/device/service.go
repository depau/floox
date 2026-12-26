// Derived from Aragonite Alexandria Server internal/boox/{service,core_features}.go, Apache-2.0.
package device

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/depau/floox/internal/blob"
	"github.com/depau/floox/internal/companion"
	"github.com/depau/floox/internal/web"
	"github.com/uptrace/bun"
)

type Service struct {
	ClusterConfig ClusterConfig
	DB            *bun.DB
	Objects       blob.Store
	Logger        *slog.Logger
	// Replicator serves the tablet's /boox-neocloud/_blipsync WebSocket for
	// the authenticated user.
	Replicator func(w http.ResponseWriter, r *http.Request, userID string)
	// CommitNotes tells the user's other tablets that notebooks are complete,
	// given the time of each one's newest file.
	CommitNotes func(ctx context.Context, userID string, notebooks map[string]int64) error
	// SignedIn runs after a tablet signed in as the user.
	SignedIn func(ctx context.Context, userID string)
	// Backups lists the user's note backups for the Devices page; nil hides them.
	Backups func(ctx context.Context, userID string, loc *time.Location) ([]Backup, error)
	// Books answers the companion's /device/books requests, already authenticated.
	Books func(w http.ResponseWriter, r *http.Request, userID string)
	// Statistics stores the reading events the companion sends to
	// /device/statistics, already authenticated; the Mac header is the tablet's.
	Statistics func(w http.ResponseWriter, r *http.Request, userID, deviceID string)
	// AttachmentGC sweeps the replicator's per-user attachment blobs
	// ("replicator/<user>/<digest>"); nil when no replicator runs, so the
	// sweep skips that prefix.
	AttachmentGC func(ctx context.Context, grace time.Duration) (int, error)

	// onUpload runs after every successful OSS object write; notes rendering
	// and book-upload ingestion subscribe to it.
	onUpload []func(ctx context.Context, userID, key string)
	// objectSource serves OSS GETs for keys with no stored object; milestone 6
	// streams external books from OPDS sources through it.
	objectSource func(ctx context.Context, userID, key string) (io.ReadCloser, int64, string, bool, error)
	// objectLister lists those keys too: ksync only offers a cloud book for
	// download when an OSS listing of its document prefix shows the file.
	objectLister func(ctx context.Context, userID, prefix, marker string, limit int) ([]ListedObject, error)

	server *web.Server
}

// OnUpload registers the post-OSS-write hook; it is called after the object
// row is committed, so subscribers can rely on the metadata being visible.
func (s *Service) OnUpload(fn func(ctx context.Context, userID, key string)) {
	s.onUpload = append(s.onUpload, fn)
}

// SetObjectSource registers a fallback reader for OSS GETs of keys that are
// not in the object store. The service closes the returned reader.
func (s *Service) SetObjectSource(fn func(ctx context.Context, userID, key string) (io.ReadCloser, int64, string, bool, error)) {
	s.objectSource = fn
}

// ListedObject is an OSS listing entry served by an object source.
type ListedObject struct {
	Key            string
	Size, Modified int64 // Modified in unix ms
	ETag           string
}

// SetObjectLister registers the listing counterpart of SetObjectSource: keys
// under prefix, after marker, in key order, at most limit.
func (s *Service) SetObjectLister(fn func(ctx context.Context, userID, prefix, marker string, limit int) ([]ListedObject, error)) {
	s.objectLister = fn
}

// Native account tokens live six months; devices refresh monthly.
const accountTTL = 180 * 24 * time.Hour

var errInvalidPublicURL = errors.New("device: public URL must be an http(s) origin")

func (s *Service) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// Owns reports whether a request belongs to the tablet API rather than the
// browser UI. It is consulted before web routing for path-prefix routes.
func (s *Service) Owns(r *http.Request) bool {
	p := r.URL.Path
	return p == "/api/v1/boox/enroll" ||
		strings.HasPrefix(p, "/api/v1/boox/device/") ||
		strings.HasPrefix(p, "/boox-neocloud") ||
		p == "/api/v2/service/core/feature" ||
		strings.HasPrefix(p, "/api/1/") ||
		strings.HasPrefix(p, "/api/v2/") ||
		strings.HasPrefix(p, "/api/users/") ||
		strings.HasPrefix(p, "/api/token/") ||
		strings.HasPrefix(p, "/api/config/") ||
		strings.HasPrefix(p, "/api/statistics/") ||
		strings.HasPrefix(p, "/api/devices/") ||
		strings.HasPrefix(p, "/api/notes/") ||
		// OSS requests address the bucket root or a key inside it and carry
		// the OSS Authorization scheme or a presigned query; the path itself
		// is arbitrary.
		IsOSS(r)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Service) failure(w http.ResponseWriter, operation string, err error) {
	s.logger().Error("device request failed", "operation", operation, "error", err)
	status := 503
	if errors.Is(err, ErrAuth) {
		status = 401
	}
	reply(w, status, map[string]any{"code": -1, "result_code": -1, "error": http.StatusText(status)})
}

func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, 65537))
	if err != nil || len(b) > 65536 {
		return errors.New("invalid request")
	}
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err = d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("extra request data")
	}
	return nil
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/v1/boox/enroll":
		s.enroll(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v1/boox/device/"):
		s.companion(w, r)
	case strings.HasPrefix(r.URL.Path, "/boox-neocloud"):
		s.blipsync(w, r)
	case IsOSS(r):
		s.oss(w, r)
	case r.URL.Path == "/api/v2/service/core/feature" && r.Method == http.MethodGet:
		coreFeatures(w)
	default:
		s.account(w, r)
	}
}

// coreFeatures answers the launcher's anonymous feature check; only
// SIM-capable tablets read the list, and missing keys disable those
// capabilities, so both are granted like Onyx does on SIM models.
func coreFeatures(w http.ResponseWriter) {
	reply(w, http.StatusOK, map[string]any{"result_code": 0, "message": "SUCCESS", "data": map[string]any{"list": []any{
		map[string]any{"key": "thirdPartySms", "config": map[string]any{}},
		map[string]any{"key": "thirdPartyPhoneCall", "config": map[string]any{}},
	}}})
}

func (s *Service) companion(w http.ResponseWriter, r *http.Request) {
	d, err := s.auth(r.Context(), "companion", bearer(r.Header.Get("Authorization")))
	if err != nil {
		s.failure(w, "companion", err)
		return
	}
	uid, err := EnsureUID(r.Context(), s.DB, d.UserID)
	if err != nil {
		s.failure(w, "companion", err)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/boox/device/endpoints":
		reply(w, 200, map[string]any{"version": 1, "libraryId": d.UserID, "nativeUid": uid, "cluster": s.Cluster(uid)})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/boox/device/status":
		if err := s.touch(r.Context(), d.ID); err != nil {
			s.failure(w, "status", err)
			return
		}
		reply(w, 200, map[string]any{"deviceId": d.ID, "source": "boox_native_couchbase", "summary": "Native transport is configured.", "application": "verified",
			"app": map[string]any{"code": companion.NeededCode()}})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/boox/device/notes":
		s.notes(w, r, d.UserID, uid)
	case s.Books != nil && (r.URL.Path == "/api/v1/boox/device/books" || strings.HasPrefix(r.URL.Path, "/api/v1/boox/device/books/")):
		s.Books(w, r, d.UserID)
	case s.Statistics != nil && r.Method == http.MethodPost && r.URL.Path == "/api/v1/boox/device/statistics":
		// Apps can't read the MAC, but it keeps the events apart by tablet
		// when the tablet is paired again.
		r.Header.Set("Mac", d.Mac)
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		s.Statistics(w, r, d.UserID, d.ID)
	default:
		reply(w, 501, map[string]any{"code": -1, "result_code": -1, "error": "unsupported companion operation"})
	}
}

// touch records that the tablet synced now.
func (s *Service) touch(ctx context.Context, deviceID string) error {
	_, err := s.DB.NewUpdate().Model((*Device)(nil)).Set("last_seen_at = ?", nowMillis()).Where("id = ?", deviceID).Exec(ctx)
	return err
}

// directReply marks data that must be sent as the response body itself.
type directReply struct{ body map[string]any }

// replaceStale drops the user's earlier entries for the tablet that just signed
// in as d, left by a previous pairing, and keeps their custom name and reading
// history. Other users' entries stay: the MAC is only what the client claims.
func replaceStale(ctx context.Context, tx bun.Tx, d Device, mac string) error {
	if mac == "" {
		return nil
	}
	var stale []Device
	if err := tx.NewSelect().Model(&stale).Where("user_id = ? AND mac = ? AND id <> ?", d.UserID, mac, d.ID).
		Order("created_at").Scan(ctx); err != nil {
		return err
	}
	for _, old := range stale {
		if old.Name != DeviceName(old.Model) && d.Name == DeviceName(d.Model) {
			if _, err := tx.NewUpdate().Model((*Device)(nil)).Set("name = ?", old.Name).Where("id = ?", d.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if _, err := tx.NewRaw("UPDATE reading_events SET device_id = ? WHERE user_id = ? AND device_id = ?", d.ID, d.UserID, old.ID).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*Device)(nil)).Where("id = ?", old.ID).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// account serves the native CloudAccountService and OnyxSyncService surface.
func (s *Service) account(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	for _, prefix := range []string{"/api/v2", "/api/1", "/api"} {
		p = strings.TrimPrefix(p, prefix)
	}
	if r.Method == http.MethodPost && (p == "/devices/action/state" || p == "/apks/batchQuery") ||
		r.Method == http.MethodPut && p == "/devices/lock/state" {
		// These SDK calls omit Authorization; their interceptors send the
		// same bound Mac identity accepted by the other tablet services.
		if _, _, ok := s.Authenticate(r); !ok {
			s.failure(w, "device state", ErrAuth)
			return
		}
		if p == "/apks/batchQuery" {
			// OTA consumes ProductResult directly, not the account envelope.
			reply(w, 200, map[string]any{"count": 0, "list": []any{}})
		} else {
			// A non-null empty DevicePushBean means no remote action.
			// Never echo the requested action: it could lock the tablet.
			reply(w, 200, map[string]any{"result_code": 0, "data": map[string]any{}})
		}
		return
	}
	f, err := fingerprint(r)
	if err != nil {
		if r.Method == http.MethodPost && (p == "/users/signin" || p == "/users/checkRegistrationStatus") {
			s.failure(w, "account", err)
			return
		}
		f = ""
	}
	var data any
	responseExpiry := time.Now().Add(accountTTL)
	switch {
	case r.Method == http.MethodPost && (p == "/users/signin" || p == "/users/checkRegistrationStatus"):
		r.Body = http.MaxBytesReader(w, r.Body, 65536)
		if r.ParseForm() != nil {
			reply(w, 400, map[string]string{"error": "invalid form"})
			return
		}
		d, derr := s.signin(r.Context(), r.PostForm.Get("account"), r.PostForm.Get("code"), f)
		if derr != nil {
			if p == "/users/checkRegistrationStatus" {
				// Registration status is about the account, not the code.
				derr = s.accountExists(r.Context(), r.PostForm.Get("account"))
			}
			if derr != nil {
				s.failure(w, "account", derr)
				return
			}
			data = map[string]bool{"isRegistered": true}
			break
		}
		if p == "/users/checkRegistrationStatus" {
			data = map[string]bool{"isRegistered": true}
			break
		}
		mac := strings.ToLower(strings.TrimSpace(r.Header.Get("Mac")))
		if len(mac) > 200 {
			reply(w, 400, map[string]string{"error": "invalid device identity"})
			return
		}
		if mac == "" {
			mac = d.Mac
		}
		t := token()
		uerr := s.DB.RunInTx(r.Context(), nil, func(ctx context.Context, tx bun.Tx) error {
			result, err := tx.NewUpdate().Model((*Device)(nil)).
				Set("mac = ?", mac).
				Set("token_hash = ?", f).
				Set("bearer_hash = ?", TokenHash(t)).
				Set("bearer_expires = ?", responseExpiry.UnixMilli()).
				Set("last_seen_at = ?", nowMillis()).
				Where("id = ?", d.ID).
				Where("token_hash IS NULL OR token_hash = ?", f).
				Exec(ctx)
			if err != nil {
				return err
			}
			if n, _ := result.RowsAffected(); n != 1 {
				return ErrAuth
			}
			return replaceStale(ctx, tx, d, mac)
		})
		if uerr != nil {
			s.failure(w, "account", uerr)
			return
		}
		if s.SignedIn != nil {
			s.SignedIn(r.Context(), d.UserID)
		}
		data = map[string]any{"token": t, "tokenExpiredAt": responseExpiry.Unix()}
	default:
		kind := "native"
		if r.Method == http.MethodGet && p == "/token/refresh" {
			kind = "refresh"
		}
		d, aerr := s.auth(r.Context(), kind, nativeBearer(r.Header.Get("Authorization")))
		if aerr != nil {
			s.failure(w, "account", aerr)
			return
		}
		uid, uerr := EnsureUID(r.Context(), s.DB, d.UserID)
		if uerr != nil {
			s.failure(w, "account", uerr)
			return
		}
		responseExpiry = time.UnixMilli(d.BearerExpires)
		used := s.storageUsed(r.Context(), d.UserID)
		data, err = s.accountEndpoint(r, p, uid, d, used, &responseExpiry)
	}
	if err == nil {
		if direct, ok := data.(directReply); ok {
			reply(w, 200, direct.body)
			return
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, errNoteVersion), errors.Is(err, errInvalidChannels), errors.Is(err, errInvalidShare):
			reply(w, 400, map[string]any{"code": -1, "result_code": -1, "error": err.Error()})
		case errors.Is(err, errSnapshotMissing), errors.Is(err, errShareMissing):
			reply(w, 404, map[string]any{"code": -1, "result_code": -1, "error": err.Error()})
		case errors.Is(err, errUnsupported):
			reply(w, 501, map[string]any{"code": -1, "result_code": -1, "error": "unsupported native service"})
		default:
			s.failure(w, "account", err)
		}
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": data, "tokenExpiredAt": responseExpiry.Unix()})
}

// accountEndpoint dispatches one authenticated native endpoint; storageStatus
// replies directly because its envelope is the status object itself.
func (s *Service) accountEndpoint(r *http.Request, p, uid string, d Device, used int64, responseExpiry *time.Time) (any, error) {
	var err error
	switch {
	case r.Method == http.MethodGet && p == "/users/me":
		return map[string]any{"id": 2000000001, "uid": uid, "name": "Floox", "nickname": "Floox", "email": d.Account, "parent": "", "storage_limit": int64(1 << 40), "storage_used": used}, nil
	case r.Method == http.MethodGet && p == "/token/refresh":
		t := nativeBearer(r.Header.Get("Authorization"))
		*responseExpiry = time.Now().Add(accountTTL)
		_, err = s.DB.NewUpdate().Model((*Device)(nil)).Set("bearer_expires = ?", responseExpiry.UnixMilli()).Where("id = ? AND bearer_hash = ?", d.ID, TokenHash(t)).Exec(r.Context())
		return map[string]any{"token": t, "tokenExpiredAt": responseExpiry.Unix()}, err
	case r.Method == http.MethodGet && p == "/users/syncToken":
		return s.session(r.Context(), d)
	case r.Method == http.MethodGet && p == "/config/stss":
		return s.sts(r.Context(), d)
	case r.Method == http.MethodPost && p == "/users/device":
		return map[string]any{}, nil
	case r.Method == http.MethodPost && p == "/devices/logout":
		if _, err = s.DB.NewDelete().Model((*Grant)(nil)).Where("device_id = ?", d.ID).Exec(r.Context()); err != nil {
			return nil, err
		}
		_, err = s.DB.NewUpdate().Model((*Device)(nil)).
			Set("bearer_hash = NULL").Set("bearer_expires = NULL").
			Where("id = ?", d.ID).Exec(r.Context())
		return map[string]any{}, err
	case r.Method == http.MethodPost && p == "/notes/version":
		var v struct {
			OssKey string `json:"ossKey"`
			MD5    string `json:"md5"`
		}
		if decode(r, &v) != nil || !strings.HasPrefix(v.OssKey, uid+"/note/") || strings.Contains(v.OssKey, "..") {
			return nil, errNoteVersion
		}
		held, serr := s.objectExists(r.Context(), d.UserID, v.OssKey)
		if serr != nil {
			return nil, serr
		}
		if !held {
			return nil, errSnapshotMissing
		}
		return map[string]any{}, nil
	case r.Method == http.MethodPost && p == "/url":
		return s.share(r, d.UserID, uid)
	case r.Method == http.MethodPost && p == "/users/updateSyncChannels":
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, 65537))
		if readErr != nil || len(raw) > 65536 {
			return nil, errInvalidChannels
		}
		channels, action, parseErr := parseChannels(raw)
		if parseErr != nil {
			return nil, parseErr
		}
		accepted, cerr := s.updateChannels(r.Context(), d, uid, action, channels)
		if cerr != nil {
			return nil, cerr
		}
		return map[string]any{"channels": accepted}, nil
	case r.Method == http.MethodGet && p == "/statistics/user/left":
		limit := int64(1 << 40)
		return map[string]any{"storage_left": limit - used, "storage_limit": limit, "storage_used": used, "storage_red": 1048576}, nil
	case r.Method == http.MethodGet && p == "/statistics/v2/user/storage":
		// Launcher CloudStorageStatusBean consumes this object directly;
		// wrapping it in the account envelope breaks deserialization.
		if status, err := s.storageStatus(r.Context(), d.UserID); err != nil {
			return nil, err
		} else {
			return directReply{status}, nil
		}
	default:
		return nil, errUnsupported
	}
}

// errBadRequest and errNotFound let an endpoint choose its reply status
// instead of the generic 503/401 failure mapping.
var (
	errNoteVersion     = errors.New("invalid note tree version")
	errSnapshotMissing = errors.New("note tree snapshot not stored")
	errInvalidChannels = errors.New("invalid channels")
	errUnsupported     = errors.New("unsupported native service")
)

// signin matches the synthetic account credentials enrollment issued.
func (s *Service) signin(ctx context.Context, account, code, fingerprintHash string) (Device, error) {
	d := new(Device)
	err := s.DB.NewSelect().Model(d).Where("account = ?", account).Limit(1).Scan(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrAuth
	}
	if err != nil {
		return Device{}, err
	}
	if subtle.ConstantTimeCompare([]byte(d.LoginHash), []byte(TokenHash(code))) != 1 {
		return Device{}, ErrAuth
	}
	if fingerprintHash != "" && d.TokenHash != "" && d.TokenHash != fingerprintHash {
		return Device{}, ErrAuth
	}
	return *d, nil
}

func (s *Service) objectExists(ctx context.Context, userID, key string) (bool, error) {
	return s.DB.NewSelect().Model((*objectRow)(nil)).
		Where("user_id = ? AND native_key = ?", userID, key).
		Limit(1).
		Exists(ctx)
}

// accountExists reports whether the synthetic account is enrolled at all.
func (s *Service) accountExists(ctx context.Context, account string) error {
	count, err := s.DB.NewSelect().Model((*Device)(nil)).Where("account = ?", account).Limit(1).Count(ctx)
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrAuth
	}
	return nil
}

func parseChannels(raw []byte) ([]string, string, error) {
	var channels []string
	if json.Unmarshal(raw, &channels) == nil {
		if len(channels) > 10000 {
			return nil, "", errors.New("too many channels")
		}
		for _, c := range channels {
			if len(c) > 256 {
				return nil, "", errors.New("invalid channel")
			}
		}
		return channels, "set", nil
	}
	var input struct {
		Channels []string `json:"channels"`
		Action   string   `json:"action"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil, "", errInvalidChannels
	}
	if input.Action == "" {
		input.Action = "set"
	}
	if input.Action != "set" && input.Action != "add" && input.Action != "remove" {
		return nil, "", errors.New("invalid channel action")
	}
	if len(input.Channels) > 10000 {
		return nil, "", errors.New("too many channels")
	}
	for _, c := range input.Channels {
		if len(c) > 256 {
			return nil, "", errors.New("invalid channel")
		}
	}
	return input.Channels, input.Action, nil
}

// storageUsed sums current logical object bytes.
func (s *Service) storageUsed(ctx context.Context, userID string) int64 {
	var sum int64
	if err := s.DB.NewSelect().TableExpr("objects").ColumnExpr("COALESCE(SUM(bytes),0)").Where("user_id = ?", userID).Scan(ctx, &sum); err != nil {
		return 0
	}
	return sum
}

// storageStatus answers the launcher's CloudStorageStatusBean shape.
func (s *Service) storageStatus(ctx context.Context, userID string) (map[string]any, error) {
	rows := []objectRow{}
	if err := s.DB.NewSelect().Model(&rows).Where("user_id = ?", userID).Scan(ctx); err != nil {
		return nil, err
	}
	totals := map[string]int64{}
	for _, row := range rows {
		parts := strings.SplitN(row.NativeKey, "/", 3)
		if len(parts) < 2 {
			continue
		}
		totals[parts[1]] += row.Bytes
	}
	categories := map[string]any{}
	used := int64(0)
	for domain, bytes := range totals {
		used += bytes
		name := map[string]string{"note": "Notebook resources", "reader": "Reading resources", "calendar": "Calendar resources"}[domain]
		if name == "" {
			name = domain + " resources"
		}
		categories[domain] = map[string]any{"name": name, "data": bytes}
	}
	total := int64(1 << 40)
	if used > total {
		total = used
	}
	categories["left"] = map[string]any{"name": "Available", "data": total - used}
	return map[string]any{"total": total, "data": categories}, nil
}
