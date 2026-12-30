package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/db"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestLegacyRuntimeRejections(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	conn, err := gorm.Open(postgres.Open(url), &gorm.Config{})
	check(t, err)
	pool, err := conn.DB()
	check(t, err)
	defer pool.Close()
	for _, version := range []string{"006", "007"} {
		t.Run(version, func(t *testing.T) {
			tx := conn.Begin()
			check(t, tx.Error)
			defer tx.Rollback()
			schema := "replay_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			check(t, tx.Exec("CREATE SCHEMA "+schema).Error)
			check(t, tx.Exec("SET LOCAL search_path TO "+schema).Error)
			check(t, tx.Exec("CREATE TABLE schema_migrations(version text PRIMARY KEY, applied_at timestamptz DEFAULT now())").Error)
			// Build the pre-upgrade schema with the original migration files.
			const dir = "../db/migrations/"
			files, err := os.ReadDir(dir)
			check(t, err)
			for _, file := range files {
				if file.IsDir() || !strings.HasSuffix(file.Name(), ".sql") || file.Name() >= "007" {
					continue
				}
				sql, err := os.ReadFile(dir + file.Name())
				check(t, err)
				check(t, tx.Exec(string(sql)).Error)
				check(t, tx.Exec("INSERT INTO schema_migrations(version) VALUES (?)", file.Name()).Error)
			}
			user, project, task := uuid.New(), uuid.New(), uuid.New()
			run := model.Run{ID: uuid.New(), TaskID: task, Status: model.StatusCompleted, AttemptCount: 1}
			check(t, tx.Create(&model.User{ID: user, Username: "legacy", Email: "old@example.org"}).Error)
			check(t, tx.Omit("CreationKey", "CreationHash").Create(&model.Project{ID: project, OwnerID: user, Name: "legacy"}).Error)
			check(t, tx.Create(&model.Task{ID: task, CreatorID: user, ProjectID: project, Status: model.StatusCompleted, AttemptCount: 1}).Error)
			check(t, tx.Create(&run).Error)
			step := "exec-1"
			var original []model.RunEvent
			for i := int64(1); i <= 26; i++ {
				e := model.RunEvent{ID: uuid.New(), RunID: run.ID, Sequence: i, EventType: "assistant.message", Payload: json.RawMessage(`{}`), CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
				switch i {
				case 1:
					e.EventType = "run.created"
				case 2:
					e.EventType = "run.started"
				case 7, 14, 21:
					e.EventType = "approval.rejected"
					e.StepID = &step
					e.Payload = []byte(`{"call_id":"t1","name":"write","attempt":1,"plan_step_id":"one","execution_step_id":"exec-1"}`)
					if i == 14 {
						e.StepID = nil
						e.Payload = []byte(`{"call_id":"t2","name":"write"}`)
					}
				case 26:
					e.EventType = "run.completed"
				}
				check(t, tx.Omit("RuntimeSequence").Create(&e).Error)
				original = append(original, e)
			}
			other := model.Run{ID: uuid.New(), TaskID: task, Status: model.StatusCancelled, AttemptCount: 2}
			check(t, tx.Create(&other).Error)
			controls := []struct{ kind, payload string }{
				{"approval.approved", `{"approval_id":"a","resolved_by":"u","status":"approved","reason":null}`},
				{"approval.rejected", `{"approval_id":"b","resolved_by":"u","status":"rejected","reason":null}`},
				{"approval.rejected", `{"approval_id":"c","call_id":"t3","name":"write"}`},
				{"control.cancelled", `{}`},
			}
			for i, c := range controls {
				check(t, tx.Exec(`INSERT INTO run_events(id,run_id,sequence,event_type,payload,created_at) VALUES (?,?,?,?,?,now())`, uuid.New(), other.ID, i+1, c.kind, c.payload).Error)
			}
			if version == "007" {
				const name = "007_runtime_sequence.sql"
				sql, err := os.ReadFile(dir + name)
				check(t, err)
				check(t, tx.Exec(string(sql)).Error)
				check(t, tx.Exec("INSERT INTO schema_migrations(version) VALUES (?)", name).Error)
				var missing int64
				check(t, tx.Model(&model.RunEvent{}).Where("sequence IN (7,14,21) AND runtime_sequence IS NULL").Count(&missing).Error)
				if missing != 3 {
					t.Fatal("007 did not reproduce missing positions")
				}
				check(t, tx.Exec(`INSERT INTO run_events(id,run_id,sequence,runtime_sequence,event_type,payload,created_at) VALUES (?,?,5,1,'approval.rejected','{"call_id":"t4","name":"write"}',now())`, uuid.New(), other.ID).Error)
			}
			check(t, db.Migrate(tx))
			check(t, db.Migrate(tx))
			for _, e := range original {
				position := e.Sequence
				e.RuntimeSequence = &position
				e.Sequence = 0
				check(t, commitEvent(tx, run, e, false))
				if position == 7 {
					e.Payload = []byte(`{"changed":true}`)
					if err := commitEvent(tx, run, e, false); err == nil || err.Error() != "conflicting event at existing sequence" {
						t.Fatalf("conflict: %v", err)
					}
				}
			}
			var events []model.RunEvent
			check(t, tx.Where("run_id = ?", run.ID).Order("sequence").Find(&events).Error)
			if len(events) != len(original) {
				t.Fatal(len(events))
			}
			for i, e := range events {
				if e.Sequence != int64(i+1) {
					t.Fatal(e)
				}
				if e.ID != original[i].ID || e.RuntimeSequence == nil || *e.RuntimeSequence != e.Sequence {
					t.Fatal(e)
				}
			}
			var untouched int64
			check(t, tx.Model(&model.RunEvent{}).Where("run_id = ? AND sequence <= 4 AND runtime_sequence IS NULL", other.ID).Count(&untouched).Error)
			if untouched != int64(len(controls)) {
				t.Fatalf("preserved %d control and approval events", untouched)
			}
			if version == "007" {
				var existing model.RunEvent
				check(t, tx.Where("run_id = ? AND sequence = 5", other.ID).First(&existing).Error)
				if existing.RuntimeSequence == nil || *existing.RuntimeSequence != 1 {
					t.Fatal(existing)
				}
			}
		})
	}
}
