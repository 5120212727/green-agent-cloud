package api

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type approvalDecision struct {
	Reason string `json:"reason" binding:"max=2000"`
}

var errApprovalAlreadyResolved = errors.New("approval request already resolved")

func (s *Server) approve(c *gin.Context) { s.resolveApproval(c, model.ApprovalApproved) }
func (s *Server) reject(c *gin.Context)  { s.resolveApproval(c, model.ApprovalRejected) }

func (s *Server) resolveApproval(c *gin.Context, decision model.ApprovalStatus) {
	id, ok := paramID(c)
	if !ok {
		return
	}
	var req approvalDecision
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		invalid(c)
		return
	}
	actor := userID(c)
	var approval model.ApprovalRequest
	err := s.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		// Scope the locked row to the caller's projects so a foreign approval
		// remains indistinguishable from a missing ID.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND run_id IN (SELECT r.id FROM runs r JOIN tasks t ON t.id=r.task_id JOIN projects p ON p.id=t.project_id WHERE p.owner_id=?)", id, actor).
			First(&approval).Error; err != nil {
			return err
		}
		if approval.Status == decision {
			return nil // Replaying the same decision never appends a second event.
		}
		if !approval.IsPending() {
			return errApprovalAlreadyResolved
		}
		at := time.Now().UTC()
		if err := approval.Resolve(decision, actor, strings.TrimSpace(req.Reason), at); err != nil {
			return err
		}
		// Worker event writes lock the Run row too. Taking this lock before
		// allocating a sequence keeps the approval event inside the same ledger.
		var run model.Run
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&run, "id = ?", approval.RunID).Error; err != nil {
			return err
		}
		result := tx.Model(&model.ApprovalRequest{}).
			Where("id = ? AND status = ?", approval.ID, model.ApprovalPending).
			Updates(map[string]any{"status": approval.Status, "resolved_at": approval.ResolvedAt, "resolved_by": approval.ResolvedBy, "resolution_reason": approval.ResolutionReason})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errApprovalAlreadyResolved
		}
		var next int64
		if err := tx.Raw("SELECT COALESCE(MAX(sequence),0)+1 FROM run_events WHERE run_id=?", run.ID).Scan(&next).Error; err != nil {
			return err
		}
		payload, err := json.Marshal(gin.H{"approval_id": approval.ID, "status": decision, "resolved_by": actor, "reason": approval.ResolutionReason})
		if err != nil {
			return err
		}
		return tx.Create(&model.RunEvent{ID: uuid.New(), RunID: run.ID, Sequence: next, EventType: "approval." + string(decision), CreatedAt: at, Payload: payload}).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		s.failure(c, err)
		return
	}
	if errors.Is(err, errApprovalAlreadyResolved) {
		c.JSON(409, gin.H{"error": "approval request already resolved"})
		return
	}
	if err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, approval)
}
