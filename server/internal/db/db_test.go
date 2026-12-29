package db

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// This test creates an isolated schema, seeds the pre-migration GORM shape,
// then verifies all forward migrations preserve all historical records.
func TestMigrateFromLegacySchema(t *testing.T) {
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set TEST_DATABASE_URL to an isolated disposable PostgreSQL database")
	}
	base, err := gorm.Open(postgres.Open(raw), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	schema := "legacy_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := base.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	defer base.Exec("DROP SCHEMA " + schema + " CASCADE")
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	legacy, err := gorm.Open(postgres.Open(parsed.String()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	taskID, runID, eventID := uuid.New(), uuid.New(), uuid.New()
	statements := []string{
		`CREATE TABLE tasks(id uuid PRIMARY KEY, workspace text NOT NULL, prompt text NOT NULL, model text, max_steps integer, created_at timestamptz NOT NULL)`,
		`CREATE TABLE runs(id uuid PRIMARY KEY, task_id uuid NOT NULL, status text NOT NULL, workspace text, prompt text, model text, max_steps integer, created_at timestamptz NOT NULL, started_at timestamptz, finished_at timestamptz, error text)`,
		`CREATE TABLE run_events(id uuid PRIMARY KEY, run_id uuid NOT NULL, sequence bigint NOT NULL, event_type text NOT NULL, step_id text, payload jsonb, created_at timestamptz NOT NULL)`,
		fmt.Sprintf(`INSERT INTO tasks VALUES('%s','legacy','old task','model',3,now())`, taskID),
		fmt.Sprintf(`INSERT INTO runs(id,task_id,status,workspace,prompt,created_at) VALUES('%s','%s','completed','legacy','old task',now())`, runID, taskID),
		fmt.Sprintf(`INSERT INTO run_events(id,run_id,sequence,event_type,payload,created_at) VALUES('%s','%s',1,'run.completed','{}',now())`, eventID, runID),
	}
	for _, statement := range statements {
		if err := legacy.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	migrated, err := gorm.Open(postgres.Open(parsed.String()), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(migrated); err != nil {
		t.Fatal(err)
	}
	var task model.Task
	if err := migrated.First(&task, "id = ?", taskID).Error; err != nil {
		t.Fatal(err)
	}
	if task.Prompt != "old task" || task.ProjectID != uuid.Nil {
		t.Fatalf("legacy task changed: %#v", task)
	}
	var run model.Run
	if err := migrated.First(&run, "id = ?", runID).Error; err != nil {
		t.Fatal(err)
	}
	var event model.RunEvent
	if err := migrated.First(&event, "id = ?", eventID).Error; err != nil {
		t.Fatal(err)
	}
	if event.RuntimeSequence == nil || *event.RuntimeSequence != 1 || event.Sequence != 1 {
		t.Fatalf("legacy event order changed: %+v", event)
	}
	if string(event.Payload) != "{}" {
		t.Fatalf("legacy event payload changed: %s", event.Payload)
	}
	var versions int64
	if err := migrated.Table("schema_migrations").Count(&versions).Error; err != nil {
		t.Fatal(err)
	}
	if versions != 7 {
		t.Fatalf("got %d migration records, want 7", versions)
	}
	t.Run("approval constraints", func(t *testing.T) { checkApprovalConstraints(t, migrated, taskID, runID) })
}

func checkApprovalConstraints(t *testing.T, conn *gorm.DB, taskID, runID uuid.UUID) {
	other, actor := uuid.New(), uuid.New()
	if err := conn.Exec("INSERT INTO users(id,username,email,password_hash,created_at) VALUES (?, 'reviewer','reviewer-unique@example.org','unused',now())", actor).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO runs(id,task_id,status,created_at) VALUES (?,?,'running',now())", other, taskID).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec("INSERT INTO run_steps(run_id,step_id,status,started_at) VALUES (?,'exec-a','running',now()),(?,'exec-b','running',now())", runID, other).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	step := "exec-a"
	a, err := model.NewApprovalRequest(runID, &step, "call", "write", nil, model.ApprovalRiskHigh, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	check := func(name string, step any, status string, at, by, reason any, want string) {
		t.Run(name, func(t *testing.T) {
			err := conn.Exec("INSERT INTO approval_requests(id,run_id,step_id,tool_call_id,tool_name,risk_level,status,requested_at,resolved_at,resolved_by,resolution_reason) VALUES (?,?,?,?,'write','high',?,?,?,?,?)", uuid.New(), runID, step, name, status, now, at, by, reason).Error
			if want == "" && err == nil {
				return
			}
			var pg *pgconn.PgError
			if !errors.As(err, &pg) || pg.ConstraintName != want || want == "" {
				t.Fatalf("want constraint %q, got %v", want, err)
			}
		})
	}
	check("without step", nil, "pending", nil, nil, nil, "")
	check("other run", "exec-b", "pending", nil, nil, nil, "approval_run_step_fk")
	check("missing step", "missing", "pending", nil, nil, nil, "approval_run_step_fk")
	const audit = "approval_resolution_consistent"
	check("pending time", nil, "pending", now, nil, nil, audit)
	check("pending actor", nil, "pending", nil, actor, nil, audit)
	check("pending reason", nil, "pending", nil, nil, "", audit)
	for _, status := range []string{"approved", "rejected", "expired", "cancelled"} {
		check(status+" missing time", nil, status, nil, actor, nil, audit)
		check(status+" early", nil, status, now.Add(-time.Second), actor, nil, audit)
		check(status+" user", nil, status, now, actor, "reviewed", "")
		want := ""
		if status == "approved" || status == "rejected" {
			want = audit
		}
		check(status+" system", nil, status, now, nil, nil, want)
	}
}
