package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	pb "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	rt "github.com/5120212727/green-agent-cloud/server/internal/runtime"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var finalStatuses = []model.RunStatus{model.StatusCompleted, model.StatusCancelled, model.StatusFailed, model.StatusTimeout}

func terminal(status model.RunStatus) bool { return slices.Contains(finalStatuses, status) }

// Project source is provisioned by the server operator. A request never selects a host path.
func prepareWorkspace(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	source := filepath.Join(filepath.Dir(path), "source")
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		// New projects may start empty. A future provisioning worker can
		// populate the sibling source directory before a run begins.
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("project source must be a real directory")
	}
	return os.CopyFS(path, os.DirFS(source))
}

func (s *Server) startRun(ctx context.Context, run model.Run) error {
	source, code := "worker", "WORKSPACE_FAILED"
	err := prepareWorkspace(run.Workspace)
	if err == nil {
		source, code = "runtime", "EXECUTION_FAILED"
		admit := func() error {
			var requested bool
			err := s.retryDatabase(ctx, run.ID, func() error {
				if err := s.renew(ctx, run); err != nil {
					return err
				}
				return s.db.WithContext(ctx).Raw(`SELECT cancel_requested FROM tasks WHERE id=?`, run.TaskID).Scan(&requested).Error
			})
			if err != nil {
				source, code = "postgres", "ADMISSION_FAILED"
				if errors.Is(err, errLeaseLost) {
					source, code = "worker", "LEASE_LOST"
				}
				return err
			}
			if requested {
				return context.Canceled
			}
			return nil
		}
		decide := func(waitCtx context.Context, id string) (string, error) { return s.waitApproval(waitCtx, run, id) }
		req := &pb.RunRequest{InteractiveApproval: true, RunId: run.ID.String(), TaskId: run.TaskID.String(), Workspace: run.Workspace, Prompt: run.Prompt, Model: run.Model, MaxSteps: int32(run.MaxSteps)}
		err = s.rt.ExecuteRun(ctx, req, admit, decide, func(ev *pb.RunEvent) error {
			rec, err := decodeEvent(run.ID, ev)
			if err != nil {
				return err
			}
			if rec.EventType == "approval.required" {
				err = s.recordApproval(ctx, run.WorkerID, rec, ev.ApprovalArguments)
			} else {
				err = s.record(ctx, run.WorkerID, rec, retryEvent(rec))
			}
			if err != nil {
				source, code = "postgres", "EVENT_PERSIST_FAILED"
				return err
			}
			return nil
		})
		if ctx.Err() == context.DeadlineExceeded {
			err = context.DeadlineExceeded
		}
	}
	if err == nil {
		return nil
	}
	if ctx.Err() == context.Canceled {
		return ctx.Err()
	} // shutdown or lost lease; let recovery decide
	kind := "control.failed"
	retry := errors.Is(err, io.EOF)
	switch status.Code(err) {
	case codes.Unavailable, codes.ResourceExhausted, codes.Aborted:
		retry = true
	case codes.DeadlineExceeded:
		kind = "control.timeout"
		retry = true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		kind = "control.timeout"
		retry = true
	}
	s.log.Error("run interrupted", "run_id", run.ID, "error", err)
	cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if errors.Is(err, rt.ErrCancelledBeforeTool) {
		return s.record(cleanup, run.WorkerID, interrupted(run.ID, "control.cancelled"), false)
	}
	failure := interrupted(run.ID, kind)
	category := "internal"
	transient := retry
	if source == "postgres" {
		category, transient = databaseFailure(err)
		// Exhausting event retries is not permission to replay tool side effects.
		retry = code == "ADMISSION_FAILED" && transient
	} else if source == "runtime" {
		category = status.Code(err).String()
		if errors.Is(err, io.EOF) {
			category = "stream_closed"
		}
		if errors.Is(err, context.DeadlineExceeded) {
			category = "deadline_exceeded"
		}
	}
	failure.Payload, _ = json.Marshal(map[string]any{"error": "run interrupted before terminal event", "error_code": code, "source": source, "error_type": category, "retryable": transient, "attempt": run.AttemptCount})
	return s.record(cleanup, run.WorkerID, failure, retry)
}

func retryEvent(rec model.RunEvent) bool {
	if rec.EventType == "run.timeout" {
		return true
	}
	var detail struct {
		Retryable bool `json:"retryable"`
	}
	return rec.EventType == "run.failed" && json.Unmarshal(rec.Payload, &detail) == nil && detail.Retryable
}

func interrupted(id uuid.UUID, kind string) model.RunEvent {
	return model.RunEvent{ID: uuid.New(), RunID: id, EventType: kind, CreatedAt: time.Now().UTC(), Payload: json.RawMessage(`{"error":"run interrupted before terminal event"}`)}
}

func decodeEvent(id uuid.UUID, ev *pb.RunEvent) (model.RunEvent, error) {
	eventID, err := uuid.Parse(ev.EventId)
	if err != nil || eventID == uuid.Nil || ev.RunId != id.String() || ev.Sequence < 1 || ev.EventType == "" || ev.EventType == "control.failed" || ev.EventType == "control.timeout" || ev.EventType == "control.cancelled" || !json.Valid(ev.Payload) {
		return model.RunEvent{}, errors.New("invalid runtime event")
	}
	created, err := time.Parse(time.RFC3339Nano, ev.CreatedAt)
	if err != nil {
		return model.RunEvent{}, err
	}
	source := ev.Sequence
	rec := model.RunEvent{ID: eventID, RunID: id, RuntimeSequence: &source, EventType: ev.EventType, CreatedAt: created, Payload: ev.Payload}
	// Only allow public classifications across the Runtime boundary. Raw
	// provider errors must never reach run_events or runs.error.
	switch ev.EventType {
	case "run.failed", "step.failed", "run.timeout":
		var failure struct {
			PlanStepID string `json:"plan_step_id"`
			Attempt    int    `json:"attempt"`
			Code       string `json:"error_code"`
			Retryable  bool   `json:"retryable"`
		}
		if err := json.Unmarshal(ev.Payload, &failure); err != nil {
			return model.RunEvent{}, err
		}
		code, category, message := "RUNTIME_FAILED", "runtime_error", "Runtime execution failed"
		if ev.EventType == "run.timeout" {
			code, category, message = "RUNTIME_TIMEOUT", "timeout", "Runtime timed out"
		} else if failure.Code == "MODEL_REQUEST_FAILED" {
			code, category, message = "MODEL_REQUEST_FAILED", "model_error", "Model request failed"
		} else if failure.Code == "REVIEW_FAILED" || failure.Code == "REVIEW_REVISION_EXHAUSTED" || failure.Code == "STEP_BUDGET_EXHAUSTED" {
			code, category, message = failure.Code, "review_error", "Reviewer rejected the task result"
			failure.Retryable = false
			if code == "REVIEW_REVISION_EXHAUSTED" {
				message = "Review revision limit reached"
			}
			if code == "STEP_BUDGET_EXHAUSTED" {
				category, message = "budget_error", "Run step budget exhausted"
			}
		}
		public := map[string]any{"error": message, "error_code": code, "error_type": category, "source": "runtime", "retryable": failure.Retryable}
		if ev.EventType == "step.failed" && ev.StepId != "" && failure.PlanStepID != "" && failure.Attempt > 0 {
			public["plan_step_id"] = failure.PlanStepID
			public["execution_step_id"] = ev.StepId
			public["attempt"] = failure.Attempt
		}
		rec.Payload, _ = json.Marshal(public)
	}
	if ev.StepId != "" {
		rec.StepID = &ev.StepId
	}
	return rec, nil
}

func transition(from model.RunStatus, kind string) (model.RunStatus, error) {
	if terminal(from) {
		return from, errors.New("run already finished")
	}
	switch kind {
	case "run.created":
		if from == model.StatusPending {
			return from, nil
		}
	case "run.started":
		if from == model.StatusPending {
			return model.StatusRunning, nil
		}
	case "run.completed":
		if from == model.StatusRunning {
			return model.StatusCompleted, nil
		}
	case "run.failed", "control.failed":
		return model.StatusFailed, nil
	case "run.cancelled":
		return model.StatusCancelled, nil
	case "run.timeout", "control.timeout":
		return model.StatusTimeout, nil
	case "control.cancelled":
		return model.StatusCancelled, nil
	default:
		if from == model.StatusRunning {
			return from, nil
		}
	}
	return from, fmt.Errorf("invalid event %s while %s", kind, from)
}

// Serialize sequence checks and commit the event, Run and Task together.
func (s *Server) appendEvent(rec model.RunEvent) error {
	return s.record(context.Background(), "", rec, false)
}

func databaseFailure(err error) (string, bool) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "40001":
			return "serialization_failure", true
		case "40P01":
			return "deadlock_detected", true
		default:
			return "database_error", false
		}
	}
	return "event_write_failed", false
}

func (s *Server) record(ctx context.Context, worker string, rec model.RunEvent, retry bool) error {
	return s.retryDatabase(ctx, rec.RunID, func() error { return s.recordOnce(ctx, worker, rec, retry, nil) })
}

func (s *Server) retryDatabase(ctx context.Context, id uuid.UUID, operation func() error) error {
	// Both SQL states guarantee the previous transaction was aborted.
	// Never blindly replay an ambiguous connection/commit failure.
	for attempt := 0; ; attempt++ {
		err := operation()
		if err == nil {
			return nil
		}
		if _, transient := databaseFailure(err); !transient || attempt >= 2 {
			return err
		}
		s.log.Warn("retrying database operation", "run_id", id, "error", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((25 * time.Millisecond) << attempt):
		}
	}
}

func (s *Server) recordOnce(ctx context.Context, worker string, rec model.RunEvent, retry bool, approval *model.ApprovalRequest) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run model.Run
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&run, "id = ?", rec.RunID).Error; err != nil {
			return err
		}
		if run.WorkerID != worker {
			return errLeaseLost
		}
		if worker != "" {
			var valid bool
			if err := tx.Raw(`SELECT lease_until>clock_timestamp() FROM runs WHERE id=?`, run.ID).Scan(&valid).Error; err != nil {
				return err
			}
			if !valid {
				return errLeaseLost
			}
		}
		if err := commitEvent(tx, run, rec, retry); err != nil {
			return err
		}
		if approval != nil {
			return persistApproval(tx, run, approval)
		}
		return nil
	})
}

// All writers hold the Run lock until the ledger insert commits.
func appendLedger(tx *gorm.DB, rec model.RunEvent) error {
	if err := tx.Raw("SELECT COALESCE(MAX(sequence),0)+1 FROM run_events WHERE run_id=?", rec.RunID).Scan(&rec.Sequence).Error; err != nil {
		return err
	}
	return tx.Create(&rec).Error
}

func commitEvent(tx *gorm.DB, run model.Run, rec model.RunEvent, retry bool) error {
	if rec.RuntimeSequence != nil {
		var next int64
		if err := tx.Raw("SELECT COALESCE(MAX(runtime_sequence),0)+1 FROM run_events WHERE run_id=?", run.ID).Scan(&next).Error; err != nil {
			return err
		}
		if *rec.RuntimeSequence < next {
			// Compare JSONB semantically and timestamps at PostgreSQL precision.
			var identical bool
			err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM run_events
                WHERE run_id=? AND runtime_sequence=? AND id=? AND event_type=?
                  AND step_id IS NOT DISTINCT FROM ? AND payload=CAST(? AS jsonb)
                  AND created_at=?)`, run.ID, *rec.RuntimeSequence, rec.ID, rec.EventType, rec.StepID, string(rec.Payload), rec.CreatedAt.Truncate(time.Microsecond)).Scan(&identical).Error
			if err != nil {
				return err
			}
			if identical {
				return nil
			}
			return errors.New("conflicting event at existing sequence")
		} else if *rec.RuntimeSequence != next || (rec.EventType == "run.created" && next != 1) {
			return errors.New("unexpected event sequence")
		}
	}
	status, err := transition(run.Status, rec.EventType)
	if err != nil {
		return err
	}
	executionUncertain := false
	// No cross-attempt idempotency contract exists for tools. Even a
	// completed call may have effects which a fresh Agent would repeat.
	if status == model.StatusTimeout || status == model.StatusFailed {
		var exposed bool
		if err := tx.Raw(`SELECT EXISTS(SELECT FROM run_events WHERE run_id=? AND event_type='tool.called')`, run.ID).Scan(&exposed).Error; err != nil {
			return err
		}
		if exposed {
			retry = false
			if rec.EventType == "control.timeout" || rec.EventType == "control.failed" {
				executionUncertain = true
				status = model.StatusFailed
				rec.EventType = "control.failed"
				rec.Payload = json.RawMessage(`{"error":"Tool execution requires review before replay","error_code":"EXECUTION_UNCERTAIN","error_type":"execution_uncertain","retryable":false,"source":"worker"}`)
			}
		}
	}
	if err := appendLedger(tx, rec); err != nil {
		return err
	}
	// Take the task lock only after the potentially slow event insert. A
	// cancellation committed during that insert must win before any retry.
	// A late request cannot undo a completed execution. Preserve its
	// original event and result; cancellation fences failures and retries.
	if status == model.StatusFailed || status == model.StatusTimeout {
		var requested bool
		if err := tx.Raw(`SELECT cancel_requested FROM tasks WHERE id=? FOR UPDATE`, run.TaskID).Scan(&requested).Error; err != nil {
			return err
		}
		// Cancellation is audit information, not proof that a tool did nothing.
		run.CancelRequested = requested || run.CancelRequested
		if run.CancelRequested && !executionUncertain {
			status = model.StatusCancelled
			if err := tx.Exec(`UPDATE run_events SET event_type='control.cancelled',payload='{}',step_id=NULL WHERE id=?`, rec.ID).Error; err != nil {
				return err
			}
		}
	}
	if rec.StepID != nil {
		switch rec.EventType {
		case "step.started":
			if err := tx.Exec(`INSERT INTO run_steps(run_id,step_id,status,started_at) VALUES (?,?,'running',?)`, run.ID, *rec.StepID, rec.CreatedAt).Error; err != nil {
				return err
			}
		case "step.completed", "step.failed":
			if err := tx.Exec(`UPDATE run_steps SET status=?,finished_at=? WHERE run_id=? AND step_id=?`, rec.EventType[5:], rec.CreatedAt, run.ID, *rec.StepID).Error; err != nil {
				return err
			}
		}
	}
	if status == run.Status {
		return nil
	}
	changes := map[string]any{"status": status}
	if status == model.StatusRunning {
		changes["started_at"] = rec.CreatedAt
	}
	if terminal(status) {
		if status == model.StatusCancelled || run.CancelRequested {
			changes["cancel_requested"] = true
		}
		changes["finished_at"] = rec.CreatedAt
		changes["worker_id"] = nil
		changes["lease_until"] = nil
		if err := tx.Exec(`UPDATE run_steps SET status=?, finished_at=? WHERE run_id=? AND status='running'`, status, rec.CreatedAt, run.ID).Error; err != nil {
			return err
		}
	}
	if status == model.StatusFailed || status == model.StatusTimeout {
		var detail struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Payload, &detail); err != nil {
			return err
		}
		changes["error"] = detail.Error
	}
	if err := tx.Model(&run).Updates(changes).Error; err != nil {
		return err
	}
	if err := finishTask(tx, run, status, retry); err != nil {
		return err
	}
	if terminal(status) {
		return cancelPendingApprovals(tx, run.ID)
	}
	return nil
}
