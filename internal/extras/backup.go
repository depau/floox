package extras

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// keptBackups is how many backups each tablet keeps.
const keptBackups = 3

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

// keepBackup records a new backup file and drops its tablet's oldest ones: the
// backup screen says the server retains the last three.
func (s *Service) keepBackup(ctx context.Context, userID string, f backupFile) error {
	if _, err := s.db.NewInsert().Model(&f).Exec(ctx); err != nil {
		return err
	}
	var files []backupFile
	if err := s.db.NewSelect().Model(&files).Where("backup_id = ?", f.BackupID).Order("created_at DESC", "id DESC").Scan(ctx); err != nil {
		return err
	}
	for _, old := range files[min(keptBackups, len(files)):] {
		if err := s.dropBackup(ctx, userID, old); err != nil {
			return err
		}
	}
	return nil
}

// dropBackup deletes a backup and its file, unless another backup was stored
// under the same name.
func (s *Service) dropBackup(ctx context.Context, userID string, f backupFile) error {
	if _, err := s.db.NewDelete().Model(&f).WherePK().Exec(ctx); err != nil {
		return err
	}
	shared, err := s.db.NewSelect().Model((*backupFile)(nil)).Where("oss_key = ?", f.OSSKey).Exists(ctx)
	if err != nil || shared {
		return err
	}
	return s.devices.Delete(ctx, userID, f.OSSKey)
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
	if err = s.keepBackup(r.Context(), userID, f); err != nil {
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
	// Deleting a backup deletes its file, so nothing outside the backup folder counts as one.
	if !ok || err != nil || sizeErr != nil || !strings.HasPrefix(key, uid+"/backup/") || len(key) > 2048 {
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
	if err = s.keepBackup(r.Context(), userID, f); err != nil {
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
		err = s.dropBackup(r.Context(), userID, f)
	}
	if err != nil {
		failure(w, 503)
		return
	}
	reply(w, 200, map[string]any{"code": 0, "result_code": 0})
}

// userBackup finds one of the user's backups by id.
func (s *Service) userBackup(ctx context.Context, userID, id string) (f backupFile, err error) {
	err = s.db.NewSelect().Model(&f).Where("id = ? AND backup_id IN (SELECT id FROM extras_backups WHERE user_id = ?)", id, userID).Scan(ctx)
	return f, err
}

// listBackups is the Devices page's backup list, newest first. Tablets only ask
// for their own backups, so a lost tablet's can only be reached from there.
func (s *Service) listBackups(ctx context.Context, userID string, loc *time.Location) (list []device.Backup, err error) {
	var rows []struct {
		backupFile
		Tablet string // the paired tablet's current name
	}
	err = s.db.NewSelect().Model((*backupFile)(nil)).ColumnExpr("backup_file.*").
		ColumnExpr("coalesce((SELECT max(d.name) FROM devices AS d WHERE d.user_id = b.user_id AND d.mac = b.device_mac), '') AS tablet").
		Join("JOIN extras_backups AS b ON b.id = backup_file.backup_id").
		Where("b.user_id = ?", userID).OrderExpr("backup_file.created_at DESC, backup_file.id DESC").Scan(ctx, &rows)
	for _, r := range rows {
		b := device.Backup{ID: r.ID, Tablet: r.Tablet, Paired: r.Tablet != "", Size: sizeLabel(r.Bytes),
			Taken: time.UnixMilli(r.CreatedAt).In(loc).Format("2 Jan 2006, 15:04")}
		if !b.Paired {
			b.Tablet = r.DeviceName
		}
		if b.Tablet == "" {
			b.Tablet = "Tablet"
		}
		list = append(list, b)
	}
	return list, err
}

func (s *Service) downloadBackup(w http.ResponseWriter, r *http.Request) {
	userID := web.UserFrom(r.Context()).ID
	f, err := s.userBackup(r.Context(), userID, r.PathValue("id"))
	var body io.ReadCloser
	if err == nil {
		body, err = s.devices.Open(r.Context(), userID, f.OSSKey)
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Could not open the backup.", 503)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(f.OSSKey)}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, body)
}

func (s *Service) deleteBackup(w http.ResponseWriter, r *http.Request) {
	userID := web.UserFrom(r.Context()).ID
	f, err := s.userBackup(r.Context(), userID, r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err == nil {
		err = s.dropBackup(r.Context(), userID, f)
	}
	if err != nil {
		http.Error(w, "Could not delete the backup.", 503)
		return
	}
	http.Redirect(w, r, "/settings/devices", 303)
}
