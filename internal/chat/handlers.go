package chat

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"duo/chat-service/internal/auth"
	"duo/chat-service/internal/media"
	"duo/chat-service/internal/models"
	"duo/chat-service/internal/notify"
	"duo/chat-service/internal/realtime"
)

type Handlers struct {
	Store     *Store
	Bus       *realtime.Bus
	Notify    *notify.Client
	Uploader  media.Uploader
	JWTSecret string
}

func NewHandlers(store *Store, bus *realtime.Bus, notifyClient *notify.Client, uploader media.Uploader, jwtSecret string) *Handlers {
	return &Handlers{Store: store, Bus: bus, Notify: notifyClient, Uploader: uploader, JWTSecret: jwtSecret}
}

// Register wires every REST route onto an authenticated Gin router group,
// matching chat/urls.py's route table 1:1.
func (h *Handlers) Register(rg *gin.RouterGroup) {
	rg.GET("/conversations/", h.ListConversations)
	rg.GET("/conversations/:id/", h.ConversationDetail)
	rg.PATCH("/conversations/:id/settings/", h.UpdateSettings)
	rg.POST("/conversations/:id/security-events/", h.SecurityEvent)
	rg.POST("/conversations/:id/clear/", h.ClearHistory)
	rg.POST("/conversations/:id/unmatch/", h.Unmatch)
	rg.POST("/conversations/:id/block/", h.Block)
	rg.POST("/conversations/:id/unmatch-and-block/", h.UnmatchAndBlock)
	rg.POST("/conversations/:id/report/", h.Report)
	rg.GET("/conversations/:id/messages/", h.ListMessages)
	rg.POST("/conversations/:id/messages/", h.SendMessage)
	rg.POST("/conversations/:id/typing/", h.TypingHeartbeat)
	rg.POST("/conversations/:id/ws-ticket/", h.WSTicket)
	rg.POST("/messages/:id/delete/", h.DeleteMessage)
	rg.POST("/messages/:id/react/", h.ReactMessage)
	rg.POST("/upload/", h.UploadImage)
}

// getUserConversation resolves + authorizes a conversation for the current
// user, mirroring chat/views.py's get_user_conversation. Writes the error
// response itself and returns ok=false when the caller should stop.
func (h *Handlers) getUserConversation(c *gin.Context, lookup string) (*models.Conversation, bool) {
	ctx := c.Request.Context()
	convo, err := h.Store.ResolveConversation(ctx, lookup)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "Conversation not found."})
		return nil, false
	}
	userID := auth.UserID(c)
	if !convo.IsMember(userID) {
		c.JSON(http.StatusForbidden, gin.H{"detail": "Forbidden."})
		return nil, false
	}
	blocked, err := h.Store.IsBlocked(ctx, convo.MatchUser1ID, convo.MatchUser2ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return nil, false
	}
	if blocked {
		c.JSON(http.StatusForbidden, gin.H{"detail": "This conversation is unavailable."})
		return nil, false
	}
	return convo, true
}

func (h *Handlers) ListConversations(c *gin.Context) {
	ctx := c.Request.Context()
	userID := auth.UserID(c)
	if _, err := h.Store.EnsureConversationsForUser(ctx, userID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	showArchived := c.Query("archived") == "true"
	unreadOnly := c.Query("unread") == "true"
	limit := queryInt(c, "limit", 200, 500)
	offset := queryInt(c, "offset", 0, 100000)

	rows, err := h.Store.ListConversations(ctx, userID, showArchived, unreadOnly, limit, offset)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	out := make([]ConversationDTO, 0, len(rows))
	for _, row := range rows {
		dto, err := h.Store.BuildConversationDTO(ctx, row.Conversation, userID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
			return
		}
		out = append(out, dto)
	}
	c.JSON(http.StatusOK, out)
}

func queryInt(c *gin.Context, key string, def, max int) int {
	v, err := strconv.Atoi(c.Query(key))
	if err != nil || v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func (h *Handlers) ConversationDetail(c *gin.Context) {
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	dto, err := h.Store.BuildConversationDTO(c.Request.Context(), *convo, auth.UserID(c))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *Handlers) ListMessages(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)

	limit := queryInt(c, "limit", 50, 100)
	var beforeID *int64
	if before := c.Query("before"); before != "" {
		if id, err := strconv.ParseInt(before, 10, 64); err == nil {
			beforeID = &id
		}
	}

	messages, err := h.Store.ListMessages(ctx, convo.ID, limit, beforeID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	readIDs, err := h.Store.MarkMessagesRead(ctx, convo.ID, userID)
	if err == nil && len(readIDs) > 0 {
		h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
			"type": "messages_read", "reader_id": userID, "message_ids": readIDs,
		})
	}
	h.Store.MarkMessagesDelivered(ctx, convo.ID, userID)

	dtos, err := h.Store.HydrateMessages(ctx, messages, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	hasMore := len(messages) == limit
	var nextBefore *int64
	if hasMore && len(dtos) > 0 {
		nextBefore = &dtos[0].ID
	}
	c.JSON(http.StatusOK, gin.H{"results": dtos, "has_more": hasMore, "next_before": nextBefore})
}

type sendMessageRequest struct {
	Content   string `json:"content"`
	ImageURL  string `json:"image_url"`
	ReplyToID *int64 `json:"reply_to_id"`
}

func (h *Handlers) SendMessage(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)

	var req sendMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid request body."})
		return
	}

	content := SanitizeMessageContent(req.Content)
	if content == "" && strings.TrimSpace(req.ImageURL) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Message must have content or an image."})
		return
	}

	var replyTo *int64
	if req.ReplyToID != nil {
		if parent, err := h.Store.GetMessage(ctx, *req.ReplyToID); err == nil && parent.ConversationID == convo.ID {
			replyTo = req.ReplyToID
		}
	}

	msg, err := h.Store.CreateMessage(ctx, NewMessage{
		ConversationID: convo.ID,
		SenderID:       userID,
		Content:        content,
		ImageURL:       req.ImageURL,
		MessageType:    InferMessageType(content, req.ImageURL),
		ReplyToID:      replyTo,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	dto, err := h.Store.HydrateMessage(ctx, *msg, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
		"type": "chat_message", "id": dto.ID, "content": dto.Content, "image_url": dto.ImageURL,
		"sender_name": dto.SenderName, "sender_id": dto.SenderID, "timestamp": dto.Timestamp,
		"message_type": dto.MessageType, "reply_to": dto.ReplyTo, "event_code": dto.EventCode,
	})
	h.notifyChatMessage(ctx, *convo, dto)

	c.JSON(http.StatusCreated, dto)
}

// notifyChatMessage fires the monolith push callback unless the recipient
// has muted this conversation — chat-service owns ConversationPreference
// now, so it (not the monolith) is the one that can answer that question.
func (h *Handlers) notifyChatMessage(ctx context.Context, convo models.Conversation, dto MessageDTO) {
	recipientID := convo.OtherUser(dto.SenderID)
	muted, err := h.Store.IsMutedForUser(ctx, recipientID, convo.ID)
	if err != nil || muted {
		return
	}
	h.Notify.ChatMessage(notify.ChatMessagePush{
		ConversationPublicID: convo.PublicID,
		SenderID:             dto.SenderID,
		SenderName:           dto.SenderName,
		SenderPhoto:          dto.SenderPhoto,
		RecipientID:          recipientID,
		MessageType:          dto.MessageType,
		Content:              dto.Content,
		HasImage:             dto.ImageURL != "",
	})
}

// notifyMessageReaction mirrors execute_message_reaction_push's guard
// clauses: never notify the reactor about their own reaction, and respect
// the message sender's mute preference.
func (h *Handlers) notifyMessageReaction(ctx context.Context, convo models.Conversation, msg models.Message, reactorID int64, emoji string) {
	if msg.SenderID == reactorID {
		return
	}
	muted, err := h.Store.IsMutedForUser(ctx, msg.SenderID, convo.ID)
	if err != nil || muted {
		return
	}
	reactor, err := h.Store.GetUser(ctx, reactorID)
	if err != nil {
		return
	}
	h.Notify.MessageReaction(notify.MessageReactionPush{
		ConversationPublicID: convo.PublicID,
		MessageID:            msg.ID,
		RecipientID:          msg.SenderID,
		ReactorID:            reactorID,
		ReactorName:          ActorDisplayName(*reactor),
		ReactorPhoto:         reactor.PhotoURL,
		Emoji:                emoji,
	})
}

func (h *Handlers) DeleteMessage(c *gin.Context) {
	ctx := c.Request.Context()
	userID := auth.UserID(c)
	messageID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid message id."})
		return
	}

	var body struct {
		DeleteType string `json:"delete_type"`
	}
	_ = c.ShouldBindJSON(&body)
	if body.DeleteType == "" {
		body.DeleteType = "for_me"
	}
	if body.DeleteType != "for_me" && body.DeleteType != "for_everyone" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid delete_type."})
		return
	}

	msg, err := h.Store.GetMessage(ctx, messageID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "Message not found."})
		return
	}
	convo, err := h.Store.GetConversationByID(ctx, msg.ConversationID)
	if err != nil || !convo.IsMember(userID) {
		c.JSON(http.StatusForbidden, gin.H{"detail": "Forbidden."})
		return
	}

	ok, err := h.Store.DeleteMessageForUser(ctx, msg, userID, body.DeleteType)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	if !ok {
		c.JSON(http.StatusForbidden, gin.H{"detail": "Forbidden."})
		return
	}

	h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
		"type": "message_deleted", "id": msg.ID, "user_id": userID, "delete_type": body.DeleteType,
	})
	c.JSON(http.StatusOK, gin.H{"detail": "Message deleted."})
}

func (h *Handlers) ReactMessage(c *gin.Context) {
	ctx := c.Request.Context()
	userID := auth.UserID(c)
	messageID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid message id."})
		return
	}

	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Emoji) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Emoji is required."})
		return
	}

	msg, err := h.Store.GetMessage(ctx, messageID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"detail": "Message not found."})
		return
	}
	convo, err := h.Store.GetConversationByID(ctx, msg.ConversationID)
	if err != nil || !convo.IsMember(userID) {
		c.JSON(http.StatusForbidden, gin.H{"detail": "Forbidden."})
		return
	}

	reactions, err := h.Store.ToggleReaction(ctx, messageID, userID, body.Emoji)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
		"type": "message_reacted", "id": messageID, "user_id": userID, "emoji": body.Emoji, "reactions": reactions,
	})
	h.notifyMessageReaction(ctx, *convo, *msg, userID, body.Emoji)

	dto, err := h.Store.HydrateMessage(ctx, *msg, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, dto)
}

func (h *Handlers) TypingHeartbeat(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)
	isUser1 := convo.MatchUser1ID == userID
	if err := h.Store.SetTyping(ctx, convo.ID, isUser1, time.Now()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
		"type": "typing_status", "user_id": userID, "is_typing": true,
	})
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handlers) WSTicket(c *gin.Context) {
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	ticket, err := auth.IssueWSTicket(h.JWTSecret, auth.UserID(c), 60*time.Second)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	_ = convo
	c.JSON(http.StatusOK, gin.H{"ticket": ticket})
}

func (h *Handlers) UploadImage(c *gin.Context) {
	fileHeader, err := c.FormFile("image")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No image provided"})
		return
	}
	file, err := fileHeader.Open()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Could not read image."})
		return
	}
	defer file.Close()

	result, err := h.Uploader.Upload(file, fileHeader.Filename, auth.UserID(c))
	if err == media.ErrNotConfigured {
		c.JSON(http.StatusServiceUnavailable, gin.H{"detail": "Media storage is not configured."})
		return
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"url":       result.URL,
		"public_id": result.PublicID,
		"width":     result.Width,
		"height":    result.Height,
		"bytes":     result.Bytes,
	})
}

type updateSettingsRequest struct {
	Nickname          *string `json:"nickname"`
	IsArchived        *bool   `json:"is_archived"`
	IsMuted           *bool   `json:"is_muted"`
	IsPinned          *bool   `json:"is_pinned"`
	NotifyScreenshots *bool   `json:"notify_screenshots"`
	SecureChat        *bool   `json:"secure_chat"`
}

func (h *Handlers) UpdateSettings(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)

	pref, err := h.Store.GetOrCreatePreference(ctx, userID, convo.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}

	var req updateSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid request body."})
		return
	}
	if req.Nickname != nil {
		n := strings.TrimSpace(*req.Nickname)
		if len(n) > 64 {
			n = n[:64]
		}
		pref.Nickname = n
	}
	if req.IsArchived != nil {
		pref.IsArchived = *req.IsArchived
	}
	if req.IsMuted != nil {
		pref.IsMuted = *req.IsMuted
	}
	if req.IsPinned != nil {
		pref.IsPinned = *req.IsPinned
	}
	if req.NotifyScreenshots != nil {
		pref.NotifyScreenshots = *req.NotifyScreenshots
	}
	if req.SecureChat != nil {
		pref.SecureChat = *req.SecureChat
	}

	if err := h.Store.UpdatePreference(ctx, *pref); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, pref)
}

func (h *Handlers) SecurityEvent(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)

	var body struct {
		EventCode string `json:"event_code"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid request body."})
		return
	}
	eventCode := strings.ToUpper(strings.TrimSpace(body.EventCode))
	if !models.SecurityEventCodes[eventCode] {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Invalid security event code."})
		return
	}

	msg, ok2 := h.recordSecurityEvent(ctx, convo, userID, eventCode)
	if !ok2 {
		c.JSON(http.StatusBadRequest, gin.H{"detail": "Security event was not recorded."})
		return
	}

	dto, err := h.Store.HydrateMessage(ctx, *msg, userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	h.Bus.Publish(ctx, realtime.RoomChannel(convo.PublicID), gin.H{
		"type": "chat_message", "id": dto.ID, "content": dto.Content, "image_url": "",
		"sender_name": dto.SenderName, "sender_id": dto.SenderID, "timestamp": dto.Timestamp,
		"message_type": dto.MessageType, "event_code": dto.EventCode,
	})
	h.notifyChatMessage(ctx, *convo, dto)
	c.JSON(http.StatusCreated, dto)
}

// recordSecurityEvent ports chat/services.py's create_security_system_message.
func (h *Handlers) recordSecurityEvent(ctx context.Context, convo *models.Conversation, actorID int64, eventCode string) (*models.Message, bool) {
	pref, err := h.Store.GetPreference(ctx, actorID, convo.ID)
	if err != nil {
		return nil, false
	}
	notifyEnabled := pref == nil || pref.NotifyScreenshots

	lastSame, err := h.Store.LastSecurityEvent(ctx, convo.ID, actorID, eventCode)
	if err != nil {
		return nil, false
	}
	if !ShouldRecordSecurityEvent(eventCode, notifyEnabled, lastSame) {
		return nil, false
	}

	actor, err := h.Store.GetUser(ctx, actorID)
	if err != nil {
		return nil, false
	}
	content := FormatSecurityEventContent(ActorDisplayName(*actor), eventCode)

	msg, err := h.Store.CreateMessage(ctx, NewMessage{
		ConversationID: convo.ID,
		SenderID:       actorID,
		Content:        content,
		MessageType:    models.MessageTypeSystem,
		EventCode:      eventCode,
	})
	if err != nil {
		return nil, false
	}
	return msg, true
}

func (h *Handlers) ClearHistory(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	if err := h.Store.ClearHistoryForUser(ctx, convo.ID, auth.UserID(c)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"detail": "Chat history cleared."})
}

func (h *Handlers) Unmatch(c *gin.Context) {
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)
	if err := h.Notify.RequestUnmatch(convo.MatchID, userID, convo.OtherUser(userID)); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"detail": "Could not unmatch right now."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"detail": "Unmatched successfully."})
}

func (h *Handlers) Block(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)
	if err := h.Store.CreateBlock(ctx, userID, convo.OtherUser(userID)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"detail": "User blocked successfully."})
}

func (h *Handlers) UnmatchAndBlock(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)
	otherID := convo.OtherUser(userID)
	if err := h.Store.CreateBlock(ctx, userID, otherID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	if err := h.Notify.RequestUnmatch(convo.MatchID, userID, otherID); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"detail": "Blocked, but could not unmatch right now."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"detail": "Unmatched and blocked successfully."})
}

func (h *Handlers) Report(c *gin.Context) {
	ctx := c.Request.Context()
	convo, ok := h.getUserConversation(c, c.Param("id"))
	if !ok {
		return
	}
	userID := auth.UserID(c)

	var body struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&body)

	if err := h.Store.CreateReport(ctx, userID, convo.OtherUser(userID), &convo.ID, strings.TrimSpace(body.Reason)); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"detail": "Internal error."})
		return
	}
	c.JSON(http.StatusOK, gin.H{"detail": "Report submitted. Our team will review it."})
}
