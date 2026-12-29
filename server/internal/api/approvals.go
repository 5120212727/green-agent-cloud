package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type approvalResult struct {
	ID               uuid.UUID            `json:"id"`
	RunID            uuid.UUID            `json:"run_id"`
	StepID           *string              `json:"step_id,omitempty"`
	ToolCallID       string               `json:"tool_call_id"`
	Status           model.ApprovalStatus `json:"status"`
	ResolvedBy       *uuid.UUID           `json:"resolved_by"`
	ResolvedAt       *time.Time           `json:"resolved_at"`
	ResolutionReason *string              `json:"resolution_reason,omitempty"`
}

func decisionReason(body io.Reader) (string, bool) {
	raw, err := io.ReadAll(body) // bounded by the API group's MaxBytesReader
	if err != nil || !utf8.Valid(raw) {
		return "", false
	}
	raw = bytes.Trim(raw, " \r\n\t")
	if len(raw) == 0 {
		return "", true
	}
	if !json.Valid(raw) || raw[0] != '{' {
		return "", false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return "", false
	}
	if !dec.More() {
		return "", true
	}
	key, err := dec.Token()
	if err != nil || key != "reason" {
		return "", false
	}
	var reason *string
	if dec.Decode(&reason) != nil || reason == nil || dec.More() || strings.ContainsRune(*reason, 0) || utf8.RuneCountInString(*reason) > 2000 {
		return "", false
	}
	return strings.TrimSpace(*reason), true
}

func cancelPendingApprovals(tx *gorm.DB, id uuid.UUID) error {
	return tx.Exec(`UPDATE approval_requests SET status='cancelled', resolved_at=GREATEST(clock_timestamp(),requested_at)
 WHERE run_id=? AND status='pending'`, id).Error
}

var errApprovalConflict = errors.New("approval decision unavailable")

func (s *Server) approve(c *gin.Context) { s.resolveApproval(c, model.ApprovalApproved) }
func (s *Server) reject(c *gin.Context)  { s.resolveApproval(c, model.ApprovalRejected) }

func (s *Server) resolveApproval(c *gin.Context, decision model.ApprovalStatus) {
	id, ok := paramID(c)
	if !ok {
		return
	}
	reason, ok := decisionReason(c.Request.Body)
	if !ok {
		invalid(c)
		return
	}
	actor := userID(c)
	var a model.ApprovalRequest
	err := s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		// Lock Run before Approval. Cancellation of a leased run locks Task and
		// pending approvals only; never acquire a Task lock on this path.
		var run model.Run
		lock := clause.Locking{Strength: "UPDATE"}
		if err := tx.Clauses(lock).Where("task_id IN (?)", s.ownedTasks(c).Select("id")).
			First(&run, "id=(SELECT run_id FROM approval_requests WHERE id=?)", id).Error; err != nil {
			return err
		}
		if err := tx.Clauses(lock).Omit("arguments").First(&a, "id=? AND run_id=?", id, run.ID).Error; err != nil {
			return err
		}
		var task struct {
			Status          model.RunStatus
			CancelRequested bool
		}
		if err := tx.Table("tasks").Select("status,cancel_requested").Where("id=? AND project_id IN (?)", run.TaskID, ownedProjects(tx, actor).Select("id")).Take(&task).Error; err != nil {
			return err
		}
		if a.Status == decision {
			return nil
		}
		if !a.IsPending() || terminal(run.Status) || terminal(task.Status) || run.CancelRequested || task.CancelRequested {
			return errApprovalConflict
		}
		at := time.Now().UTC().Truncate(time.Microsecond)
		if err := a.Resolve(decision, actor, reason, at); err != nil {
			return err
		}
		result := tx.Model(&model.ApprovalRequest{}).Where("id=? AND status='pending'", id).Updates(map[string]any{
			"status": decision, "resolved_at": at, "resolved_by": actor, "resolution_reason": a.ResolutionReason,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errApprovalConflict
		}
		payload, err := json.Marshal(gin.H{"approval_id": id, "status": decision, "resolved_by": actor, "reason": a.ResolutionReason})
		if err != nil {
			return err
		}
		return appendLedger(tx, model.RunEvent{ID: uuid.New(), RunID: run.ID, StepID: a.StepID, EventType: "approval." + string(decision), CreatedAt: at, Payload: payload})
	})
	if errors.Is(err, errApprovalConflict) {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, approvalResult{ID: a.ID, RunID: a.RunID, StepID: a.StepID, ToolCallID: a.ToolCallID, Status: a.Status, ResolvedBy: a.ResolvedBy, ResolvedAt: a.ResolvedAt, ResolutionReason: a.ResolutionReason})
}
