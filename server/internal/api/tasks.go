package api

import (
	"errors"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"path/filepath"
	"strings"
)

func lockProject(tx *gorm.DB, owner, id uuid.UUID) (model.Project, error) {
	var project model.Project
	err := ownedProjects(tx, owner).Clauses(clause.Locking{Strength: "UPDATE"}).First(&project, "id = ?", id).Error
	return project, err
}

var errKeyConflict = errors.New("idempotency key already used for a different task")

type taskInput struct {
	Title    string  `json:"title" binding:"max=255"`
	Prompt   string  `json:"prompt" binding:"required,max=100000"`
	Branch   string  `json:"branch" binding:"max=255"`
	Model    string  `json:"model" binding:"max=255"`
	MaxSteps int     `json:"max_steps" binding:"min=0,max=500"`
	Key      *string `json:"idempotency_key" binding:"omitempty,max=255"`
}

func (s *Server) createTask(c *gin.Context) {
	id, ok := paramID(c)
	if !ok {
		return
	}
	var req taskInput
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Prompt) == "" {
		invalid(c)
		return
	}
	if req.Title == "" {
		title := []rune(strings.TrimSpace(req.Prompt))
		req.Title = string(title[:min(len(title), 120)])
	}
	if req.Key != nil {
		key := strings.TrimSpace(*req.Key)
		if key == "" {
			invalid(c)
			return
		}
		req.Key = &key
	}
	owner := userID(c)
	var task model.Task
	var run model.Run
	var created bool
	err := s.db.Transaction(func(tx *gorm.DB) error {
		project, err := lockProject(tx, owner, id)
		if err != nil {
			return err
		}
		if req.Branch == "" {
			req.Branch = project.DefaultBranch
		}
		runID := uuid.New()
		workspace := filepath.Join(s.root, owner.String(), id.String(), runID.String())
		task = model.Task{AttemptCount: 1, ID: uuid.New(), CreatorID: owner, ProjectID: id, Title: req.Title, Branch: req.Branch, Prompt: req.Prompt, Workspace: workspace, Model: req.Model, MaxSteps: req.MaxSteps, Status: model.StatusPending, IdempotencyKey: req.Key}
		result := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "project_id"}, {Name: "idempotency_key"}}, DoNothing: true}).Create(&task)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			task = model.Task{}
			if err := tx.Where("project_id = ? AND idempotency_key = ?", id, *req.Key).First(&task).Error; err != nil {
				return err
			}
			if task.Prompt != req.Prompt || task.Title != req.Title || task.Model != req.Model || task.MaxSteps != req.MaxSteps || task.Branch != req.Branch {
				return errKeyConflict
			}
			return tx.Where("task_id = ?", task.ID).Order("created_at ASC").First(&run).Error
		}
		created = true
		run = model.Run{AttemptCount: 1, ID: runID, TaskID: task.ID, Status: model.StatusPending, Workspace: workspace, Prompt: req.Prompt, Model: req.Model, MaxSteps: req.MaxSteps}
		return enqueue(tx, run, 0)
	})
	if errors.Is(err, errKeyConflict) {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	if err != nil {
		s.failure(c, err)
		return
	}
	code := 200
	if created {
		code = 201

	}
	c.JSON(code, gin.H{"task_id": task.ID, "run_id": run.ID})
}

func (s *Server) listTasks(c *gin.Context) {
	project, ok := s.project(c)
	if !ok {
		return
	}
	var tasks []model.Task
	if err := s.db.Where("project_id = ?", project.ID).Order("created_at DESC").Find(&tasks).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"tasks": tasks})
}

func (s *Server) ownedTasks(c *gin.Context) *gorm.DB {
	projects := ownedProjects(s.db, userID(c)).Select("id")
	return s.db.Model(&model.Task{}).Where("project_id IN (?)", projects)
}
func (s *Server) task(c *gin.Context) (model.Task, bool) {
	var task model.Task
	id, ok := paramID(c)
	if !ok {
		return task, false
	}
	if err := s.ownedTasks(c).First(&task, "id = ?", id).Error; err != nil {
		s.failure(c, err)
		return task, false
	}
	return task, true
}
func (s *Server) getTask(c *gin.Context) {
	if task, ok := s.task(c); ok {
		c.JSON(200, task)
	}
}
func (s *Server) listRuns(c *gin.Context) {
	task, ok := s.task(c)
	if !ok {
		return
	}
	var runs []model.Run
	if err := s.db.Where("task_id = ?", task.ID).Order("created_at ASC").Find(&runs).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"runs": runs})
}
