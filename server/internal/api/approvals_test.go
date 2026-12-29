package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/db"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestApprovalDecisionAPIIsAtomicAndIdempotent(t *testing.T) {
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
	t.Cleanup(func() { pool.Close() })

	owner := model.User{ID: uuid.New(), Username: "approval-owner-" + uuid.NewString(), Email: uuid.NewString() + "@example.org", PasswordHash: "unused"}
	other := model.User{ID: uuid.New(), Username: "approval-other-" + uuid.NewString(), Email: uuid.NewString() + "@example.org", PasswordHash: "unused"}
	project := model.Project{ID: uuid.New(), OwnerID: owner.ID, Name: "approval", DefaultBranch: "main"}
	task := model.Task{ID: uuid.New(), CreatorID: owner.ID, ProjectID: project.ID, Title: "approval", Branch: "main", Status: model.StatusWaitingApproval, Prompt: "approval test", Workspace: t.TempDir(), AttemptCount: 1}
	run := model.Run{ID: uuid.New(), TaskID: task.ID, Status: model.StatusWaitingApproval, AttemptCount: 1, CreatedAt: time.Now().UTC()}
	step := "execution-step"
	approval, err := model.NewApprovalRequest(run.ID, &step, "call-"+uuid.NewString(), "write", []byte(`{"path":"x"}`), model.ApprovalRiskHigh, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	values := []any{&owner, &other, &project, &task, &run, &model.RunStep{RunID: run.ID, StepID: step, Status: model.StatusRunning, StartedAt: time.Now().UTC()}, &approval}
	for _, value := range values {
		if err := gdb.Create(value).Error; err != nil {
			t.Fatal(err)
		}
	}
	token, otherToken := "approval-token-"+uuid.NewString(), "approval-token-"+uuid.NewString()
	for _, session := range []model.Session{{TokenHash: digest(token), UserID: owner.ID, ExpiresAt: time.Now().Add(time.Hour)}, {TokenHash: digest(otherToken), UserID: other.ID, ExpiresAt: time.Now().Add(time.Hour)}} {
		if err := gdb.Create(&session).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		gdb.Where("token_hash IN ?", []string{digest(token), digest(otherToken)}).Delete(&model.Session{})
		gdb.Where("run_id = ?", run.ID).Delete(&model.ApprovalRequest{})
		gdb.Where("run_id = ?", run.ID).Delete(&model.RunEvent{})
		gdb.Where("run_id = ?", run.ID).Delete(&model.RunStep{})
		gdb.Where("id = ?", run.ID).Delete(&model.Run{})
		gdb.Where("id = ?", task.ID).Delete(&model.Task{})
		gdb.Unscoped().Where("id = ?", project.ID).Delete(&model.Project{})
		gdb.Where("id IN ?", []uuid.UUID{owner.ID, other.ID}).Delete(&model.User{})
	})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	New(gdb, fakeRuntime{}, slog.New(slog.NewTextHandler(os.Stderr, nil)), t.TempDir()).Register(router)
	approvalPath := "/api/v1/approvals/" + approval.ID.String()
	if got := request(router, http.MethodPost, approvalPath+"/reject", otherToken, `{}`); got.code != 404 {
		t.Fatalf("foreign owner status = %d, want 404", got.code)
	}
	const callers = 12
	results := make(chan response, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- request(router, http.MethodPost, approvalPath+"/approve", token, `{"reason":"reviewed"}`)
		}()
	}
	wg.Wait()
	close(results)
	for result := range results {
		if result.code != 200 {
			t.Fatalf("same-decision replay status = %d, body=%v", result.code, result.body)
		}
	}
	var persisted model.ApprovalRequest
	if err := gdb.First(&persisted, "id = ?", approval.ID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.Status != model.ApprovalApproved || persisted.ResolvedBy == nil || *persisted.ResolvedBy != owner.ID || persisted.ResolvedAt == nil {
		t.Fatalf("unexpected approval: %+v", persisted)
	}
	var events []model.RunEvent
	if err := gdb.Where("run_id = ?", run.ID).Order("sequence").Find(&events).Error; err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Sequence != 1 || events[0].EventType != "approval.approved" {
		t.Fatalf("expected exactly one approval event, got %+v", events)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil || payload["approval_id"] != approval.ID.String() {
		t.Fatalf("invalid approval event payload: %s (%v)", events[0].Payload, err)
	}
	conflict := request(router, http.MethodPost, approvalPath+"/reject", token, `{}`)
	if conflict.code != 409 {
		t.Fatalf("opposite decision status = %d, want 409: %v", conflict.code, conflict.body)
	}

	second, err := model.NewApprovalRequest(run.ID, &step, "call-"+uuid.NewString(), "write", []byte(`{"path":"y"}`), model.ApprovalRiskHigh, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&second).Error; err != nil {
		t.Fatal(err)
	}
	secondPath := "/api/v1/approvals/" + second.ID.String()
	type decisionResult struct {
		status   int
		decision string
	}
	decisions := make(chan decisionResult, 2)
	var race sync.WaitGroup
	for _, action := range []string{"approve", "reject"} {
		action := action
		race.Add(1)
		go func() {
			defer race.Done()
			result := request(router, http.MethodPost, secondPath+"/"+action, token, `{}`)
			decisions <- decisionResult{result.code, action}
		}()
	}
	race.Wait()
	close(decisions)
	accepted, conflicts := 0, 0
	for result := range decisions {
		if result.status == 200 {
			accepted++
		} else if result.status == 409 {
			conflicts++
		} else {
			t.Fatalf("concurrent %s status = %d", result.decision, result.status)
		}
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatalf("concurrent decisions: accepted=%d conflicts=%d", accepted, conflicts)
	}
	rejectedApproval, err := model.NewApprovalRequest(run.ID, &step, "call-"+uuid.NewString(), "write", nil, model.ApprovalRiskMedium, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&rejectedApproval).Error; err != nil {
		t.Fatal(err)
	}
	rejected := request(router, http.MethodPost, "/api/v1/approvals/"+rejectedApproval.ID.String()+"/reject", token, "")
	if rejected.code != 200 {
		t.Fatalf("reject status = %d: %v", rejected.code, rejected.body)
	}
	var allEvents []model.RunEvent
	if err := gdb.Where("run_id = ?", run.ID).Order("sequence").Find(&allEvents).Error; err != nil {
		t.Fatal(err)
	}
	if len(allEvents) != 3 || allEvents[0].Sequence != 1 || allEvents[1].Sequence != 2 || allEvents[2].Sequence != 3 {
		t.Fatalf("concurrent decisions produced bad event sequence: %+v", allEvents)
	}

	third, err := model.NewApprovalRequest(run.ID, &step, "call-"+uuid.NewString(), "write", nil, model.ApprovalRiskHigh, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&third).Error; err != nil {
		t.Fatal(err)
	}
	function := "approval_test_fn_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	trigger := "approval_test_trigger_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := gdb.Exec(fmt.Sprintf("CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.run_id = '%s'::uuid THEN RAISE EXCEPTION 'injected approval event failure'; END IF; RETURN NEW; END $$", function, run.ID)).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec(fmt.Sprintf("CREATE TRIGGER %s BEFORE INSERT ON run_events FOR EACH ROW EXECUTE FUNCTION %s()", trigger, function)).Error; err != nil {
		t.Fatal(err)
	}
	defer gdb.Exec("DROP FUNCTION " + function + "()")
	defer gdb.Exec("DROP TRIGGER " + trigger + " ON run_events")
	failed := request(router, http.MethodPost, "/api/v1/approvals/"+third.ID.String()+"/approve", token, `{}`)
	if failed.code != 500 {
		t.Fatalf("injected event failure status = %d", failed.code)
	}
	var rolledBack model.ApprovalRequest
	if err := gdb.First(&rolledBack, "id = ?", third.ID).Error; err != nil {
		t.Fatal(err)
	}
	if rolledBack.Status != model.ApprovalPending || rolledBack.ResolvedAt != nil || rolledBack.ResolvedBy != nil {
		t.Fatalf("decision survived failed event insert: %+v", rolledBack)
	}
	var count int64
	check(t, gdb.Model(&model.RunEvent{}).Where("run_id = ?", run.ID).Count(&count).Error)
	if count != 3 {
		t.Fatalf("failed decision changed event count: %d", count)
	}
}
