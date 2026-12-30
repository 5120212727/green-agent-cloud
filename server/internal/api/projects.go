package api

import (
	"encoding/json"
	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"strings"
)

type projectInput struct {
	Name          *string `json:"name" binding:"omitempty,max=160"`
	RepositoryURL *string `json:"repository_url" binding:"omitempty,max=2048"`
	DefaultBranch *string `json:"default_branch" binding:"omitempty,max=255"`
}

func (req projectInput) changes() (map[string]any, bool) {
	for _, field := range []*string{req.Name, req.RepositoryURL, req.DefaultBranch} {
		if field != nil && strings.ContainsRune(*field, '\x00') {
			return nil, false
		}
	}
	values := map[string]any{}
	if req.Name != nil {
		if strings.TrimSpace(*req.Name) == "" {
			return nil, false
		}
		values["name"] = strings.TrimSpace(*req.Name)
	}
	if req.RepositoryURL != nil {
		values["repository_url"] = strings.TrimSpace(*req.RepositoryURL)
	}
	if req.DefaultBranch != nil {
		if strings.TrimSpace(*req.DefaultBranch) == "" {
			return nil, false
		}
		values["default_branch"] = strings.TrimSpace(*req.DefaultBranch)
	}
	return values, len(values) > 0
}

func (s *Server) createProject(c *gin.Context) {
	var req struct {
		projectInput
		Key *string `json:"idempotency_key" binding:"omitempty,max=128"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Name == nil {
		invalid(c)
		return
	}
	if _, ok := req.changes(); !ok {
		invalid(c)
		return
	}
	project := model.Project{ID: uuid.New(), OwnerID: userID(c), Name: strings.TrimSpace(*req.Name), DefaultBranch: "main"}
	if req.RepositoryURL != nil {
		project.RepositoryURL = strings.TrimSpace(*req.RepositoryURL)
	}
	if req.DefaultBranch != nil {
		project.DefaultBranch = strings.TrimSpace(*req.DefaultBranch)
	}
	db := s.db.WithContext(c.Request.Context())
	if req.Key != nil {
		if strings.TrimSpace(*req.Key) == "" || strings.ContainsRune(*req.Key, '\x00') {
			invalid(c)
			return
		}
		// Retain the initial normalized inputs even when the project is later edited.
		payload, _ := json.Marshal([3]string{project.Name, project.RepositoryURL, project.DefaultBranch})
		hash := digest(string(payload))
		project.CreationKey, project.CreationHash = req.Key, &hash
		db = db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "owner_id"}, {Name: "creation_key"}}, DoNothing: true})
	}
	result := db.Create(&project)
	if result.Error != nil {
		s.failure(c, result.Error)
		return
	}
	if result.RowsAffected == 0 {
		var original model.Project
		if err := ownedProjects(s.db.WithContext(c.Request.Context()), project.OwnerID).Where("creation_key = ?", *req.Key).First(&original).Error; err != nil {
			s.failure(c, err)
			return
		}
		if original.CreationHash == nil || *original.CreationHash != *project.CreationHash {
			c.JSON(409, gin.H{"error": "project creation key reused with different input"})
			return
		}
		c.JSON(200, original)
		return
	}
	c.JSON(201, project)
}

func ownedProjects(db *gorm.DB, owner uuid.UUID) *gorm.DB {
	return db.Model(&model.Project{}).Where("owner_id = ?", owner)
}
func (s *Server) project(c *gin.Context) (model.Project, bool) {
	var project model.Project
	id, ok := paramID(c)
	if !ok {
		return project, false
	}
	if err := ownedProjects(s.db, userID(c)).First(&project, "id = ?", id).Error; err != nil {
		s.failure(c, err)
		return project, false
	}
	return project, true
}
func (s *Server) listProjects(c *gin.Context) {
	var projects []model.Project
	if err := ownedProjects(s.db, userID(c)).Order("created_at DESC").Find(&projects).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"projects": projects})
}
func (s *Server) getProject(c *gin.Context) {
	if project, ok := s.project(c); ok {
		c.JSON(200, project)
	}
}
func (s *Server) updateProject(c *gin.Context) {
	project, ok := s.project(c)
	if !ok {
		return
	}
	var req projectInput
	if c.ShouldBindJSON(&req) != nil {
		invalid(c)
		return
	}
	changes, ok := req.changes()
	if !ok {
		invalid(c)
		return
	}
	if err := s.db.Model(&project).Updates(changes).Error; err != nil {
		s.failure(c, err)
		return
	}
	s.getProject(c)
}
func (s *Server) deleteProject(c *gin.Context) {
	id, ok := paramID(c)
	if !ok {
		return
	}
	// Lock against new submissions so deleting a project cannot orphan a live run.
	busy := false
	err := s.db.Transaction(func(tx *gorm.DB) error {
		project, err := lockProject(tx, userID(c), id)
		if err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&model.Task{}).Where("project_id = ? AND status NOT IN ?", id, finalStatuses).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			busy = true
			return nil
		}
		return tx.Delete(&project).Error
	})
	if err != nil {
		s.failure(c, err)
		return
	}
	if busy {
		c.JSON(409, gin.H{"error": "project has active tasks"})
		return
	}
	c.Status(204)
}
