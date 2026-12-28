package api

import (
	"context"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strconv"
	"time"
)

func (s *Server) run(c *gin.Context) (model.Run, bool) {
	var run model.Run
	id, ok := paramID(c)
	if !ok {
		return run, false
	}
	if err := s.db.Where("task_id IN (?)", s.ownedTasks(c).Select("id")).First(&run, "id = ?", id).Error; err != nil {
		s.failure(c, err)
		return run, false
	}
	return run, true
}
func (s *Server) getRun(c *gin.Context) {
	if run, ok := s.run(c); ok {
		c.JSON(200, run)
	}
}
func (s *Server) listEvents(c *gin.Context) {
	run, ok := s.run(c)
	if !ok {
		return
	}
	after, err := strconv.ParseInt(c.DefaultQuery("after", "0"), 10, 64)
	if err != nil || after < 0 {
		invalid(c)
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "100"))
	if err != nil || limit < 1 || limit > 500 {
		invalid(c)
		return
	}
	var events []model.RunEvent
	if err := s.db.Where("run_id = ? AND sequence > ?", run.ID, after).Order("sequence ASC").Limit(limit + 1).Find(&events).Error; err != nil {
		s.failure(c, err)
		return
	}
	more := len(events) > limit
	if more {
		events = events[:limit]
	}
	if len(events) > 0 {
		after = events[len(events)-1].Sequence
	}
	c.JSON(200, gin.H{"events": events, "next_after": after, "has_more": more})
}
func (s *Server) cancelTask(c *gin.Context) {
	task, ok := s.task(c)
	if !ok {
		return
	}
	var run model.Run
	if err := s.db.Where("task_id = ?", task.ID).Order("created_at DESC").First(&run).Error; err != nil {
		s.failure(c, err)
		return
	}
	s.requestCancel(c, run)
}
func (s *Server) cancelRun(c *gin.Context) {
	if run, ok := s.run(c); ok {
		s.requestCancel(c, run)
	}
}
func (s *Server) requestCancel(c *gin.Context, run model.Run) {
	if terminal(run.Status) {
		c.JSON(200, gin.H{"accepted": false})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	if run.Status == model.StatusPending {
		accepted := false
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&run, "id=?", run.ID).Error; err != nil {
				return err
			}
			if run.Status != model.StatusPending {
				return nil
			}
			accepted = true
			if run.WorkerID != "" {
				return tx.Model(&run).Update("cancel_requested", true).Error
			}
			if err := tx.Exec("DELETE FROM run_outbox WHERE run_id=? AND NOT dead", run.ID).Error; err != nil {
				return err
			}
			return commitEvent(tx, run, interrupted(run.ID, "control.cancelled"), false)
		})
		if err != nil {
			s.failure(c, err)
			return
		}
		if accepted && run.WorkerID != "" {
			_, _ = s.rt.CancelRun(ctx, run.ID.String(), "cancelled before start")
		}
		if accepted || terminal(run.Status) {
			c.JSON(200, gin.H{"accepted": accepted})
			return
		}
	}
	// Keep ExecuteRun open until the runtime acknowledges with run.cancelled.
	accepted, err := s.rt.CancelRun(ctx, run.ID.String(), "cancelled by user")
	if err != nil {
		c.JSON(502, gin.H{"error": "runtime unavailable"})
		return
	}
	if accepted {
		// Do not block the control RPC behind a slow event writer.
		result := s.db.WithContext(ctx).Exec(`INSERT INTO run_cancellations(run_id) VALUES (?) ON CONFLICT DO NOTHING`, run.ID)
		if result.Error != nil {
			s.failure(c, result.Error)
			return
		}
	}
	c.JSON(200, gin.H{"accepted": accepted})
}

func (s *Server) listSteps(c *gin.Context) {
	run, ok := s.run(c)
	if !ok {
		return
	}
	var steps []model.RunStep
	if err := s.db.Where("run_id=?", run.ID).Order("started_at,step_id").Find(&steps).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"steps": steps})
}
