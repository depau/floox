// Package ai serves the BOOX AI assistant API (assistant chat, NeoReader AI
// reading, dictionary explanations and meeting minutes) on top of an
// OpenAI-compatible chat completions endpoint.
package ai

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
	"github.com/google/uuid"
	"github.com/uptrace/bun"
)

// BOOX assistant result codes (AIAssistantClient.getErrMsg).
const (
	codeNoPermission = 100004
	codeBusy         = 100008
)

const notConfigured = "AI assistant is not configured"

type Service struct {
	db      *bun.DB
	devices *device.Service
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
}

// Register wires the tablet AI assistant endpoints.
func Register(srv *web.Server, devices *device.Service) *Service {
	if devices == nil {
		devices = &device.Service{DB: srv.DB}
	}
	s := &Service{db: srv.DB, devices: devices, baseURL: srv.Config.AIBaseURL, apiKey: srv.Config.AIAPIKey,
		model: srv.Config.AIModel, client: http.DefaultClient}
	rest := func(h func(http.ResponseWriter, *http.Request, string)) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, _, ok := s.devices.Authenticate(r)
			if !ok {
				reply(w, 401, map[string]any{"code": -1, "result_code": -1, "error": http.StatusText(401)})
				return
			}
			if s.baseURL == "" {
				fail(w, codeNoPermission, notConfigured)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
			h(w, r, userID)
		})
	}
	// Onyx serves the model and prompt catalogues without credentials.
	public := func(h http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.baseURL == "" {
				fail(w, codeNoPermission, notConfigured)
				return
			}
			h(w, r)
		})
	}
	unsupported := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fail(w, codeNoPermission, "unsupported") })
	srv.Register(web.RailItem{},
		web.Route{Pattern: "GET /api/v2/users/anonymousId", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ok(w, map[string]any{"anonymousId": uuid.NewString()})
		})},
		web.Route{Pattern: "POST /api/v2/feedbacks", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ok(w, "") })},
		web.Route{Pattern: "GET /api/v2/service/ai/modelConfig", Handler: public(s.modelConfig)},
		web.Route{Pattern: "GET /api/1/ai/prompt/list", Handler: public(s.promptList)},
		web.Route{Pattern: "POST /api/v2/service/ai/conversation", Handler: rest(s.createConversation)},
		web.Route{Pattern: "GET /api/v2/service/ai/conversation", Handler: rest(s.listConversations)},
		web.Route{Pattern: "DELETE /api/v2/service/ai/conversation", Handler: rest(s.deleteConversations)},
		web.Route{Pattern: "PUT /api/v2/service/ai/conversation/{id}", Handler: rest(s.updateConversation)},
		web.Route{Pattern: "DELETE /api/v2/service/ai/conversation/{id}", Handler: rest(s.deleteConversations)},
		web.Route{Pattern: "POST /api/v2/service/ai/conversation/{id}/interrupt", Handler: rest(func(w http.ResponseWriter, r *http.Request, _ string) { ok(w, "") })},
		web.Route{Pattern: "GET /api/v2/service/ai/conversation/{id}/record", Handler: rest(s.listRecords)},
		web.Route{Pattern: "DELETE /api/v2/service/ai/conversation/{conversation}/record/{id}", Handler: rest(s.deleteRecord)},
		web.Route{Pattern: "POST /api/v2/service/ai/reading", Handler: http.HandlerFunc(s.reading)},
		web.Route{Pattern: "POST /api/1/service/sendMessageWithStream", Handler: http.HandlerFunc(s.legacy)},
		web.Route{Pattern: "GET /api/v2/service/ai/meetings/options", Handler: public(s.minutesOptions)},
		web.Route{Pattern: "POST /api/v2/service/ai/meetings/minutes", Handler: rest(s.minutes)},
		web.Route{Pattern: "GET /api/v2/service/ai/meetings/queryMinutes", Handler: rest(s.queryMinutes)},
		web.Route{Pattern: "/api/v2/bookparse/", Handler: unsupported},
		web.Route{Pattern: "POST /compatible-mode/v1/files", Handler: unsupported},
	)
	return s
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// ok answers with the ResponseData envelope.
func ok(w http.ResponseWriter, data any) {
	reply(w, 200, map[string]any{"result_code": 0, "message": "", "data": data})
}

func fail(w http.ResponseWriter, code int, message string) {
	reply(w, 200, map[string]any{"result_code": code, "message": message})
}

// resultData is the ResultData list payload.
func resultData[T any](list []T) map[string]any {
	return map[string]any{"count": len(list), "list": list}
}

func (s *Service) modelName() string {
	if s.model != "" {
		return s.model
	}
	return "Floox AI"
}

func (s *Service) modelConfig(w http.ResponseWriter, r *http.Request) {
	ok(w, resultData([]map[string]any{{"name": s.modelName(), "engine": "floox", "model": s.model, "isNormal": true, "isShow": true}}))
}

type prompt struct{ key, desc, text string }

// prompts are offered in every scene; the tablet sends the key back as PromptType.
var prompts = []prompt{
	{"summary", "Summarize", "Summarize the text."},
	{"keyPoints", "Key points", "List the key points of the text."},
	{"explain", "Explain", "Explain the text in simple terms."},
	{"translate", "Translate", "Translate the text."},
}

const defaultWordCount = 300

func (s *Service) promptList(w http.ResponseWriter, r *http.Request) {
	scene := r.URL.Query().Get("scene")
	rows := make([]map[string]any, len(prompts))
	for i, p := range prompts {
		rows[i] = map[string]any{"id": strconv.Itoa(i + 1), "key": p.key, "scene": scene, "lang": "", "desc": p.desc, "createdAt": 0, "updatedAt": 0}
	}
	ok(w, map[string]any{"wordCount": defaultWordCount, "unloginCacheDays": 0, "pageCount": 1, "pageSize": len(rows), "rowCount": len(rows), "rows": rows})
}

func newID() string { return uuid.Must(uuid.NewV7()).String() }

func now() int64 { return time.Now().UnixMilli() }

func pageSize(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("pageSize"), 10, 64)
	if n <= 0 {
		return 20
	}
	return min(n, 100)
}
