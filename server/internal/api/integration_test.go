package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/db"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type fakeRuntime struct{}

func (fakeRuntime) ExecuteRun(_ context.Context, req *pb.RunRequest, admit func() error, _ func(context.Context, string) (string, error), emit func(*pb.RunEvent) error) error {
	if err := admit(); err != nil {
		return err
	}
	for seq, kind := range []string{"run.created", "run.started", "step.started", "run.completed"} {
		ev := &pb.RunEvent{EventId: uuid.NewString(), RunId: req.RunId, Sequence: int64(seq + 1), EventType: kind, Payload: []byte(`{}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if kind == "step.started" {
			ev.StepId = "sample-step"
		}
		if err := emit(ev); err != nil {
			return err
		}
	}
	return nil
}
func (fakeRuntime) CancelRun(context.Context, string, string) (bool, error) { return true, nil }

type response struct {
	code int
	body map[string]any
}

func request(h http.Handler, method, path, token, body string) response {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return response{rec.Code, out}
}

func TestPhaseTwoFlow(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to an isolated disposable PostgreSQL database")
	}
	gdb, err := db.Open(url)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := gdb.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	srv := New(gdb, fakeRuntime{}, slog.New(slog.NewTextHandler(os.Stderr, nil)), t.TempDir())
	srv.Register(router)
	suffix := uuid.NewString()
	email := "phase2-" + suffix + "@example.com"
	registered := request(router, http.MethodPost, "/api/v1/auth/register", "", `{"username":"Alice","email":"`+email+`","password":"correct horse battery"}`)
	if registered.code != 201 {
		t.Fatalf("register: %d %v", registered.code, registered.body)
	}
	if _, ok := registered.body["password_hash"]; ok {
		t.Fatal("registration exposed password hash")
	}
	login := request(router, http.MethodPost, "/api/v1/auth/login", "", `{"email":"`+email+`","password":"correct horse battery"}`)
	if login.code != 200 {
		t.Fatalf("login: %d %v", login.code, login.body)
	}
	token, _ := login.body["token"].(string)
	if token == "" {
		t.Fatal("missing bearer token")
	}
	const me = "/api/v1/auth/me"
	if request(router, http.MethodGet, me, "", "").code != 401 {
		t.Fatal("anonymous session accepted")
	}
	current := request(router, http.MethodGet, me, token, "")
	user, _ := current.body["user"].(map[string]any)
	expires, _ := current.body["expires_at"].(string)
	sessionDeadline, err := time.Parse(time.RFC3339Nano, expires)
	if current.code != 200 || len(current.body) != 2 || len(user) != 3 || user["id"] != registered.body["id"] || user["username"] != "Alice" || user["email"] != email || err != nil || !sessionDeadline.After(time.Now()) {
		t.Fatal("unexpected session response")
	}
	wrong := request(router, http.MethodPost, "/api/v1/auth/login", "", `{"email":"`+email+`","password":"wrong password"}`)
	if wrong.code != 401 {
		t.Fatalf("wrong password status %d", wrong.code)
	}
	created := request(router, http.MethodPost, "/api/v1/projects", token, `{"name":"sample"}`)
	if created.code != 201 {
		t.Fatalf("project: %d %v", created.code, created.body)
	}
	project := created.body["id"].(string)
	projectList := request(router, http.MethodGet, "/api/v1/projects", token, "")
	if projectList.code != 200 {
		t.Fatalf("projects: %d", projectList.code)
	}
	title := "A" + strings.Repeat("中", 118) + "🌱"
	first := request(router, http.MethodPost, "/api/v1/projects/"+project+"/tasks", token, `{"prompt":"`+title+`末尾","idempotency_key":"`+suffix+`"}`)
	second := request(router, http.MethodPost, "/api/v1/projects/"+project+"/tasks", token, `{"prompt":"`+title+`末尾","idempotency_key":"`+suffix+`"}`)
	conflict := request(router, http.MethodPost, "/api/v1/projects/"+project+"/tasks", token, `{"prompt":"Changed request","idempotency_key":"`+suffix+`"}`)
	if conflict.code != 409 {
		t.Fatalf("changed task: %d", conflict.code)
	}
	if first.code != 201 || second.code != 200 {
		t.Fatalf("task idempotency: %d %d %v", first.code, second.code, second.body)
	}
	if first.body["task_id"] != second.body["task_id"] || first.body["run_id"] != second.body["run_id"] {
		t.Fatal("idempotent retry created a different task/run")
	}
	taskID := first.body["task_id"].(string)
	detail := request(router, http.MethodGet, "/api/v1/tasks/"+taskID, token, "")
	if detail.body["title"] != title {
		t.Fatalf("unexpected generated title: %v", detail.body["title"])
	}
	runID := first.body["run_id"].(string)
	if err := srv.ProcessRun(context.Background(), uuid.MustParse(runID), "test"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r := request(router, http.MethodGet, "/api/v1/runs/"+runID, token, "")
		if r.body["status"] == string(model.StatusCompleted) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	completed := request(router, http.MethodGet, "/api/v1/runs/"+runID, token, "")
	if completed.body["status"] != string(model.StatusCompleted) {
		t.Fatalf("run not completed: %v", completed.body)
	}
	steps := request(router, http.MethodGet, "/api/v1/runs/"+runID+"/steps", token, "")
	if steps.code != 200 || len(steps.body["steps"].([]any)) != 1 {
		t.Fatalf("missing steps: %v", steps)
	}
	events := request(router, http.MethodGet, "/api/v1/runs/"+runID+"/events?after=2", token, "")
	if events.code != 200 || len(events.body["events"].([]any)) != 2 {
		t.Fatalf("event replay: %d %v", events.code, events.body)
	}
	streamReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/events/stream?after=2", nil)
	streamReq.Header.Set("Authorization", "Bearer "+token)
	streamRec := httptest.NewRecorder()
	router.ServeHTTP(streamRec, streamReq)
	if streamRec.Code != 200 || streamRec.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("event stream response: %d %q", streamRec.Code, streamRec.Header().Get("Content-Type"))
	}
	streamBody := streamRec.Body.String()
	if !strings.Contains(streamBody, "id: 3") || !strings.Contains(streamBody, "event: run.completed") || !strings.Contains(streamBody, "event: stream.end") {
		t.Fatalf("event stream missing replay or end marker: %s", streamBody)
	}
	firstStreamReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/events/stream", nil)
	firstStreamReq.Header.Set("Authorization", "Bearer "+token)
	firstStreamRec := httptest.NewRecorder()
	router.ServeHTTP(firstStreamRec, firstStreamReq)
	if firstStreamRec.Code != 200 || !strings.Contains(firstStreamRec.Body.String(), "id: 1") {
		t.Fatalf("first SSE connection did not replay from zero: %d %s", firstStreamRec.Code, firstStreamRec.Body.String())
	}
	dualCursorReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/events/stream?after=2", nil)
	dualCursorReq.Header.Set("Authorization", "Bearer "+token)
	dualCursorReq.Header.Set("Last-Event-ID", "3")
	dualCursorRec := httptest.NewRecorder()
	router.ServeHTTP(dualCursorRec, dualCursorReq)
	dualBody := dualCursorRec.Body.String()
	if dualCursorRec.Code != 200 || strings.Contains(dualBody, "id: 3") || !strings.Contains(dualBody, "id: 4") {
		t.Fatalf("Last-Event-ID did not take precedence: %d %s", dualCursorRec.Code, dualBody)
	}
	var last model.RunEvent
	if err := gdb.Where("run_id=?", runID).Order("sequence DESC").First(&last).Error; err != nil {
		t.Fatal(err)
	}
	last.Payload = json.RawMessage(`{ }`)
	if err := srv.appendEvent(last); err != nil {
		t.Fatal(err)
	}
	last.Payload = json.RawMessage(`{"different":true}`)
	if srv.appendEvent(last) == nil {
		t.Fatal("accepted conflicting event")
	}
	path := "/api/v1/runs/" + runID + "/events?limit="
	if request(router, http.MethodGet, path+"501", token, "").code != 400 {
		t.Fatal("accepted invalid limit")
	}
	for i, cursor := range []string{"0", "2", "4"} {
		page := request(router, http.MethodGet, path+"2&after="+cursor, token, "")
		rows := page.body["events"].([]any)
		if len(rows) != min(2, 4-i*2) || page.body["next_after"] != float64(min(4, 2*i+2)) || page.body["has_more"] != (i == 0) {
			t.Fatalf("page %d: %v", i, page.body)
		}
		for j, row := range rows {
			if row.(map[string]any)["sequence"] != float64(i*2+j+1) {
				t.Fatal("unexpected sequence")
			}
		}
	}
	other := request(router, http.MethodPost, "/api/v1/auth/register", "", `{"username":"Bob","email":"other-`+suffix+`@example.com","password":"correct horse battery"}`)
	if other.code != 201 {
		t.Fatalf("second user: %d", other.code)
	}
	otherLogin := request(router, http.MethodPost, "/api/v1/auth/login", "", `{"email":"other-`+suffix+`@example.com","password":"correct horse battery"}`)
	otherToken := otherLogin.body["token"].(string)
	for _, path := range []string{"/api/v1/projects/" + project, "/api/v1/tasks/" + taskID, "/api/v1/runs/" + runID, "/api/v1/runs/" + runID + "/events", "/api/v1/runs/" + runID + "/steps"} {
		r := request(router, http.MethodGet, path, otherToken, "")
		if r.code != 404 {
			t.Fatalf("another user accessed %s: %d", path, r.code)
		}
	}
	loggedOut := request(router, http.MethodPost, "/api/v1/auth/logout", token, "")
	if loggedOut.code != 204 {
		t.Fatalf("logout: %d", loggedOut.code)
	}
	if request(router, http.MethodGet, me, token, "").code != 401 {
		t.Fatal("revoked session accepted")
	}
	secondLogin := request(router, http.MethodPost, "/api/v1/auth/login", "", `{"email":"`+email+`","password":"correct horse battery"}`)
	expiredToken, _ := secondLogin.body["token"].(string)
	update := gdb.Model(&model.Session{}).Where("token_hash = ?", digest(expiredToken)).Update("expires_at", time.Now().Add(-time.Hour))
	if update.Error != nil || update.RowsAffected != 1 || request(router, http.MethodGet, me, expiredToken, "").code != 401 {
		t.Fatal("expired session check failed")
	}
	revoked := request(router, http.MethodGet, "/api/v1/projects", token, "")
	if revoked.code != 401 {
		t.Fatalf("revoked token: %d", revoked.code)
	}
}
