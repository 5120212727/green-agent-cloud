// Package api implements the HTTP control plane.
//
// Endpoints (all under /api/v1):
//
//	POST  /tasks            create a task and start a run
//	GET   /runs/{id}        fetch a run's status
//	GET   /runs/{id}/events list a run's events (?after=sequence)
//	POST  /runs/{id}/cancel cancel an in-flight run
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"

	agentruntimev1 "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	runtimeclient "github.com/5120212727/green-agent-cloud/server/internal/runtime"
)

// Server holds the dependencies shared by every handler.
type Server struct {
	db  *gorm.DB
	rt  *runtimeclient.Client
	log *slog.Logger

	mu      sync.Mutex
	cancels map[uuid.UUID]func() // run id -> stream cancel
}

// New builds the handler server.
func New(db *gorm.DB, rt *runtimeclient.Client, log *slog.Logger) *Server {
	return &Server{
		db:      db,
		rt:      rt,
		log:     log,
		cancels: make(map[uuid.UUID]func()),
	}
}

// Register mounts all routes on the router.
func (s *Server) Register(r *gin.Engine) {
	v1 := r.Group("/api/v1")
	v1.POST("/tasks", s.createTask)
	v1.GET("/runs/:id", s.getRun)
	v1.GET("/runs/:id/events", s.listEvents)
	v1.POST("/runs/:id/cancel", s.cancelRun)
}

// createTaskRequest is the JSON body for POST /tasks.
type createTaskRequest struct {
	Workspace string `json:"workspace" binding:"required"`
	Prompt    string `json:"prompt" binding:"required"`
	Model     string `json:"model"`
	MaxSteps  int    `json:"max_steps"`
}

// createTask persists a task and its first run, then starts the runtime and
// consumes the event stream asynchronously, persisting each event.
func (s *Server) createTask(c *gin.Context) {
	var req createTaskRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	now := time.Now()
	task := model.Task{
		ID:        uuid.New(),
		Workspace: req.Workspace,
		Prompt:    req.Prompt,
		Model:     req.Model,
		MaxSteps:  req.MaxSteps,
		CreatedAt: now,
	}
	run := model.Run{
		ID:        uuid.New(),
		TaskID:    task.ID,
		Status:    model.StatusPending,
		Workspace: req.Workspace,
		Prompt:    req.Prompt,
		Model:     req.Model,
		MaxSteps:  req.MaxSteps,
		CreatedAt: now,
	}

	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		return tx.Create(&run).Error
	}); err != nil {
		s.log.Error("persist task/run", "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "persist failed"})
		return
	}

	// Start the runtime asynchronously; the HTTP response returns once the
	// task and run are persisted, not when the run finishes.
	go s.startRun(run)

	c.JSON(http.StatusCreated, gin.H{
		"task_id": task.ID,
		"run_id":  run.ID,
	})
}

// startRun executes the run on the Python runtime and persists the streamed
// events and the terminal status.
func (s *Server) startRun(run model.Run) {
	ctx := context.Background()
	req := &agentruntimev1.RunRequest{
		RunId:     run.ID.String(),
		TaskId:    run.TaskID.String(),
		Workspace: run.Workspace,
		Prompt:    run.Prompt,
		Model:     run.Model,
		MaxSteps:  int32(run.MaxSteps),
	}

	events, cancel, err := s.rt.ExecuteRun(ctx, req)
	if err != nil {
		s.log.Error("start run", "run_id", run.ID, "error", err)
		s.failRun(run.ID, err.Error())
		return
	}

	s.mu.Lock()
	s.cancels[run.ID] = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.cancels, run.ID)
		s.mu.Unlock()
		cancel()
	}()

	if err := s.setStatus(run.ID, model.StatusRunning, nil); err != nil {
		s.log.Error("mark running", "run_id", run.ID, "error", err)
	}

	for ev := range events {
		s.persistEvent(run.ID, ev)
		s.transition(run.ID, ev.GetEventType())
	}
}

// persistEvent stores one RunEvent, deriving its id/step_id from the proto.
func (s *Server) persistEvent(runID uuid.UUID, ev *agentruntimev1.RunEvent) {
	var stepID *string
	if sid := ev.GetStepId(); sid != "" {
		stepID = &sid
	}
	rec := model.RunEvent{
		ID:        uuid.New(),
		RunID:     runID,
		Sequence:  ev.GetSequence(),
		EventType: ev.GetEventType(),
		StepID:    stepID,
		Payload:   ev.GetPayload(),
	}
	// created_at comes from the runtime (UTC ISO-8601); fall back to now.
	if t, err := time.Parse(time.RFC3339Nano, ev.GetCreatedAt()); err == nil {
		rec.CreatedAt = t
	} else {
		rec.CreatedAt = time.Now()
	}
	if err := s.db.Create(&rec).Error; err != nil {
		s.log.Error("persist event", "run_id", runID, "error", err)
	}
}

// transition updates the run status from terminal lifecycle events.
func (s *Server) transition(runID uuid.UUID, eventType string) {
	switch eventType {
	case "run.started":
		_ = s.setStarted(runID)
	case "run.completed":
		_ = s.setStatus(runID, model.StatusCompleted, nil)
	case "run.failed":
		_ = s.setStatus(runID, model.StatusFailed, nil)
	case "run.cancelled":
		_ = s.setStatus(runID, model.StatusCancelled, nil)
	}
}

func (s *Server) setStarted(runID uuid.UUID) error {
	now := time.Now()
	return s.db.Model(&model.Run{}).
		Where("id = ?", runID).
		Updates(map[string]any{
			"status":     model.StatusRunning,
			"started_at": &now,
		}).Error
}

func (s *Server) setStatus(runID uuid.UUID, status model.RunStatus, finished *time.Time) error {
	now := time.Now()
	updates := map[string]any{"status": status}
	if finished != nil {
		updates["finished_at"] = finished
	} else if status == model.StatusCompleted || status == model.StatusFailed || status == model.StatusCancelled || status == model.StatusTimeout {
		updates["finished_at"] = &now
	}
	return s.db.Model(&model.Run{}).Where("id = ?", runID).Updates(updates).Error
}

func (s *Server) failRun(runID uuid.UUID, reason string) {
	if err := s.db.Model(&model.Run{}).
		Where("id = ?", runID).
		Updates(map[string]any{
			"status":      model.StatusFailed,
			"error":       reason,
			"finished_at": time.Now(),
		}).Error; err != nil {
		s.log.Error("fail run", "run_id", runID, "error", err)
	}
}

// getRun returns a run's current status.
func (s *Server) getRun(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run id"})
		return
	}
	var run model.Run
	if err := s.db.First(&run, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "run not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, run)
}

// listEvents returns a run's events, optionally replaying from ?after=N.
func (s *Server) listEvents(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run id"})
		return
	}
	var after int64
	if a := c.Query("after"); a != "" {
		parsed, err := strconv.ParseInt(a, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid after"})
			return
		}
		after = parsed
	}

	var events []model.RunEvent
	q := s.db.Where("run_id = ?", id)
	if after > 0 {
		q = q.Where("sequence > ?", after)
	}
	if err := q.Order("sequence asc").Find(&events).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if events == nil {
		events = []model.RunEvent{}
	}
	c.JSON(http.StatusOK, gin.H{"events": events})
}

// cancelRun cancels an in-flight run, preferring a live stream cancel and
// falling back to the runtime's CancelRun RPC.
func (s *Server) cancelRun(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid run id"})
		return
	}

	s.mu.Lock()
	cancel, ok := s.cancels[id]
	s.mu.Unlock()

	if ok {
		cancel()
	}

	accepted, err := s.rt.CancelRun(context.Background(), id.String(), "cancelled by user")
	if err != nil {
		s.log.Error("cancel run", "run_id", id, "error", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if ok || accepted {
		_ = s.setStatus(id, model.StatusCancelled, nil)
	}
	c.JSON(http.StatusOK, gin.H{"accepted": ok || accepted})
}
