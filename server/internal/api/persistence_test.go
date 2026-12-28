package api

import (
	"encoding/json"
	"fmt"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"strings"
	"testing"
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
