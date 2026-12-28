package api

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

var retrySeconds = [...]int{2, 10, 30}
var errLeaseLost = errors.New("run lease lost")

func enqueue(tx *gorm.DB, run model.Run, delay int) error {
	if err := tx.Create(&run).Error; err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO run_outbox(run_id,available_at) VALUES (?,clock_timestamp()+make_interval(secs => ?))`, run.ID, delay).Error
}

// A new ID fences stale deliveries and keeps each attempt's ledger immutable.
func finishTask(tx *gorm.DB, run model.Run, status model.RunStatus, retry bool) error {
	changes := map[string]any{"status": status}
	if status == model.StatusFailed || status == model.StatusTimeout {
		if retry && !run.CancelRequested && run.AttemptCount <= len(retrySeconds) {
			id := uuid.New()
			next := model.Run{ID: id, TaskID: run.TaskID, AttemptCount: run.AttemptCount + 1, Workspace: filepath.Join(filepath.Dir(run.Workspace), id.String()), Prompt: run.Prompt, Model: run.Model, MaxSteps: run.MaxSteps, Status: model.StatusPending}
			if err := enqueue(tx, next, retrySeconds[run.AttemptCount-1]); err != nil {
				return err
			}
			changes["attempt_count"] = next.AttemptCount
			changes["status"] = model.StatusPending
			changes["workspace"] = next.Workspace
		} else {
			// commitEvent has resolved ordinary cancellations. Uncertain
			// executions still require review even when cancellation was requested.
			if err := tx.Exec(`INSERT INTO run_outbox(run_id,dead) VALUES (?,true)`, run.ID).Error; err != nil {
				return err
			}
		}
	}
	return tx.Model(&model.Task{}).Where("id = ?", run.TaskID).Updates(changes).Error
}

func (s *Server) claim(ctx context.Context, id uuid.UUID, worker string) (model.Run, error) {
	var run model.Run
	result := s.db.WithContext(ctx).Raw(`WITH eligible AS (
 SELECT t.id FROM tasks t JOIN runs r ON r.task_id=t.id
 WHERE r.id=? AND r.status='pending' AND r.worker_id IS NULL AND NOT t.cancel_requested
 FOR UPDATE OF t
 ) UPDATE runs SET worker_id=?, lease_until=clock_timestamp()+interval '60 seconds'
 WHERE task_id IN (SELECT id FROM eligible) AND id=? AND status='pending' AND worker_id IS NULL AND NOT cancel_requested
 AND NOT EXISTS (SELECT 1 FROM run_outbox WHERE run_id=runs.id AND available_at>clock_timestamp()) RETURNING *`, id, worker, id).Scan(&run)
	return run, result.Error
}

func (s *Server) renew(ctx context.Context, run model.Run) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE runs SET lease_until=clock_timestamp()+interval '60 seconds'
 WHERE id=? AND worker_id=? AND lease_until>clock_timestamp()`, run.ID, run.WorkerID)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errLeaseLost
	}
	return nil
}

// ProcessRun accepts duplicate deliveries. A crash after claim is handled by
// RecoverExpired even if the broker has already redelivered the message.
func (s *Server) ProcessRun(ctx context.Context, id uuid.UUID, worker string) error {
	run, err := s.claim(ctx, id, worker)
	if err != nil || run.ID == uuid.Nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	stopped := make(chan struct{})
	defer func() { cancel(); <-stopped }()
	go func() {
		defer close(stopped)
		poll := time.NewTicker(time.Second)
		defer poll.Stop()
		cancellations := poll.C
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cancellations:
				// API delivery is best effort. Keep the event stream open for any
				// already-running tool result and for the actual terminal event.
				probe, stop := context.WithTimeout(ctx, 2*time.Second)
				var requested bool
				err := s.db.WithContext(probe).Raw(`SELECT cancel_requested FROM tasks WHERE id=?`, run.TaskID).Scan(&requested).Error
				if err == nil && requested {
					var accepted bool
					accepted, err = s.rt.CancelRun(probe, run.ID.String(), "persistent task cancellation")
					if accepted && err == nil {
						cancellations = nil
						poll.Stop()
					}
				}
				stop()
				if err != nil && ctx.Err() == nil {
					s.log.Warn("cancel reconciliation", "run_id", run.ID, "error", err)
				}
			case <-ticker.C:
				beat, stop := context.WithTimeout(ctx, 10*time.Second)
				err := s.renew(beat, run)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return s.startRun(ctx, run)
}

func (s *Server) RecoverExpired(ctx context.Context) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var expired []model.Run
		if err := tx.Raw(`SELECT * FROM runs WHERE lease_until<=clock_timestamp() ORDER BY lease_until LIMIT 32 FOR UPDATE SKIP LOCKED`).Scan(&expired).Error; err != nil {
			return err
		}
		for _, run := range expired {
			// Classify tool exposure before applying either cancellation flag.
			if err := commitEvent(tx, run, interrupted(run.ID, "control.timeout"), true); err != nil {
				return err
			}
		}
		return nil
	})
}
