package api

import (
	"context"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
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
	// Keep ExecuteRun open until the runtime acknowledges with run.cancelled.
	accepted, err := s.rt.CancelRun(ctx, run.ID.String(), "cancelled by user")
	if err != nil {
		c.JSON(502, gin.H{"error": "runtime unavailable"})
		return
	}
	c.JSON(200, gin.H{"accepted": accepted})
}
