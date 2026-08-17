// Package sync exposes the internal endpoints the monolith calls to keep
// chat-service's shadow users/matches tables up to date (see
// duo_project/chat_service_client.py and duo_project/realtime/signals.py on
// the Django side). Guarded by a shared-secret bearer token, never exposed
// to end users.
package sync

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"duo/chat-service/internal/chat"
	"duo/chat-service/internal/models"
)

func RequireInternalToken(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if !strings.HasPrefix(header, "Bearer ") || strings.TrimPrefix(header, "Bearer ") != token {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"detail": "Invalid internal token."})
			return
		}
		c.Next()
	}
}

type Handlers struct {
	Store *chat.Store
}

func NewHandlers(store *chat.Store) *Handlers { return &Handlers{Store: store} }

func (h *Handlers) Register(rg *gin.RouterGroup) {
	rg.POST("/users/sync", h.SyncUser)
	rg.POST("/matches/sync", h.SyncMatch)
	rg.DELETE("/matches/:id", h.DeleteMatch)
}

type syncUserRequest struct {
	ID       int64  `json:"id" binding:"required"`
	Username string `json:"username"`
	FullName string `json:"full_name"`
	PhotoURL string `json:"photo_url"`
}

func (h *Handlers) SyncUser(c *gin.Context) {
	var req syncUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid request body."})
		return
	}
	err := h.Store.UpsertUser(c.Request.Context(), models.User{
		ID: req.ID, Username: req.Username, FullName: req.FullName, PhotoURL: req.PhotoURL,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

type syncMatchRequest struct {
	ID        int64  `json:"id" binding:"required"`
	User1ID   int64  `json:"user1_id" binding:"required"`
	User2ID   int64  `json:"user2_id" binding:"required"`
	MatchedAt string `json:"matched_at"`
}

func (h *Handlers) SyncMatch(c *gin.Context) {
	var req syncMatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid request body."})
		return
	}
	matchedAt := time.Now()
	if req.MatchedAt != "" {
		if t, err := time.Parse(time.RFC3339, req.MatchedAt); err == nil {
			matchedAt = t
		}
	}
	convo, err := h.Store.UpsertMatch(c.Request.Context(), models.Match{
		ID: req.ID, User1ID: req.User1ID, User2ID: req.User2ID, MatchedAt: matchedAt,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "conversation_public_id": convo.PublicID})
}

func (h *Handlers) DeleteMatch(c *gin.Context) {
	matchID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid match id."})
		return
	}
	if err := h.Store.DeleteMatch(c.Request.Context(), matchID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}
