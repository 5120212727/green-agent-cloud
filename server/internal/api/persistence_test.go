package api

import (
	"context"
	"encoding/json"
	"fmt"
	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestPhaseThreeEventPersistence(t *testing.T) {
	for _, tc := range []struct {
		state            string
		failures, writes int
		category         string
	}{
		{"40001", 1, 2, ""}, {"40P01", 1, 2, ""}, {"40001", 4, 3, "serialization_failure"}, {"22000", 1, 1, "database_error"},
	} {
		t.Run(fmt.Sprintf("%s_%d", tc.state, tc.failures), func(t *testing.T) {
			s, run := newJob(t)
			// PostgreSQL sequences advance even when the transaction rolls back.
			name := "fault_" + strings.ReplaceAll(run.ID.String(), "-", "")
			check(t, s.db.Exec("CREATE SEQUENCE "+name).Error)
			defer s.db.Exec("DROP SEQUENCE " + name)
			check(t, s.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 IF nextval('%s')<=%d THEN RAISE EXCEPTION 'internal-only-detail' USING ERRCODE='%s'; END IF;
 RETURN NEW;
 END $$`, name, name, tc.failures, tc.state)).Error)
			defer s.db.Exec("DROP FUNCTION " + name + "() CASCADE")
			check(t, s.db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON run_events FOR EACH ROW WHEN (NEW.run_id='%s' AND NEW.event_type='step.started') EXECUTE FUNCTION %s()`, name, run.ID, name)).Error)
			check(t, s.ProcessRun(t.Context(), run.ID, "worker"))
			var writes int
			check(t, s.db.Raw(`SELECT last_value FROM `+name).Scan(&writes).Error)
			var task model.Task
			check(t, s.db.First(&task, "id=?", run.TaskID).Error)
			if writes != tc.writes || task.AttemptCount != 1 {
				t.Fatal(writes, task)
			}
			var events []model.RunEvent
			check(t, s.db.Where("run_id=?", run.ID).Order("sequence").Find(&events).Error)
			if tc.category == "" {
				if task.Status != model.StatusCompleted || len(events) != 4 || events[2].EventType != "step.started" {
					t.Fatal(task, events)
				}
				return
			}
			if task.Status != model.StatusFailed || len(events) != 3 || events[2].EventType != "control.failed" {
				t.Fatal(task, events)
			}
			payload := events[2].Payload
			var fields map[string]any
			check(t, json.Unmarshal(payload, &fields))
			if fields["error_code"] != "EVENT_PERSIST_FAILED" || fields["error_type"] != tc.category || fields["source"] != "postgres" || fields["retryable"] != (tc.state == "40001") || fields["attempt"] != float64(1) || strings.Contains(string(payload), "internal-only-detail") {
				t.Fatal(string(payload))
			}
		})
	}
}

type toolRuntime struct {
	fakeRuntime
	calls int
}

func (r *toolRuntime) ExecuteRun(ctx context.Context, req *pb.RunRequest, admit func() error, emit func(*pb.RunEvent) error) error {
	if err := admit(); err != nil {
		return err
	}
	for i, kind := range []string{"run.created", "run.started", "tool.called", "tool.completed", "run.completed"} {
		if kind == "tool.completed" {
			r.calls++
		}
		if err := emit(&pb.RunEvent{EventId: uuid.NewString(), RunId: req.RunId, Sequence: int64(i + 1), EventType: kind, Payload: []byte(`{}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}); err != nil {
			return err
		}
	}
	return nil
}
func TestPhaseThreeUncertainToolRecovery(t *testing.T) {
	s, run := newJob(t)
	rt := &toolRuntime{}
	s.rt = rt
	name := "combo_" + strings.ReplaceAll(run.ID.String(), "-", "")
	check(t, s.db.Exec("CREATE SEQUENCE "+name).Error)
	defer s.db.Exec("DROP SEQUENCE " + name)
	check(t, s.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF nextval('%s')<=6 THEN RAISE EXCEPTION 'combined fault' USING ERRCODE='40001'; END IF; RETURN NEW; END $$`, name, name)).Error)
	defer s.db.Exec("DROP FUNCTION " + name + "() CASCADE")
	check(t, s.db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON run_events FOR EACH ROW WHEN (NEW.run_id='%s' AND NEW.event_type IN ('tool.completed','control.failed')) EXECUTE FUNCTION %s()`, name, run.ID, name)).Error)
	if s.ProcessRun(t.Context(), run.ID, "old") == nil {
		t.Fatal("expected fallback failure")
	}
	var writes int
	check(t, s.db.Raw("SELECT last_value FROM "+name).Scan(&writes).Error)
	if writes != 6 {
		t.Fatal(writes)
	}
	check(t, s.db.Exec(`UPDATE runs SET lease_until=now() WHERE id=?`, run.ID).Error)
	check(t, s.RecoverExpired(t.Context()))
	check(t, s.ProcessRun(t.Context(), run.ID, "duplicate"))
	var history []model.Run
	check(t, s.db.Where("task_id=?", run.TaskID).Find(&history).Error)
	var code string
	check(t, s.db.Raw(`SELECT payload->>'error_code' FROM run_events WHERE run_id=? AND event_type='control.failed'`, run.ID).Scan(&code).Error)
	if len(history) != 1 || history[0].Status != model.StatusFailed || code != "EXECUTION_UNCERTAIN" || rt.calls != 1 {
		t.Fatal(history, code, rt.calls)
	}
}

func TestPhaseThreeRuntimeFailureRedacted(t *testing.T) {
	s, run := newJob(t)
	_, err := s.claim(t.Context(), run.ID, "worker")
	check(t, err)
	rec, err := decodeEvent(run.ID, &pb.RunEvent{EventId: uuid.NewString(), RunId: run.ID.String(), Sequence: 1, EventType: "run.failed", Payload: []byte(`{"error":"provider-private-sentinel","error_type":"private-error","detail":"private-trace","retryable":true}`), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	check(t, err)
	if !retryEvent(rec) {
		t.Fatal("lost retry flag")
	}
	check(t, s.record(t.Context(), "worker", rec, false))
	var stored string
	check(t, s.db.Raw(`SELECT r.error || e.payload::text FROM runs r JOIN run_events e ON r.id=e.run_id WHERE r.id=?`, run.ID).Scan(&stored).Error)
	if strings.Contains(stored, "private") || !strings.Contains(stored, "RUNTIME_FAILED") {
		t.Fatal(stored)
	}
}
