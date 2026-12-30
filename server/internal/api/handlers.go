// Package api implements the authenticated HTTP control plane.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	agentruntimev1 "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type Runtime interface {
	ExecuteRun(context.Context, *agentruntimev1.RunRequest, func() error, func(context.Context, string) (string, error), func(*agentruntimev1.RunEvent) error) error
	CancelRun(context.Context, string, string) (bool, error)
}

type Server struct {
	db   *gorm.DB
	rt   Runtime
	log  *slog.Logger
	root string
}

func New(db *gorm.DB, rt Runtime, log *slog.Logger, workspaceRoot string) *Server {
	return &Server{db: db, rt: rt, log: log, root: workspaceRoot}
}

func (s *Server) Register(r *gin.Engine) {
	v1 := r.Group("/api/v1")
	v1.Use(func(c *gin.Context) { c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20) })
	v1.POST("/auth/register", s.register)
	v1.POST("/auth/login", s.login)
	private := v1.Group("", s.authenticate)
	private.GET("/auth/me", s.currentUser)
	private.POST("/auth/logout", s.logout)
	private.POST("/projects", s.createProject)
	private.GET("/projects", s.listProjects)
	private.GET("/projects/:id", s.getProject)
	private.PATCH("/projects/:id", s.updateProject)
	private.DELETE("/projects/:id", s.deleteProject)
	private.POST("/projects/:id/tasks", s.createTask)
	private.GET("/projects/:id/tasks", s.listTasks)
	private.GET("/tasks/:id", s.getTask)
	private.GET("/tasks/:id/runs", s.listRuns)
	private.POST("/tasks/:id/cancel", s.cancelTask)
	private.GET("/runs/:id", s.getRun)
	private.GET("/runs/:id/events", s.listEvents)
	private.GET("/runs/:id/events/stream", s.streamEvents)
	private.GET("/runs/:id/steps", s.listSteps)
	private.POST("/approvals/:id/approve", s.approve)
	private.POST("/approvals/:id/reject", s.reject)
	private.POST("/runs/:id/cancel", s.cancelRun)
}

func invalid(c *gin.Context) { c.AbortWithStatusJSON(400, gin.H{"error": "invalid request"}) }
func unauthorized(c *gin.Context) {
	c.AbortWithStatusJSON(401, gin.H{"error": "invalid credentials or session"})
}
func (s *Server) failure(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.AbortWithStatusJSON(404, gin.H{"error": "not found"})
		return
	}
	s.log.Error("request failed", "route", c.FullPath(), "error", err)
	c.AbortWithStatusJSON(500, gin.H{"error": "internal error"})
}
func userID(c *gin.Context) uuid.UUID { return c.MustGet("userID").(uuid.UUID) }
func paramID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil || id == uuid.Nil {
		invalid(c)
		return uuid.Nil, false
	}
	return id, true
}
