package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"net/http"
	"strconv"
	"time"
)

func (s *Server) run(c *gin.Context) (model.Run, bool) {
	var run model.Run
	id, ok := paramID(c)
	if !ok {
		return run, false
	}
	if err := s.db.WithContext(c.Request.Context()).Where("task_id IN (?)", s.ownedTasks(c).Select("id")).First(&run, "id = ?", id).Error; err != nil {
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
	if err := s.db.WithContext(c.Request.Context()).Where("run_id = ? AND sequence > ?", run.ID, after).Order("sequence ASC").Limit(limit + 1).Find(&events).Error; err != nil {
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

// streamEvents replays the persisted event ledger and then tails it until the
// run reaches a terminal state or the client disconnects. PostgreSQL remains
// the source of truth; polling is deliberately used as a fallback-safe first
// implementation so a dropped notification can never lose an event.
func (s *Server) streamEvents(c *gin.Context) {
	run, ok := s.run(c)
	if !ok {
		return
	}
	after, ok := streamCursor(c)
	if !ok {
		invalid(c)
		return
	}
	session := c.MustGet("session").(model.Session)
	var events []model.RunEvent
	if err := s.db.WithContext(c.Request.Context()).Where("run_id = ? AND sequence > ?", run.ID, after).Order("sequence ASC").Find(&events).Error; err != nil {
		s.failure(c, err)
		return
	}
	if !s.sessionActive(c.Request.Context(), session) {
		unauthorized(c)
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "streaming unsupported"})
		return
	}
	write := func(batch []model.RunEvent) error {
		for _, event := range batch {
			data, err := json.Marshal(event)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", event.Sequence, event.EventType, data); err != nil {
				return err
			}
			after = event.Sequence
		}
		if len(batch) > 0 {
			flusher.Flush()
		}
		return nil
	}
	terminal := func() bool {
		return run.Status == model.StatusCompleted || run.Status == model.StatusFailed || run.Status == model.StatusCancelled || run.Status == model.StatusTimeout
	}
	for {
		if err := write(events); err != nil {
			return
		}
		if terminal() {
			_, _ = fmt.Fprintf(c.Writer, "event: stream.end\ndata: %s\n\n", jsonString(map[string]any{"status": run.Status}))
			flusher.Flush()
			return
		}
		select {
		case <-c.Request.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		if err := s.db.WithContext(c.Request.Context()).First(&run, "id = ?", run.ID).Error; err != nil {
			return
		}
		events = nil
		if err := s.db.WithContext(c.Request.Context()).Where("run_id = ? AND sequence > ?", run.ID, after).Order("sequence ASC").Find(&events).Error; err != nil {
			return
		}
		// Recheck authorization after all blocking reads and immediately before
		// sending this batch, closing the revocation window around the query.
		if !s.sessionActive(c.Request.Context(), session) {
			return
		}
	}
}

func streamCursor(c *gin.Context) (int64, bool) {
	afterValue, afterSet := c.GetQuery("after")
	lastID := c.GetHeader("Last-Event-ID")
	if lastID != "" {
		if cursor, err := strconv.ParseInt(lastID, 10, 64); err == nil && cursor >= 0 {
			return cursor, true
		}
		if !afterSet {
			return 0, false
		}
	}
	if !afterSet || afterValue == "" {
		return 0, true
	}
	cursor, err := strconv.ParseInt(afterValue, 10, 64)
	if err != nil || cursor < 0 {
		return 0, false
	}
	return cursor, true
}

func (s *Server) sessionActive(ctx context.Context, session model.Session) bool {
	var count int64
	err := s.db.WithContext(ctx).Model(&model.Session{}).
		Where("token_hash = ? AND expires_at > now()", session.TokenHash).
		Count(&count).Error
	return err == nil && count == 1
}

func jsonString(value any) string {
	b, _ := json.Marshal(value)
	return string(b)
}

func (s *Server) cancelTask(c *gin.Context) {
	task, ok := s.task(c)
	if !ok {
		return
	}
	s.requestCancel(c, task.ID, uuid.Nil)
}
func (s *Server) cancelRun(c *gin.Context) {
	if run, ok := s.run(c); ok {
		s.requestCancel(c, run.TaskID, run.ID)
	}
}
func (s *Server) requestCancel(c *gin.Context, taskID, target uuid.UUID) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	accepted, err := s.cancelAttempt(ctx, taskID, target)
	if err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"accepted": accepted})
}

// The task row serializes cancellation with admission and retry creation.
// Only unclaimed runs can be locked here: active writers hold Run before Task.
func (s *Server) cancelAttempt(ctx context.Context, taskID, target uuid.UUID) (bool, error) {
	var run model.Run
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var state model.RunStatus
		if err := tx.Raw(`SELECT status FROM tasks WHERE id=? FOR UPDATE`, taskID).Scan(&state).Error; err != nil || terminal(state) {
			return err
		}
		if err := tx.Where("task_id=?", taskID).Order("attempt_count DESC,created_at DESC").First(&run).Error; err != nil {
			return err
		}
		if terminal(run.Status) || (target != uuid.Nil && target != run.ID) {
			run = model.Run{}
			return nil
		}
		if err := tx.Exec(`UPDATE tasks SET cancel_requested=true WHERE id=?`, taskID).Error; err != nil {
			return err
		}
		if run.WorkerID != "" {
			// Never wait on an active worker's Run lock while holding Task.
			return cancelPendingApprovals(tx, run.ID)
		}
		// Claim also locks Task first, so this attempt remains unclaimed.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&run, "id=?", run.ID).Error; err != nil {
			return err
		}
		if terminal(run.Status) {
			run = model.Run{}
			return nil
		}
		if err := tx.Exec(`DELETE FROM run_outbox WHERE run_id=? AND NOT dead`, run.ID).Error; err != nil {
			return err
		}
		return commitEvent(tx, run, interrupted(run.ID, "control.cancelled"), false)
	})
	if err != nil || run.ID == uuid.Nil {
		return false, err
	}
	if run.WorkerID != "" {
		// An unknown run is either awaiting admission or already finished.
		// The durable intent fences admission and any subsequent retry.
		notify, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		if _, err := s.rt.CancelRun(notify, run.ID.String(), "cancelled by user"); err != nil {
			s.log.Warn("cancel persisted; worker will retry delivery", "run_id", run.ID, "error", err)
		}
	}
	return true, nil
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
