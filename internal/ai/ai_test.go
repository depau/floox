package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/depau/floox/internal/auth"
	"github.com/depau/floox/internal/config"
	"github.com/depau/floox/internal/dbtest"
	"github.com/depau/floox/internal/device"
	"github.com/depau/floox/internal/web"
)

// upstream is a fake OpenAI-compatible server streaming fixed chunks.
type upstream struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	status int
	gate   chan struct{} // when set, the stream pauses after the first chunk
}

var chunks = []string{"Hello", " ", "world", "!"}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{status: 200}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			http.Error(w, "bad request", 400)
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		u.mu.Lock()
		u.bodies = append(u.bodies, body)
		u.mu.Unlock()
		if u.status != 200 {
			http.Error(w, "boom", u.status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i, c := range chunks {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": c}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			w.(http.Flusher).Flush()
			if i == 0 && u.gate != nil {
				<-u.gate
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) last() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) == 0 {
		return nil
	}
	return u.bodies[len(u.bodies)-1]
}

type harness struct {
	s    *Service
	mux  *http.ServeMux
	up   *upstream
	base string
}

func setup(t *testing.T, configured bool) *harness {
	t.Helper()
	db := dbtest.Open(t)
	h := &harness{up: newUpstream(t)}
	cfg := config.Config{PublicURL: "https://floox.test"}
	if configured {
		cfg.AIBaseURL, cfg.AIAPIKey, cfg.AIModel = h.up.URL+"/v1/", "sk-test", "test-model"
	}
	srv := &web.Server{DB: db, Config: cfg, Mux: http.NewServeMux()}
	ctx := context.Background()
	for _, id := range []string{"alice", "bob"} {
		user, err := auth.AddUser(ctx, db, id+"@floox.test", id, false)
		if err != nil {
			t.Fatal(err)
		}
		d := &device.Device{ID: "dev-" + id, UserID: user.ID, Name: "Note " + id, Mac: "mac-" + id, Account: "acct-" + id, LoginHash: "x", CompanionHash: "y-" + id, BearerHash: "z-" + id}
		if _, err = db.NewInsert().Model(d).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	h.s = Register(srv, nil)
	h.mux = srv.Mux
	server := httptest.NewServer(web.Gzip(srv.Mux))
	t.Cleanup(server.Close)
	h.base = server.URL
	return h
}

func (h *harness) do(t *testing.T, user, method, path, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, h.base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Mac", "mac-"+user)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

type envelope struct {
	Code    int             `json:"result_code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (h *harness) json(t *testing.T, user, method, path, body string, data any) envelope {
	t.Helper()
	resp := h.do(t, user, method, path, body)
	if resp.StatusCode != 200 {
		t.Fatalf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	var e envelope
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatal(err)
	}
	if data != nil && e.Code == 0 {
		if err := json.Unmarshal(e.Data, data); err != nil {
			t.Fatalf("%s %s data: %v", method, path, err)
		}
	}
	return e
}

type streamLine struct {
	Code    int    `json:"result_code"`
	Message string `json:"message"`
	Final   bool   `json:"final"`
	Data    struct {
		ResList      []string `json:"resList"`
		AIRecordID   string   `json:"aiRecordId"`
		UserRecordID string   `json:"userRecordId"`
	} `json:"data"`
}

func readLines(t *testing.T, r io.Reader) []streamLine {
	t.Helper()
	var out []streamLine
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var l streamLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		out = append(out, l)
	}
	return out
}

func results(lines []streamLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, strings.Join(l.Data.ResList, "\n"))
	}
	return out
}

type conversationList struct {
	List []struct {
		UniqueID string `json:"uniqueId"`
		Name     string `json:"name"`
		DocID    string `json:"docId"`
	} `json:"list"`
}

type recordList struct {
	List []struct {
		UniqueID   string `json:"uniqueId"`
		Account    string `json:"account"`
		Content    string `json:"content"`
		UserRecord string `json:"userRecord"`
		Status     int    `json:"status"`
	} `json:"list"`
}

func TestReadingStreamSendsDeltasThenFullText(t *testing.T) {
	h := setup(t, true)
	body := `{"ClusterType":"reading","ConversationId":"conv-1","RecordId":"q-1","Engine":"floox","Model":"test-model",
		"Action":"chat","Params":{"SystemInfo":"You help with Walden."},
		"HistoryMessages":[{"role":"user","content":[{"type":"text","text":"Earlier?"}]},{"role":"ai","content":[{"type":"text","text":"Yes."}]}],
		"UserMessage":[{"type":"text","text":"Who wrote it?"}]}`
	lines := readLines(t, h.do(t, "alice", "POST", "/api/v2/service/ai/reading", body).Body)
	got := results(lines)
	want := []string{"Hello", " world", "!", "Hello world!"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i, l := range lines {
		if l.Code != 0 || l.Final != (i == len(lines)-1) || l.Data.UserRecordID != "q-1" || l.Data.AIRecordID == "" {
			t.Fatalf("line %d = %+v", i, l)
		}
	}
	msgs := h.up.last()["messages"].([]any)
	if len(msgs) != 4 || h.up.last()["stream"] != true || h.up.last()["model"] != "test-model" {
		t.Fatalf("upstream body = %v", h.up.last())
	}
	if sys := msgs[0].(map[string]any); sys["role"] != "system" || !strings.HasPrefix(sys["content"].(string), "You help with Walden.") {
		t.Fatalf("system = %v", sys)
	}
	if msgs[2].(map[string]any)["role"] != "assistant" {
		t.Fatalf("history role = %v", msgs[2])
	}

	var convs conversationList
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation?pageSize=10", "", &convs)
	if len(convs.List) != 1 || convs.List[0].UniqueID != "conv-1" {
		t.Fatalf("conversations = %+v", convs)
	}
	var records recordList
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation/conv-1/record?pageSize=10", "", &records)
	if len(records.List) != 2 {
		t.Fatalf("records = %+v", records)
	}
	answer, question := records.List[0], records.List[1]
	if answer.Account != "ai" || answer.Content != "Hello world!" || answer.UserRecord != "q-1" || answer.UniqueID != lines[0].Data.AIRecordID || answer.Status != statusComplete {
		t.Fatalf("answer = %+v", answer)
	}
	if question.Account != "user" || question.Content != "Who wrote it?" || question.UniqueID != "q-1" {
		t.Fatalf("question = %+v", question)
	}

	h.json(t, "bob", "GET", "/api/v2/service/ai/conversation", "", &convs)
	h.json(t, "bob", "GET", "/api/v2/service/ai/conversation/conv-1/record", "", &records)
	if len(convs.List) != 0 || len(records.List) != 0 {
		t.Fatalf("bob sees %+v %+v", convs, records)
	}
}

func TestLegacyStreamSendsTextSoFarAndFlushesEachLine(t *testing.T) {
	h := setup(t, true)
	h.up.gate = make(chan struct{})
	body := `{"ClusterType":"asking","TextList":["","","","What is Walden?"],"Options":{"Lang":"English","WordCount":100}}`
	resp := h.do(t, "alice", "POST", "/api/1/service/sendMessageWithStream", body)
	reader := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		s, _ := reader.ReadString('\n')
		first <- s
	}()
	select {
	case s := <-first:
		if !strings.Contains(s, `"resList":["Hello"]`) {
			t.Fatalf("first line = %s", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first line not flushed while the model is still answering")
	}
	close(h.up.gate)
	lines := readLines(t, reader)
	got := results(lines)
	want := []string{"Hello world", "Hello world!", "Hello world!"}
	if strings.Join(got, "|") != strings.Join(want, "|") || !lines[len(lines)-1].Final || lines[0].Final {
		t.Fatalf("lines = %q (%+v)", got, lines)
	}
	user := h.up.last()["messages"].([]any)[1].(map[string]any)["content"].(string)
	sys := h.up.last()["messages"].([]any)[0].(map[string]any)["content"].(string)
	if user != "What is Walden?" || !strings.Contains(sys, "English") || !strings.Contains(sys, "100 words") {
		t.Fatalf("messages = %v", h.up.last()["messages"])
	}
	var convs conversationList
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation", "", &convs)
	if len(convs.List) != 0 {
		t.Fatalf("a request without a conversation stored %+v", convs)
	}
}

func TestReadingInitReturnsSystemPrompt(t *testing.T) {
	h := setup(t, true)
	var data struct {
		SystemPrompt string `json:"systemPrompt"`
	}
	e := h.json(t, "alice", "POST", "/api/v2/service/ai/reading",
		`{"Action":"init","Params":{"BookName":"Walden","Author":"Henry David Thoreau","BookContent":"I went to the woods."}}`, &data)
	if e.Code != 0 || !strings.Contains(data.SystemPrompt, `"Walden" by Henry David Thoreau`) || !strings.Contains(data.SystemPrompt, "I went to the woods.") {
		t.Fatalf("init = %+v %q", e, data.SystemPrompt)
	}
	if h.up.last() != nil {
		t.Fatal("init called the model")
	}
}

func TestConversationsArePerUser(t *testing.T) {
	h := setup(t, true)
	for i, id := range []string{"a", "b", "c"} {
		var c struct {
			UniqueID string `json:"uniqueId"`
		}
		h.json(t, "alice", "POST", "/api/v2/service/ai/conversation",
			fmt.Sprintf(`{"uniqueId":%q,"name":"Chat %s","docId":"doc","createAt":%d}`, id, id, 1000+i), &c)
		if c.UniqueID != id {
			t.Fatalf("created %q", c.UniqueID)
		}
	}
	h.json(t, "bob", "POST", "/api/v2/service/ai/conversation", `{"name":"Bob's"}`, nil)
	h.json(t, "alice", "PUT", "/api/v2/service/ai/conversation/b", `{"name":"Renamed"}`, nil)
	h.json(t, "bob", "DELETE", "/api/v2/service/ai/conversation/a", "", nil)

	var page conversationList
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation?pageSize=2", "", &page)
	if len(page.List) != 2 || page.List[0].UniqueID != "c" || page.List[1].Name != "Renamed" {
		t.Fatalf("page 1 = %+v", page)
	}
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation?pageSize=2&recordId=b", "", &page)
	if len(page.List) != 1 || page.List[0].UniqueID != "a" {
		t.Fatalf("page 2 = %+v", page)
	}
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation?query=Renamed", "", &page)
	if len(page.List) != 1 || page.List[0].UniqueID != "b" {
		t.Fatalf("search = %+v", page)
	}
	h.json(t, "alice", "DELETE", "/api/v2/service/ai/conversation", "", nil)
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation", "", &page)
	if len(page.List) != 0 {
		t.Fatalf("after delete all = %+v", page)
	}
	h.json(t, "bob", "GET", "/api/v2/service/ai/conversation", "", &page)
	if len(page.List) != 1 || page.List[0].Name != "Bob's" {
		t.Fatalf("bob = %+v", page)
	}
}

func TestUnconfiguredAnswersNoPermission(t *testing.T) {
	h := setup(t, false)
	lines := readLines(t, h.do(t, "alice", "POST", "/api/1/service/sendMessageWithStream", `{"ClusterType":"asking"}`).Body)
	if len(lines) != 1 || lines[0].Code != codeNoPermission || !lines[0].Final || lines[0].Data.ResList == nil {
		t.Fatalf("stream = %+v", lines)
	}
	lines = readLines(t, h.do(t, "alice", "POST", "/api/v2/service/ai/reading", `{"ClusterType":"reading"}`).Body)
	if len(lines) != 1 || lines[0].Code != codeNoPermission {
		t.Fatalf("reading stream = %+v", lines)
	}
	for _, path := range []string{"/api/v2/service/ai/modelConfig", "/api/v2/service/ai/conversation", "/api/1/ai/prompt/list"} {
		if e := h.json(t, "alice", "GET", path, "", nil); e.Code != codeNoPermission {
			t.Fatalf("%s = %+v", path, e)
		}
	}
}

func TestUpstreamFailureAnswersBusy(t *testing.T) {
	h := setup(t, true)
	h.up.status = 500
	for _, path := range []string{"/api/1/service/sendMessageWithStream", "/api/v2/service/ai/reading"} {
		lines := readLines(t, h.do(t, "alice", "POST", path, `{"ClusterType":"asking","ConversationId":"c","RecordId":"q","TextList":["","","","hi"]}`).Body)
		if len(lines) != 1 || lines[0].Code != codeBusy || !lines[0].Final {
			t.Fatalf("%s = %+v", path, lines)
		}
	}
	var records recordList
	h.json(t, "alice", "GET", "/api/v2/service/ai/conversation/c/record", "", &records)
	if len(records.List) != 1 || records.List[0].Account != "user" {
		t.Fatalf("records = %+v", records)
	}
}

func TestStreamRequiresTablet(t *testing.T) {
	h := setup(t, true)
	if resp := h.do(t, "", "POST", "/api/1/service/sendMessageWithStream", `{"ClusterType":"asking"}`); resp.StatusCode != 401 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if h.up.last() != nil {
		t.Fatal("unauthenticated request reached the model")
	}
}

func TestModelConfigAndPrompts(t *testing.T) {
	h := setup(t, true)
	var models struct {
		List []struct {
			Name, Engine, Model string
			IsShow              bool `json:"isShow"`
		} `json:"list"`
	}
	h.json(t, "", "GET", "/api/v2/service/ai/modelConfig?page=1&pageSize=20", "", &models)
	if len(models.List) != 1 || models.List[0].Model != "test-model" || !models.List[0].IsShow {
		t.Fatalf("models = %+v", models)
	}
	var prompts struct {
		WordCount int `json:"wordCount"`
		Rows      []struct{ Key, Desc, Scene string }
	}
	h.json(t, "", "GET", "/api/1/ai/prompt/list?page=1&pageSize=20&scene=conversation", "", &prompts)
	if prompts.WordCount <= 0 || len(prompts.Rows) == 0 || prompts.Rows[0].Scene != "conversation" {
		t.Fatalf("prompts = %+v", prompts)
	}
}

func TestMeetingMinutes(t *testing.T) {
	h := setup(t, true)
	var job struct {
		Status int    `json:"status"`
		Ticket string `json:"ticket"`
		Result string `json:"result"`
	}
	h.json(t, "alice", "POST", "/api/v2/service/ai/meetings/minutes",
		`{"content":"We agreed to ship on Friday.","documentUniqueId":"d","shapeUniqueId":"s","prompts":["summary","decisions"],"lang":"English","state":0}`, &job)
	if job.Status != minutesGenerating || job.Ticket == "" {
		t.Fatalf("minutes = %+v", job)
	}
	ticket := job.Ticket
	if e := h.json(t, "bob", "GET", "/api/v2/service/ai/meetings/queryMinutes?ticket="+ticket, "", nil); e.Code == 0 {
		t.Fatal("bob read alice's minutes")
	}
	deadline := time.Now().Add(5 * time.Second)
	for job.Status == minutesGenerating && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		h.json(t, "alice", "GET", "/api/v2/service/ai/meetings/queryMinutes?ticket="+ticket, "", &job)
	}
	if job.Status != minutesSuccess || job.Result != "Hello world!" {
		t.Fatalf("minutes = %+v", job)
	}
	sys := h.up.last()["messages"].([]any)[0].(map[string]any)["content"].(string)
	if !strings.Contains(sys, "summary") || !strings.Contains(sys, "decisions") || strings.Contains(sys, "action items") {
		t.Fatalf("system = %q", sys)
	}
}
