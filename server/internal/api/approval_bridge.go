package api

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The runtime ledger id also identifies the decision on this guarded stream.
func (s *Server) recordApproval(ctx context.Context, worker string, rec model.RunEvent, arguments []byte) error {
	var info struct {
		ID        string             `json:"approval_id"`
		Call      string             `json:"tool_call_id"`
		Name      string             `json:"tool_name"`
		Risk      model.ApprovalRisk `json:"risk_level"`
		Plan      string             `json:"plan_step_id,omitempty"`
		Execution string             `json:"execution_step_id,omitempty"`
		Attempt   int                `json:"attempt,omitempty"`
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(rec.Payload, &info) != nil || info.ID != rec.ID.String() || json.Unmarshal(arguments, &args) != nil || args == nil {
		return errors.New("invalid approval request")
	}
	a, err := model.NewApprovalRequest(rec.RunID, rec.StepID, info.Call, info.Name, arguments, info.Risk, rec.CreatedAt)
	if err != nil {
		return err
	}
	a.ID = rec.ID
	rec.Payload, err = json.Marshal(info)
	if err != nil {
		return err
	}
	return s.retryDatabase(ctx, rec.RunID, func() error { return s.recordOnce(ctx, worker, rec, false, &a) })
}

func persistApproval(tx *gorm.DB, run model.Run, a *model.ApprovalRequest) error {
	// Serialize creation with cancellation, which also holds Task while closing requests.
	var task struct {
		Status          model.RunStatus
		CancelRequested bool
	}
	if err := tx.Table("tasks").Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status", "cancel_requested").Take(&task, "id=?", run.TaskID).Error; err != nil {
		return err
	}
	var same bool
	existing := tx.Raw(`SELECT arguments=CAST(? AS jsonb) FROM approval_requests WHERE id=? AND run_id=?`, string(a.Arguments), a.ID, run.ID).Scan(&same)
	if existing.Error != nil {
		return existing.Error
	}
	if existing.RowsAffected != 0 {
		if !same {
			return errors.New("conflicting approval arguments")
		}
		return nil
	}
	if task.CancelRequested || run.CancelRequested || terminal(task.Status) || run.Status != model.StatusRunning {
		return errApprovalConflict
	}
	return tx.Create(a).Error
}

// Poll without holding a transaction. ProcessRun maintains the lease and bounds the wait.
func (s *Server) waitApproval(ctx context.Context, run model.Run, id string) (string, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		var row struct {
			Status    model.ApprovalStatus
			Cancelled bool
			Valid     bool
		}
		err := s.db.WithContext(ctx).Raw(`SELECT a.status, t.cancel_requested OR r.cancel_requested AS cancelled,
 r.worker_id=? AND r.lease_until>clock_timestamp() AND r.status='running' AND t.status='running' AS valid
 FROM approval_requests a JOIN runs r ON r.id=a.run_id JOIN tasks t ON t.id=r.task_id
 WHERE a.id=? AND r.id=?`, run.WorkerID, id, run.ID).Take(&row).Error
		if err != nil {
			return "", err
		}
		if !row.Valid {
			return "", errLeaseLost
		}
		if row.Cancelled {
			return "", context.Canceled
		}
		switch row.Status {
		case model.ApprovalApproved, model.ApprovalRejected:
			return string(row.Status), nil
		case model.ApprovalPending:
		default:
			return "", errApprovalConflict
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}
