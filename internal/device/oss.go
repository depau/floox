// Derived from Aragonite Alexandria Server internal/boox/oss.go, Apache-2.0.
package device

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/depau/floox/internal/db"
	"github.com/uptrace/bun"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// maxObject bounds what tablets upload; maxBook bounds books, which tablets
// also download through this endpoint.
const (
	maxObject = 64 << 20
	maxBook   = 128 << 20
)

type objectRow struct {
	bun.BaseModel `bun:"table:objects,alias:o"`
	UserID        string `bun:"user_id"`
	NativeKey     string `bun:"native_key,pk"`
	SHA256        string `bun:"sha256"`
	MD5           string `bun:"md5"`
	Bytes         int64  `bun:"bytes"`
	ContentType   string `bun:"content_type"`
	UpdatedAt     int64  `bun:"updated_at"`
}

func hashBytes(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

// bookObjectKey reports a book's source file, <uid>/reader/<book>/book/<file>.
func bookObjectKey(key string) bool {
	parts := strings.Split(key, "/")
	return len(parts) == 5 && parts[1] == "reader" && parts[3] == "book"
}

func ossCanonical(method, resource string, h http.Header) string {
	selected := map[string]string{"content-md5": "", "content-type": "", "date": ""}
	for k, v := range h {
		key := strings.ToLower(k)
		if key == "content-md5" || key == "content-type" || key == "date" || strings.HasPrefix(key, "x-oss-") {
			selected[key] = strings.TrimSpace(strings.Join(v, ","))
		}
	}
	keys := make([]string, 0, len(selected))
	for k := range selected {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s := method + "\n"
	for _, k := range keys {
		if strings.HasPrefix(k, "x-oss-") {
			s += k + ":"
		}
		s += selected[k] + "\n"
	}
	return s + resource
}

func nativeKey(key, uid string) bool {
	return strings.HasPrefix(key, uid+"/") && !strings.ContainsAny(key, "\\\x00\r\n") && len(key) <= 2048
}

func ossError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

// PutObject stores object bytes for a user; it is also the path the book
// upload flow uses for tablet files.
func (s *Service) PutObject(ctx context.Context, userID, key, contentType string, raw []byte) error {
	b, err := s.PutBlob(ctx, raw)
	if err == nil {
		err = s.AddObject(ctx, userID, key, contentType, b)
	}
	if err != nil {
		return err
	}
	for _, fn := range s.onUpload {
		fn(ctx, userID, key)
	}
	return nil
}

// Blob is stored content that AddObject can put under a user's key.
type Blob struct {
	sha256, md5 string
	bytes       int64
}

// PutBlob stores content nobody owns yet; the GC deletes it unless AddObject
// follows.
func (s *Service) PutBlob(ctx context.Context, raw []byte) (Blob, error) {
	sum := md5.Sum(raw)
	b := Blob{sha256: hashBytes(raw), md5: hex.EncodeToString(sum[:]), bytes: int64(len(raw))}
	_, err := s.Objects.Put(ctx, objectKey("", b.sha256), bytes.NewReader(raw))
	return b, err
}

// AddObject makes stored content a user's native object, in the transaction
// ctx carries, if any.
func (s *Service) AddObject(ctx context.Context, userID, key, contentType string, b Blob) error {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	_, err := db.Conn(ctx, s.DB).NewInsert().Model(&objectRow{
		UserID: userID, NativeKey: key, SHA256: b.sha256, MD5: b.md5,
		Bytes: b.bytes, ContentType: contentType, UpdatedAt: nowMillis(),
	}).On("CONFLICT (user_id, native_key) DO UPDATE").
		Set("sha256 = EXCLUDED.sha256").
		Set("md5 = EXCLUDED.md5").
		Set("bytes = EXCLUDED.bytes").
		Set("content_type = EXCLUDED.content_type").
		Set("updated_at = EXCLUDED.updated_at").
		Exec(ctx)
	return err
}

func objectKey(userID, digest string) string { return "boox/" + digest }

func (s *Service) oss(w http.ResponseWriter, r *http.Request) {
	uid, d, err := s.ossAuth(r)
	if err != nil {
		ossFailure(w, err)
		return
	}
	bucket := Bucket(uid)
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), bucket+"/")
	if key != "" && !nativeKey(key, uid) {
		ossError(w, 403, "AccessDenied")
		return
	}
	if strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") || (r.URL.RawQuery != "" && key != "" && !presigned(r)) {
		ossError(w, 400, "InvalidArgument")
		return
	}
	if key == "" {
		if r.Method != http.MethodGet {
			ossError(w, 501, "NotImplemented")
			return
		}
		s.list(w, r, d.UserID, bucket, uid)
		return
	}
	w.Header().Set("X-Oss-Request-Id", "floox")
	switch r.Method {
	case "PUT":
		limit := maxObject
		if bookObjectKey(key) {
			limit = maxBook
		}
		raw, readErr := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
		if readErr != nil || len(raw) > limit || (r.ContentLength >= 0 && int64(len(raw)) != r.ContentLength) {
			ossError(w, 400, "InvalidArgument")
			return
		}
		sum := md5.Sum(raw)
		if supplied := r.Header.Get("Content-MD5"); supplied != "" && supplied != base64.StdEncoding.EncodeToString(sum[:]) {
			ossError(w, 400, "InvalidDigest")
			return
		}
		if err = s.PutObject(r.Context(), d.UserID, key, r.Header.Get("Content-Type"), raw); err != nil {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		w.Header().Set("ETag", `"`+strings.ToUpper(hex.EncodeToString(sum[:]))+`"`)
		w.WriteHeader(200)
	case "GET", "HEAD":
		row := new(objectRow)
		err = s.DB.NewSelect().Model(row).Where("user_id = ? AND native_key = ?", d.UserID, key).Limit(1).Scan(r.Context())
		if errors.Is(err, sql.ErrNoRows) {
			// No stored object: an installed source may stream this key.
			if s.objectSource == nil {
				ossError(w, 404, "NoSuchKey")
				return
			}
			body, size, contentType, found, srcErr := s.objectSource(r.Context(), d.UserID, key)
			if srcErr != nil {
				ossError(w, 503, "ServiceUnavailable")
				return
			}
			if !found {
				ossError(w, 404, "NoSuchKey")
				return
			}
			defer body.Close()
			w.Header().Set("Content-Type", contentType)
			if r.Method == "HEAD" {
				if size >= 0 {
					w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
				}
				w.WriteHeader(200)
				return
			}
			// ksync rejects a download whose MD5 differs from Content-MD5, so the
			// streamed bytes are spooled once to hash exactly what is served.
			spool, spoolErr := os.CreateTemp("", "floox-oss-*")
			if spoolErr != nil {
				ossError(w, 503, "ServiceUnavailable")
				return
			}
			defer os.Remove(spool.Name())
			defer spool.Close()
			sum := md5.New()
			n, copyErr := io.Copy(io.MultiWriter(spool, sum), body)
			if _, seekErr := spool.Seek(0, io.SeekStart); copyErr != nil || seekErr != nil {
				ossError(w, 503, "ServiceUnavailable")
				return
			}
			w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
			w.Header().Set("Content-MD5", base64.StdEncoding.EncodeToString(sum.Sum(nil)))
			w.WriteHeader(200)
			_, _ = io.Copy(w, spool)
			return
		}
		if err != nil {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		body, openErr := s.Objects.Open(r.Context(), objectKey(row.UserID, row.SHA256))
		if openErr != nil {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		defer body.Close()
		raw, readErr := io.ReadAll(io.LimitReader(body, row.Bytes+1))
		if readErr != nil || int64(len(raw)) != row.Bytes || hashBytes(raw) != row.SHA256 {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		w.Header().Set("Content-Type", row.ContentType)
		w.Header().Set("Content-Length", strconv.FormatInt(row.Bytes, 10))
		w.Header().Set("ETag", `"`+strings.ToUpper(row.MD5)+`"`)
		w.Header().Set("Last-Modified", time.UnixMilli(row.UpdatedAt).UTC().Format(http.TimeFormat))
		mdbytes, _ := hex.DecodeString(row.MD5)
		w.Header().Set("Content-MD5", base64.StdEncoding.EncodeToString(mdbytes))
		w.WriteHeader(200)
		if r.Method == "GET" {
			_, _ = w.Write(raw)
		}
	case "DELETE":
		if err = s.Delete(r.Context(), d.UserID, key); err != nil {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		w.WriteHeader(204)
	default:
		ossError(w, 501, "NotImplemented")
	}
}

func ossFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrAuth) {
		ossError(w, 403, "AccessDenied")
		return
	}
	ossError(w, 503, "ServiceUnavailable")
}

// IsOSS reports a request for the OSS endpoint: header-signed, or a presigned
// URL. Both use the same root path as the browser UI.
func IsOSS(r *http.Request) bool {
	if strings.HasPrefix(r.Header.Get("Authorization"), "OSS ") {
		return true
	}
	q := r.URL.Query()
	return q.Has("OSSAccessKeyId") && q.Has("Signature")
}

// presigned reports a presigned object URL as the tablet's OSS SDK builds it
// (ObjectURLPresigner): exactly Expires, OSSAccessKeyId, Signature and
// security-token, with no other sub-resources.
func presigned(r *http.Request) bool {
	if r.Header.Get("Authorization") != "" {
		return false
	}
	q := r.URL.Query()
	for k, v := range q {
		if len(v) != 1 || (k != "Expires" && k != "OSSAccessKeyId" && k != "Signature" && k != "security-token") {
			return false
		}
	}
	return len(q) == 4
}

// ossAuth validates the OSS signature, in the Authorization header or in a
// presigned GET/HEAD URL, and maps it to the device's user and uid.
func (s *Service) ossAuth(r *http.Request) (string, Device, error) {
	var access, signature, token, date, resourceQuery string
	if presigned(r) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return "", Device{}, ErrAuth
		}
		q := r.URL.Query()
		expires, err := strconv.ParseInt(q.Get("Expires"), 10, 64)
		if err != nil || time.Now().Unix() > expires {
			return "", Device{}, ErrAuth
		}
		// The SDK signs Expires in place of Date and security-token as a
		// canonicalized sub-resource (OSSUtils.buildCanonicalizedResource).
		access, signature, token = q.Get("OSSAccessKeyId"), q.Get("Signature"), q.Get("security-token")
		date, resourceQuery = q.Get("Expires"), "?security-token="+token
	} else {
		var found bool
		access, signature, found = strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "OSS "), ":")
		if !found {
			return "", Device{}, ErrAuth
		}
		token = r.Header.Get("X-Oss-Security-Token")
	}
	grant := new(Grant)
	err := s.DB.NewSelect().Model(grant).Where("id = ? AND kind = ? AND expires_at > ?", access, "oss", nowMillis()).Limit(1).Scan(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		return "", Device{}, ErrAuth
	}
	if err != nil {
		return "", Device{}, err
	}
	if subtle.ConstantTimeCompare([]byte(grant.SecurityToken), []byte(token)) != 1 {
		return "", Device{}, ErrAuth
	}
	d := new(Device)
	if err = s.DB.NewSelect().Model(d).Where("id = ?", grant.DeviceID).Limit(1).Scan(r.Context()); err != nil {
		return "", Device{}, err
	}
	uid, err := EnsureUID(r.Context(), s.DB, d.UserID)
	if err != nil {
		return "", Device{}, err
	}
	resource := "/" + Bucket(uid) + "/" + strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"), Bucket(uid)+"/")
	headers := r.Header
	if resourceQuery != "" {
		// A presigned URL signs no request headers, only Expires as the date.
		headers = http.Header{"Date": {date}}
		resource += resourceQuery
	} else {
		at, err := http.ParseTime(r.Header.Get("Date"))
		if err != nil || time.Since(at) > 15*time.Minute || time.Until(at) > 15*time.Minute {
			return "", Device{}, ErrAuth
		}
	}
	mac := hmac.New(sha1.New, []byte(grant.Secret))
	mac.Write([]byte(ossCanonical(r.Method, resource, headers)))
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(expected), []byte(signature)) == 1 {
		return uid, *d, nil
	}
	return "", Device{}, ErrAuth
}

type listEntry struct {
	Key          string
	LastModified string
	ETag         string
	Size         int64
	StorageClass string
}

type listing struct {
	XMLName              xml.Name `xml:"ListBucketResult"`
	Name, Prefix, Marker string
	MaxKeys              int
	IsTruncated          bool
	NextMarker           string
	Contents             []listEntry
}

func (s *Service) list(w http.ResponseWriter, r *http.Request, userID string, bucket, uid string) {
	q := r.URL.Query()
	for k, v := range q {
		if len(v) != 1 || (k != "prefix" && k != "marker" && k != "max-keys" && k != "delimiter") {
			ossError(w, 400, "InvalidArgument")
			return
		}
	}
	if q.Get("delimiter") != "" {
		ossError(w, 501, "NotImplemented")
		return
	}
	prefix := q.Get("prefix")
	if prefix != "" && !strings.HasPrefix(prefix, uid+"/") {
		ossError(w, 403, "AccessDenied")
		return
	}
	max := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1000 {
			ossError(w, 400, "InvalidArgument")
			return
		}
		max = n
	}
	effective := prefix
	if effective == "" {
		effective = uid + "/"
	}
	query := s.DB.NewSelect().Model((*objectRow)(nil)).
		Order("native_key ASC").Limit(int64(max + 1))
	if prefix != "" {
		query = query.Where("user_id = ? AND native_key LIKE ?", userID, prefix+"%")
	} else {
		query = query.Where("user_id = ? AND native_key LIKE ?", userID, uid+"/%")
	}
	if marker := q.Get("marker"); marker != "" {
		query = query.Where("native_key > ?", marker)
	}
	rows := []objectRow{}
	if err := query.Scan(r.Context(), &rows); err != nil {
		ossError(w, 503, "ServiceUnavailable")
		return
	}
	entries := make([]ListedObject, 0, len(rows))
	for _, row := range rows {
		entries = append(entries, ListedObject{Key: row.NativeKey, Size: row.Bytes, Modified: row.UpdatedAt, ETag: strings.ToUpper(row.MD5)})
	}
	if s.objectLister != nil {
		more, err := s.objectLister(r.Context(), userID, effective, q.Get("marker"), max+1)
		if err != nil {
			ossError(w, 503, "ServiceUnavailable")
			return
		}
		entries = append(entries, more...)
		slices.SortFunc(entries, func(a, b ListedObject) int { return strings.Compare(a.Key, b.Key) })
	}
	out := listing{Name: bucket, Prefix: prefix, Marker: q.Get("marker"), MaxKeys: max}
	for _, e := range entries {
		if len(out.Contents) == max {
			out.IsTruncated = true
			out.NextMarker = out.Contents[max-1].Key
			break
		}
		out.Contents = append(out.Contents, listEntry{
			Key: e.Key, LastModified: time.UnixMilli(e.Modified).UTC().Format("2006-01-02T15:04:05.000Z"),
			ETag: `"` + e.ETag + `"`, Size: e.Size, StorageClass: "Standard",
		})
	}
	w.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(w, xml.Header)
	_ = xml.NewEncoder(w).Encode(out)
}
