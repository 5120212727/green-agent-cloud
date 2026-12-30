// Package model defines the persisted domain objects for the control plane.
//
// These mirror the runtime's domain model (see runtime/agent_core/domain.py)
// so a run can be stored, queried, and replayed by the Go API.
package model

import (
	"encoding/json"
	"gorm.io/gorm"
	"time"

	"github.com/google/uuid"
)

// RunStatus is the lifecycle state of a run. Values match the runtime's
// RunStatus enum.
type RunStatus string

const (
	StatusPending         RunStatus = "pending"
	StatusPlanning        RunStatus = "planning"
	StatusRunning         RunStatus = "running"
	StatusReviewing       RunStatus = "reviewing"
	StatusCompleted       RunStatus = "completed"
	StatusFailed          RunStatus = "failed"
	StatusCancelled       RunStatus = "cancelled"
	StatusTimeout         RunStatus = "timeout"
	StatusWaitingApproval RunStatus = "waiting_approval"
)

type User struct {
	ID           uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	Username     string    `json:"username"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

type Session struct {
	TokenHash string `gorm:"primaryKey" json:"-"`
	UserID    uuid.UUID
	ExpiresAt time.Time
}

type Project struct {
	CreationKey   *string        `json:"-"`
	CreationHash  *string        `json:"-"`
	ID            uuid.UUID      `gorm:"type:uuid;primaryKey" json:"id"`
	OwnerID       uuid.UUID      `gorm:"type:uuid;not null;index" json:"owner_id"`
	Name          string         `json:"name"`
	RepositoryURL string         `json:"repository_url"`
	DefaultBranch string         `json:"default_branch"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"-"`
}

// Task is a user-created piece of work. A task may produce several runs
// (one per attempt).
type Task struct {
	AttemptCount   int       `json:"attempt_count"`
	ProjectID      uuid.UUID `gorm:"type:uuid;not null;uniqueIndex:tasks_project_idempotency,priority:1;index" json:"project_id"`
	CreatorID      uuid.UUID `gorm:"type:uuid;not null" json:"creator_id"`
	Title          string    `json:"title"`
	Branch         string    `json:"branch"`
	Status         RunStatus `json:"status"`
	IdempotencyKey *string   `gorm:"uniqueIndex:tasks_project_idempotency,priority:2" json:"idempotency_key,omitempty"`
	ID             uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	Workspace      string    `gorm:"not null" json:"-"`
	Prompt         string    `gorm:"type:text;not null" json:"prompt"`
	Model          string    `json:"model"`
	MaxSteps       int       `json:"max_steps"`
	CreatedAt      time.Time `json:"created_at"`
}

// Run is one execution of a task.
type Run struct {
	AttemptCount    int        `json:"attempt_count"`
	WorkerID        string     `gorm:"default:null" json:"worker_id,omitempty"`
	LeaseUntil      *time.Time `json:"lease_until,omitempty"`
	CancelRequested bool       `json:"cancel_requested"`
	ID              uuid.UUID  `gorm:"type:uuid;primaryKey" json:"id"`
	TaskID          uuid.UUID  `gorm:"type:uuid;index" json:"task_id"`
	Status          RunStatus  `gorm:"index" json:"status"`
	Workspace       string     `json:"-"`
	Prompt          string     `gorm:"type:text" json:"prompt"`
	Model           string     `json:"model"`
	MaxSteps        int        `json:"max_steps"`

	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`

	// Error holds the failure reason when Status is failed.
	Error string `gorm:"type:text" json:"error,omitempty"`
}

// RunEvent is one append-only record from a run's event ledger. Payload is
// stored as JSONB so it can be queried and replayed without decoding.
type RunEvent struct {
	ID              uuid.UUID       `gorm:"type:uuid;primaryKey" json:"id"`
	RunID           uuid.UUID       `gorm:"type:uuid;index;not null" json:"run_id"`
	RuntimeSequence *int64          `json:"-"`
	Sequence        int64           `gorm:"not null" json:"sequence"`
	EventType       string          `gorm:"index" json:"event_type"`
	StepID          *string         `json:"step_id,omitempty"`
	Payload         json.RawMessage `gorm:"type:jsonb" json:"payload"`
	CreatedAt       time.Time       `json:"created_at"`
}

// RunStep is projected in the same transaction as its source events.
type RunStep struct {
	RunID      uuid.UUID  `json:"run_id"`
	StepID     string     `json:"step_id"`
	Status     RunStatus  `json:"status"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}
