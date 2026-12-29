package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type approvalFixture struct {
	*Server
	run    model.Run
	task   model.Task
	router *gin.Engine
	token  string
	path   string
}

func newApprovalFixture(t *testing.T) approvalFixture {
	t.Helper()
	s, run := newJob(t)
	var task model.Task
	check(t, s.db.First(&task, "id=?", run.TaskID).Error)
	token := uuid.NewString()
	check(t, s.db.Create(&model.Session{TokenHash: digest(token), UserID: task.CreatorID, ExpiresAt: time.Now().Add(time.Hour)}).Error)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	s.Register(router)
	return approvalFixture{Server: s, run: run, task: task, router: router, token: token}
}
func pendingDecision(t *testing.T) approvalFixture {
	t.Helper()
	f := newApprovalFixture(t)
	a, err := model.NewApprovalRequest(f.run.ID, nil, "call", "write", []byte(`{"marker":"sample-only"}`), model.ApprovalRiskHigh, time.Now().UTC())
	check(t, err)
	check(t, f.db.Create(&a).Error)
	f.path = "/api/v1/approvals/" + a.ID.String() + "/"
	return f
}
func (f approvalFixture) decide(action, body string) response {
	return request(f.router, "POST", f.path+action, f.token, body)
}
func (f approvalFixture) ledger(t *testing.T) []model.RunEvent {
	t.Helper()
	var events []model.RunEvent
	check(t, f.db.Where("run_id=?", f.run.ID).Order("sequence").Find(&events).Error)
	for i, e := range events {
		if e.Sequence != int64(i+1) {
			t.Fatal(events)
		}
	}
	return events
}

type interleavedRuntime struct {
	fakeRuntime
	decide func() response
}

func (r interleavedRuntime) ExecuteRun(_ context.Context, req *pb.RunRequest, admit func() error, _ func(context.Context, string) (string, error), emit func(*pb.RunEvent) error) error {
	if err := admit(); err != nil {
		return err
	}
	for i, kind := range []string{"run.created", "run.started", "plan.created", "step.started", "step.completed", "run.completed"} {
		ev := &pb.RunEvent{RunId: req.RunId, EventId: uuid.NewString(), Sequence: int64(i + 1), EventType: kind, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: []byte(`{}`)}
		if strings.HasPrefix(kind, "step.") {
			ev.StepId = "exec-1"
		}
		if i == 4 && r.decide().code != 200 {
			return context.Canceled
		}
		if err := emit(ev); err != nil {
			return err
		}
		if i == 4 {
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
	return nil
}
func TestApprovalWorkerLedger(t *testing.T) {
	for _, action := range []string{"approve", "reject"} {
		t.Run(action, func(t *testing.T) {
			f := pendingDecision(t)
			f.rt = interleavedRuntime{decide: func() response { return f.decide(action, `{}`) }}
			check(t, f.ProcessRun(t.Context(), f.run.ID, "worker"))
			events := f.ledger(t)
			if len(events) != 7 || events[4].RuntimeSequence != nil || !strings.HasPrefix(events[4].EventType, "approval.") || events[5].RuntimeSequence == nil || *events[5].RuntimeSequence != 5 || events[6].EventType != "run.completed" {
				t.Fatal(events)
			}
			replay := events[5]
			check(t, f.appendEvent(replay))
			replay.Payload = []byte(`{"changed":true}`)
			if f.appendEvent(replay) == nil {
				t.Fatal("conflicting replay accepted")
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/api/v1/runs/"+f.run.ID.String()+"/events/stream?after=4", nil)
			req.Header.Set("Authorization", "Bearer "+f.token)
			f.router.ServeHTTP(rec, req)
			if body := rec.Body.String(); !strings.Contains(body, "id: 5\nevent: approval.") || !strings.Contains(body, "id: 7\nevent: run.completed") || !strings.Contains(body, "event: stream.end") {
				t.Fatal(body)
			}
		})
	}
}
func TestApprovalInputAndVisibility(t *testing.T) {
	f := pendingDecision(t)
	for _, body := range []string{`null`, `[]`, `{`, `{}trailing`, `{} {}`, `{"reason":null}`, `{"reason":123}`, `{"reason":"\u0000"}`, `{"reason":"x","reason":"y"}`, `{"reason":"` + strings.Repeat("中", 2001) + `"}`, `{}` + strings.Repeat(" ", 1<<20)} {
		if got := f.decide("reject", body); got.code != 400 {
			t.Fatalf("invalid input length %d: %v", len(body), got)
		}
	}
	if len(f.ledger(t)) != 0 {
		t.Fatal("invalid request wrote events")
	}
	reason := strings.Repeat("中", 2000)
	for _, body := range []string{`{"reason":"` + reason + `"}`, `{}`} {
		got := f.decide("approve", body)
		_, exposed := got.body["arguments"]
		if got.code != 200 || exposed || got.body["resolution_reason"] != reason {
			t.Fatal(got)
		}
	}
	check(t, f.db.Delete(&model.Project{}, "id=?", f.task.ProjectID).Error)
	if got := f.decide("approve", ""); got.code != 404 {
		t.Fatal(got)
	}
}
func TestApprovalCancellationRace(t *testing.T) {
	for i := 0; i < 10; i++ {
		f := pendingDecision(t)
		done := make(chan response, 1)
		go func() { done <- f.decide("approve", "") }()
		cancelled := request(f.router, "POST", "/api/v1/runs/"+f.run.ID.String()+"/cancel", f.token, "")
		got := <-done
		events := f.ledger(t)
		if cancelled.code != 200 || cancelled.body["accepted"] != true || len(events) == 0 || events[len(events)-1].EventType != "control.cancelled" {
			t.Fatal(cancelled, got, events)
		}
		var a model.ApprovalRequest
		check(t, f.db.First(&a, "run_id=?", f.run.ID).Error)
		if !(got.code == 409 && a.Status == model.ApprovalCancelled && len(events) == 1 || got.code == 200 && a.Status == model.ApprovalApproved && len(events) == 2) {
			t.Fatal(got, a, events)
		}
	}
}
func TestApprovalFences(t *testing.T) {
	for _, status := range finalStatuses {
		f := pendingDecision(t)
		check(t, f.db.Exec("UPDATE runs SET status=? WHERE id=?", status, f.run.ID).Error)
		if got := f.decide("reject", ""); got.code != 409 || len(f.ledger(t)) != 0 {
			t.Fatal(status, got)
		}
	}
	f := pendingDecision(t)
	check(t, f.db.Exec("UPDATE tasks SET cancel_requested=true WHERE id=?", f.task.ID).Error)
	if got := f.decide("approve", ""); got.code != 409 {
		t.Fatal(got)
	}
	check(t, f.db.Delete(&model.Project{}, "id=?", f.task.ProjectID).Error)
	if got := f.decide("reject", ""); got.code != 404 {
		t.Fatal(got)
	}
}

func TestApprovalBlockedByCancellation(t *testing.T) {
	f := pendingDecision(t)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	tx := f.db.WithContext(ctx).Begin()
	check(t, tx.Error)
	defer tx.Rollback()
	var run model.Run
	check(t, tx.Raw(`SELECT * FROM runs WHERE id=? FOR UPDATE`, f.run.ID).Scan(&run).Error)
	done := make(chan response, 1)
	go func() { done <- f.decide("approve", `{}`) }()
	for {
		var waiting bool
		check(t, tx.Raw(`SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting).Error)
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	check(t, commitEvent(tx, run, interrupted(run.ID, "control.cancelled"), false))
	check(t, tx.Commit().Error)
	if got := <-done; got.code != 409 || len(f.ledger(t)) != 1 {
		t.Fatal(got)
	}
}

func TestApprovalActiveCancel(t *testing.T) {
	f := pendingDecision(t)
	run, err := f.claim(t.Context(), f.run.ID, "worker")
	check(t, err)
	if run.ID != f.run.ID {
		t.Fatal("claim failed")
	}
	tx := f.db.Begin()
	defer tx.Rollback()
	check(t, tx.Exec("SELECT id FROM runs WHERE id=? FOR UPDATE", run.ID).Error)
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	ok, err := f.cancelAttempt(ctx, run.TaskID, run.ID)
	check(t, err)
	if !ok {
		t.Fatal("cancel rejected")
	}
	check(t, tx.Rollback().Error)
	if got := f.decide("approve", ""); got.code != 409 {
		t.Fatal(got)
	}
	var a model.ApprovalRequest
	check(t, f.db.First(&a, "run_id=?", run.ID).Error)
	if a.Status != model.ApprovalCancelled || a.ResolvedAt == nil || a.ResolvedBy != nil {
		t.Fatal(a)
	}
}

func TestApprovalDoesNotFillRuntimeGap(t *testing.T) {
	f := pendingDecision(t)
	if got := f.decide("reject", `{}`); got.code != 200 {
		t.Fatal(got)
	}
	ev := &pb.RunEvent{RunId: f.run.ID.String(), EventId: uuid.NewString(), Sequence: 2, EventType: "run.started", Payload: []byte(`{}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	rec, err := decodeEvent(f.run.ID, ev)
	check(t, err)
	if f.appendEvent(rec) == nil || len(f.ledger(t)) != 1 {
		t.Fatal("approval masked missing runtime event 1")
	}
}
