package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/5120212727/green-agent-cloud/server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type credentials struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Password string `json:"password" binding:"required"`
}

func (s *Server) register(c *gin.Context) {
	var req struct {
		credentials
		Username string `json:"username" binding:"required,max=80"`
	}
	if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Username) == "" || len(req.Password) < 8 || len(req.Password) > 72 {
		invalid(c)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		s.failure(c, err)
		return
	}
	u := model.User{ID: uuid.New(), Username: strings.TrimSpace(req.Username), Email: strings.ToLower(req.Email), PasswordHash: string(hash)}
	if err = s.db.Create(&u).Error; errors.Is(err, gorm.ErrDuplicatedKey) {
		c.JSON(409, gin.H{"error": "email already registered"})
		return
	} else if err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(201, u)
}

func digest(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func (s *Server) login(c *gin.Context) {
	var req credentials
	if c.ShouldBindJSON(&req) != nil || len(req.Password) > 72 {
		invalid(c)
		return
	}
	var u model.User
	err := s.db.Where("email = ?", strings.ToLower(req.Email)).First(&u).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		s.failure(c, err)
		return
	}
	if err != nil || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(req.Password)) != nil {
		unauthorized(c)
		return
	}
	token := rand.Text() + rand.Text()
	session := model.Session{TokenHash: digest(token), UserID: u.ID, ExpiresAt: time.Now().UTC().Add(24 * time.Hour)}
	if err := s.db.Create(&session).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.JSON(200, gin.H{"token": token, "token_type": "Bearer", "expires_at": session.ExpiresAt, "user": u})
}

func (s *Server) authenticate(c *gin.Context) {
	fields := strings.Fields(c.GetHeader("Authorization"))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		unauthorized(c)
		return
	}
	var session model.Session
	err := s.db.WithContext(c.Request.Context()).Where("token_hash = ? AND expires_at > now()", digest(fields[1])).First(&session).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		unauthorized(c)
		return
	}
	if err != nil {
		s.failure(c, err)
		return
	}
	c.Set("userID", session.UserID)
	c.Set("session", session)
	c.Next()
}

func (s *Server) logout(c *gin.Context) {
	session := c.MustGet("session").(model.Session)
	if err := s.db.WithContext(c.Request.Context()).Delete(&session).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.Status(204)
}

func (s *Server) currentUser(c *gin.Context) {
	session := c.MustGet("session").(model.Session)
	var user model.User
	if err := s.db.WithContext(c.Request.Context()).Select("id", "username", "email").First(&user, "id=?", session.UserID).Error; err != nil {
		s.failure(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"user": gin.H{"id": user.ID, "username": user.Username, "email": user.Email}, "expires_at": session.ExpiresAt.UTC()})
}
