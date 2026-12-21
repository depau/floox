package extras

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/depau/floox/internal/device"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

type backup struct {
	bun.BaseModel `bun:"table:extras_backups"`
	ID            string `bun:",pk"`
	UserID        string
	Package       string
	DeviceMAC     string `bun:"device_mac"`
	Name          string
	CreatedAt     int64
	UpdatedAt     int64
}

type backupFile struct {
	bun.BaseModel `bun:"table:extras_backup_files"`
	ID            string `bun:",pk"`
	BackupID      string
	Filename      string
	OSSKey        string `bun:"oss_key"`
	URL           string `bun:"url"`
	MD5           string `bun:"md5"`
	Bytes         int64
	Version       string
	DeviceName    string
	CreatedAt     int64
}

// backupRecord finds or creates the (user, package, device) backup.
func (s *Service) backupRecord(ctx context.Context, userID, pkg, mac, name string) (backup, error) {
	b := backup{ID: uuid.Must(uuid.NewV7()).String(), UserID: userID, Package: pkg, DeviceMAC: mac, Name: name, CreatedAt: now(), UpdatedAt: now()}
	if _, err := s.db.NewInsert().Model(&b).On("CONFLICT (user_id, package, device_mac) DO UPDATE").Set("updated_at = EXCLUDED.updated_at").Exec(ctx); err != nil {
		return b, err
	}
	err := s.db.NewSelect().Model(&b).Where("user_id = ? AND package = ? AND device_mac = ?", userID, pkg, mac).Scan(ctx)
	return b, err
}

func (s *Service) deviceName(ctx context.Context, deviceID string) string {
	var name string
	s.db.NewSelect().Table("devices").Column("name").Where("id = ?", deviceID).Scan(ctx, &name)
	return name
}

func backupFields(form func(string) string) (pkg, mac string, ok bool) {
	pkg, mac = strings.TrimSpace(form("package")), strings.ToLower(strings.TrimSpace(form("deviceMAC")))
	return pkg, mac, pkg != "" && mac != "" && len(pkg) <= 200 && len(mac) <= 200
}

// backupUpload stores a notes backup zip sent straight to the server.
func (s *Service) backupUpload(w http.ResponseWriter, r *http.Request) {
	userID, deviceID, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		failure(w, 400)
		return
	}
	defer r.MultipartForm.RemoveAll()
	pkg, mac, ok := backupFields(r.FormValue)
	file, header, err := r.FormFile("file")
	if !ok || err != nil {
		failure(w, 400)
		return
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxAsset+1))
	if err != nil || len(raw) > maxAsset {
		failure(w, 413)
		return
	}
	sum := md5.Sum(raw)
	digest := hex.EncodeToString(sum[:])
	if want := strings.ToLower(r.FormValue("md5")); want != "" && want != digest {
		failure(w, 400)
		return
	}
	uid, err := device.EnsureUID(r.Context(), s.db, userID)
	if err != nil {
		failure(w, 503)
		return
	}
	filename := path.Base(header.Filename)
	if filename == "." || filename == "/" || len(filename) > 200 {
		filename = "backup.zip"
	}
	b, err := s.backupRecord(r.Context(), userID, pkg, mac, r.FormValue("name"))
	if err != nil {
		failure(w, 503)
		return
	}
	f := backupFile{ID: uuid.Must(uuid.NewV7()).String(), BackupID: b.ID, Filename: filename, MD5: digest, Bytes: int64(len(raw)),
		Version: r.FormValue("version"), DeviceName: s.deviceName(r.Context(), deviceID), CreatedAt: now()}
	f.OSSKey = uid + "/backup/" + f.ID + "/" + filename
	if err = s.devices.PutObject(r.Context(), userID, f.OSSKey, "application/zip", raw); err != nil {
		failure(w, 503)
		return
	}
	if _, err = s.db.NewInsert().Model(&f).Exec(r.Context()); err != nil {
		failure(w, 503)
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": f.ID})
}

// backupAdd registers a zip the tablet already put through OSS.
func (s *Service) backupAdd(w http.ResponseWriter, r *http.Request) {
	userID, deviceID, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	if err := r.ParseForm(); err != nil {
		failure(w, 400)
		return
	}
	pkg, mac, ok := backupFields(r.PostForm.Get)
	uid, err := device.EnsureUID(r.Context(), s.db, userID)
	key := r.PostForm.Get("key")
	size, sizeErr := strconv.ParseInt(r.PostForm.Get("size"), 10, 64)
	if !ok || err != nil || sizeErr != nil || !strings.HasPrefix(key, uid+"/") || len(key) > 2048 {
		failure(w, 400)
		return
	}
	b, err := s.backupRecord(r.Context(), userID, pkg, mac, r.PostForm.Get("name"))
	if err != nil {
		failure(w, 503)
		return
	}
	name := r.PostForm.Get("deviceName")
	if name == "" {
		name = s.deviceName(r.Context(), deviceID)
	}
	f := backupFile{ID: uuid.Must(uuid.NewV7()).String(), BackupID: b.ID, Filename: r.PostForm.Get("filename"), OSSKey: key, URL: r.PostForm.Get("url"),
		MD5: r.PostForm.Get("md5"), Bytes: size, Version: r.PostForm.Get("version"), DeviceName: name, CreatedAt: now()}
	if _, err = s.db.NewInsert().Model(&f).Exec(r.Context()); err != nil {
		failure(w, 503)
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0, "data": f.ID})
}

// backupFind lists the backup files of one package on one tablet.
func (s *Service) backupFind(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	q := r.URL.Query()
	var b backup
	err := s.db.NewSelect().Model(&b).Where("user_id = ? AND package = ? AND device_mac = ?", userID, q.Get("package"), strings.ToLower(q.Get("deviceMAC"))).Scan(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		reply(w, 200, map[string]any{"result_code": 0, "data": nil})
		return
	}
	var files []backupFile
	if err == nil {
		err = s.db.NewSelect().Model(&files).Where("backup_id = ?", b.ID).Order("created_at DESC").Scan(r.Context())
	}
	if err != nil {
		failure(w, 503)
		return
	}
	list := []any{}
	for _, f := range files {
		list = append(list, map[string]any{"_id": f.ID, "createdAt": f.CreatedAt, "updatedAt": f.CreatedAt, "deviceName": f.DeviceName,
			"file": f.URL, "filename": f.Filename, "key": f.OSSKey, "ossKey": f.OSSKey, "md5": f.MD5, "size": f.Bytes, "version": f.Version})
	}
	reply(w, 200, map[string]any{"result_code": 0, "data": map[string]any{"_id": b.ID, "name": b.Name, "deviceMAC": b.DeviceMAC,
		"createdAt": b.CreatedAt, "updatedAt": b.UpdatedAt, "dataFiles": list}})
}

func (s *Service) backupDelete(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	var f backupFile
	err := s.db.NewSelect().Model(&f).
		Where("id = ? AND backup_id IN (SELECT id FROM extras_backups WHERE id = ? AND user_id = ?)", r.PathValue("file"), r.PathValue("app"), userID).
		Scan(r.Context())
	if errors.Is(err, sql.ErrNoRows) {
		failure(w, 404)
		return
	}
	if err == nil {
		err = s.devices.Delete(r.Context(), userID, f.OSSKey)
	}
	if err == nil {
		_, err = s.db.NewDelete().Model(&f).WherePK().Exec(r.Context())
	}
	if err != nil {
		failure(w, 503)
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0})
}
