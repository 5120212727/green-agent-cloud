package db

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// This test creates an isolated schema, seeds the pre-migration GORM shape,
// then verifies both forward migrations preserve all historical records.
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
	if string(event.Payload) != "{}" {
		t.Fatalf("legacy event payload changed: %s", event.Payload)
	}
	var versions int64
	if err := migrated.Table("schema_migrations").Count(&versions).Error; err != nil {
		t.Fatal(err)
	}
	if versions != 2 {
		t.Fatalf("got %d migration records, want 2", versions)
	}
}
