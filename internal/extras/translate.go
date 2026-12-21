package extras

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
)

const unlimited = 1000000000

// quotaTargets lists the userPowers targets per feature tag.
var quotaTargets = map[string][]string{
	"FY":      {"bing", "google", "baidu", "feishuFY"},
	"GPT":     {"chatgptGPT"},
	"pageOcr": {"pageOcr", "docOcr"},
}

func (s *Service) bean(tag, target string) map[string]any {
	enable := target != "chatgptGPT" || s.ai
	return map[string]any{"target": target, "tag": tag, "name": target, "engine": target, "enable": enable, "level": 2,
		"dayTimes": unlimited, "usedDayTimes": 0, "allTimes": unlimited, "usedAllTimes": 0, "isWarning": false}
}

// userPowers answers the quota service as unlimited.
func (s *Service) userPowers(w http.ResponseWriter, r *http.Request) {
	userID, _, ok := s.tabletUser(r)
	if !ok {
		failure(w, 401)
		return
	}
	r.ParseForm()
	switch r.PathValue("op") {
	case "useinfo":
		tag := r.PostForm.Get("tag")
		data := []any{}
		for _, target := range quotaTargets[tag] {
			data = append(data, s.bean(tag, target))
		}
		if tag == "FY" {
			// A fresh tablet has no engine configs until the first quota check.
			if err := s.ensureTranslate(r.Context(), userID); err != nil {
				failure(w, 503)
				return
			}
		}
		reply(w, 200, map[string]any{"result_code": 0, "message": "", "data": data})
	case "updateUseinfo":
		target := r.PostForm.Get("target")
		tag := ""
		for t, targets := range quotaTargets {
			for _, v := range targets {
				if v == target {
					tag = t
				}
			}
		}
		reply(w, 200, map[string]any{"result_code": 0, "message": "", "data": s.bean(tag, target)})
	case "uselimit":
		data := []any{}
		for _, target := range r.PostForm["targets"] {
			data = append(data, map[string]any{"target": target, "name": target, "login": unlimited, "unlogin": unlimited})
		}
		reply(w, 200, map[string]any{"result_code": 0, "message": "", "data": data})
	default:
		http.NotFound(w, r)
	}
}

// translateDoc is a CLOUD_CONFIG MESSAGE document enabling one engine. Its id
// is stable per user and engine, so a later change updates the same doc.
func translateDoc(userID, key string, active bool, secret string) (string, map[string]any) {
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("floox:translate:"+userID+":"+key)).String()
	status := 0
	if active {
		status = 1
	}
	content, _ := json.Marshal(map[string]string{"AppId": "", "SecretKey": secret})
	return id, map[string]any{"uniqueId": id, "msgType": 4, "msgStatus": 0, "type": 4,
		"configType": "translate", "key": key, "configStatus": status, "active": status,
		"content": string(content), "createdAt": now()}
}

var errNoSync = errors.New("extras: sync is not configured")

// googleOn reports whether the user has Google translation: with a server key
// everyone does, unless they turned it off.
func (s *Service) googleOn(p prefs) bool {
	return p.TranslateGoogle || s.googleKey != "" && !p.GoogleOff
}

// publishTranslate publishes both engine docs from the user's settings. Bing
// needs no key: the firmware sends its own built-in key (ksync BingService).
func (s *Service) publishTranslate(ctx context.Context, p prefs) error {
	if s.publish == nil {
		return errNoSync
	}
	key := ""
	if s.googleOn(p) {
		key = s.googleKey
		if p.GoogleKeyEnc != "" {
			raw, err := s.sealer.Open(p.GoogleKeyEnc)
			if err != nil {
				return err
			}
			key = string(raw)
		}
	}
	for _, engine := range []struct {
		name, secret string
		on           bool
	}{{"bing", "", p.TranslateBing}, {"google", key, key != ""}} {
		id, body := translateDoc(p.ID, engine.name, engine.on, engine.secret)
		if _, err := s.publish(ctx, p.ID, id, body, "MESSAGE"); err != nil {
			return err
		}
	}
	_, err := s.db.NewUpdate().Model(&p).Set("translate_synced = TRUE").WherePK().Exec(ctx)
	return err
}

func (s *Service) ensureTranslate(ctx context.Context, userID string) error {
	p, err := s.prefs(ctx, userID)
	if err != nil || s.publish == nil {
		return err
	}
	if p.TranslateSynced {
		changed, err := s.serverKeyChanged(ctx, p)
		if err != nil || !changed {
			return err
		}
	}
	return s.publishTranslate(ctx, p)
}

// serverKeyChanged reports whether the tablets of a user who relies on the
// server's Google key still have another one: it changes with the environment.
func (s *Service) serverKeyChanged(ctx context.Context, p prefs) (bool, error) {
	if p.GoogleKeyEnc != "" {
		return false, nil
	}
	key := ""
	if s.googleOn(p) {
		key = s.googleKey
	}
	id, want := translateDoc(p.ID, "google", key != "", key)
	var raw string
	err := s.db.NewRaw("SELECT body FROM docs WHERE user_id = ? AND doc_id = ?", p.ID, id).Scan(ctx, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return key != "", nil
	}
	var got struct{ Content string }
	if err == nil {
		err = json.Unmarshal([]byte(raw), &got)
	}
	return got.Content != want["content"], err
}

// SyncServerKey sends a new, changed or removed server key to the tablets that
// already have their engines; others get it with them.
func (s *Service) SyncServerKey(ctx context.Context) error {
	var ids []string
	if err := s.db.NewSelect().Table("users").Column("id").Where("translate_synced").Scan(ctx, &ids); err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		failures = append(failures, s.ensureTranslate(ctx, id))
	}
	return errors.Join(failures...)
}

type dictionaryData struct {
	Bing, Google, HasKey, ServerKey, OnyxDictionary bool
	Error                                           string
}

func (s *Service) dictionaryPage(w http.ResponseWriter, r *http.Request) {
	s.renderDictionary(w, r, 200, "")
}

func (s *Service) renderDictionary(w http.ResponseWriter, r *http.Request, status int, message string) {
	p, err := s.prefs(r.Context(), web.UserFrom(r.Context()).ID)
	if err != nil {
		http.Error(w, "Could not load settings.", 500)
		return
	}
	page := s.server.Page(r, "Dictionary & translation", "settings", dictionaryData{p.TranslateBing, s.googleOn(p), p.GoogleKeyEnc != "", s.googleKey != "", p.OnyxDictionary, message})
	web.Render(w, status, "dictionary", page)
}

func (s *Service) saveDictionary(w http.ResponseWriter, r *http.Request) {
	p, err := s.prefs(r.Context(), web.UserFrom(r.Context()).ID)
	if err != nil {
		http.Error(w, "Could not load settings.", 500)
		return
	}
	p.TranslateBing = r.PostForm.Get("bing") == "on"
	google := r.PostForm.Get("google") == "on"
	p.OnyxDictionary = r.PostForm.Get("onyx_dictionary") == "on"
	if key := strings.TrimSpace(r.PostForm.Get("google_key")); key != "" {
		if len(key) > 512 {
			s.renderDictionary(w, r, 400, "The Google API key is too long.")
			return
		}
		if p.GoogleKeyEnc, err = s.sealer.Seal([]byte(key)); err != nil {
			http.Error(w, "Could not save settings.", 500)
			return
		}
	}
	if s.googleKey != "" && r.PostForm.Get("google_server_key") == "on" {
		p.GoogleKeyEnc = ""
	}
	p.GoogleOff = s.googleKey != "" && !google
	p.TranslateGoogle = google && (s.googleKey == "" || p.GoogleKeyEnc != "")
	if p.TranslateGoogle && p.GoogleKeyEnc == "" {
		s.renderDictionary(w, r, 400, "Enter a Google API key to use Google.")
		return
	}
	if _, err = s.db.NewUpdate().Model(&p).Column("translate_bing", "translate_google", "google_off", "onyx_dictionary", "google_key_enc").WherePK().Exec(r.Context()); err != nil {
		http.Error(w, "Could not save settings.", 500)
		return
	}
	if err = s.publishTranslate(r.Context(), p); err != nil && !errors.Is(err, errNoSync) {
		s.renderDictionary(w, r, 503, "Saved, but the tablets could not be updated. Save again to retry.")
		return
	}
	http.Redirect(w, r, "/settings/dictionary", 303)
}

// dictionary answers online lookups, through Onyx only when the user enabled it.
func (s *Service) dictionary(w http.ResponseWriter, r *http.Request) {
	if userID, _, ok := s.tabletUser(r); ok {
		if p, err := s.prefs(r.Context(), userID); err == nil && p.OnyxDictionary {
			s.passThrough(w, r)
			return
		}
	}
	if strings.HasSuffix(r.URL.Path, "/online/query") {
		reply(w, 200, map[string]any{"html": "", "srcTtsItems": []string{}})
		return
	}
	reply(w, 200, []any{})
}
