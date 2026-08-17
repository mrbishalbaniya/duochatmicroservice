package ws

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"duo/chat-service/internal/auth"
	"duo/chat-service/internal/chat"
	"duo/chat-service/internal/models"
	"duo/chat-service/internal/notify"
	"duo/chat-service/internal/realtime"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingInterval   = 30 * time.Second
	sendBufferSize = 64
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true }, // CORS is enforced by the monolith/gateway in front of this
}

type Client struct {
	hub    *Hub
	conn   *websocket.Conn
	send   chan []byte
	userID int64
	convo  models.Conversation
}

func (c *Client) enqueue(payload []byte) {
	select {
	case c.send <- payload:
	default:
		// slow consumer — drop rather than block the hub dispatch loop
	}
}

type Deps struct {
	Hub    *Hub
	Store  *chat.Store
	Bus    *realtime.Bus
	Notify *notify.Client
}

// Handler upgrades the connection at GET /ws/chat/:id?token=<jwt>. Auth is
// handled by auth.RequireAuth as ordinary middleware before this runs, so by
// the time we get here the caller is authenticated — we only need to check
// conversation membership, mirroring chat/consumers.py's connect().
func Handler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		userID := auth.UserID(c)
		lookup := c.Param("id")

		convo, err := deps.Store.ResolveConversation(ctx, lookup)
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		if !convo.IsMember(userID) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		blocked, err := deps.Store.IsBlocked(ctx, convo.MatchUser1ID, convo.MatchUser2ID)
		if err != nil || blocked {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}

		conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}

		client := &Client{hub: deps.Hub, conn: conn, send: make(chan []byte, sendBufferSize), userID: userID, convo: *convo}
		deps.Hub.joinRoom(convo.PublicID, client)
		deps.Hub.joinInbox(userID, client)

		delivered, err := deps.Store.MarkMessagesDelivered(context.Background(), convo.ID, userID)
		if err == nil && len(delivered) > 0 {
			deps.Bus.Publish(context.Background(), realtime.RoomChannel(convo.PublicID), gin.H{
				"type": "messages_delivered", "recipient_id": userID, "message_ids": delivered,
			})
		}

		go client.writePump()
		client.enqueue(mustJSON(gin.H{"type": "connected", "conversation_id": convo.PublicID}))
		client.readPump(deps)

		deps.Hub.leaveRoom(convo.PublicID, client)
		deps.Hub.leaveInbox(userID, client)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func (c *Client) writePump() {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	defer c.conn.Close()

	for {
		select {
		case payload, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.TextMessage, mustJSON(gin.H{"type": "ping"})); err != nil {
				return
			}
		}
	}
}

type inboundEvent struct {
	Type         string `json:"type"`
	Content      string `json:"content"`
	ImageURL     string `json:"image_url"`
	ReplyToID    *int64 `json:"reply_to_id"`
	ClientTempID string `json:"client_temp_id"`
	ID           int64  `json:"id"`
	Emoji        string `json:"emoji"`
	DeleteType   string `json:"delete_type"`
	IsTyping     *bool  `json:"is_typing"`
	IsRecording  *bool  `json:"is_recording"`
	EventCode    string `json:"event_code"`
	TS           any    `json:"ts"`
}

func (c *Client) readPump(deps Deps) {
	defer close(c.send)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	ctx := context.Background()
	room := realtime.RoomChannel(c.convo.PublicID)

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var evt inboundEvent
		if err := json.Unmarshal(raw, &evt); err != nil {
			c.enqueue(mustJSON(gin.H{"type": "error", "code": "invalid_json", "message": "Malformed JSON payload."}))
			continue
		}

		if !deps.Bus.AllowEvent(ctx, c.userID, evt.Type, 20, 2*time.Second) {
			c.enqueue(mustJSON(gin.H{"type": "error", "code": "rate_limited", "message": "Too many events. Slow down."}))
			continue
		}

		c.handleEvent(ctx, deps, room, evt)
	}
}

func (c *Client) handleEvent(ctx context.Context, deps Deps, room string, evt inboundEvent) {
	switch evt.Type {
	case "ping":
		c.enqueue(mustJSON(gin.H{"type": "pong", "ts": evt.TS}))

	case "chat_message":
		content := chat.SanitizeMessageContent(evt.Content)
		if content == "" && strings.TrimSpace(evt.ImageURL) == "" {
			c.enqueue(mustJSON(gin.H{"type": "error", "code": "send_failed", "message": "Could not send message."}))
			return
		}
		var replyTo *int64
		if evt.ReplyToID != nil {
			if parent, err := deps.Store.GetMessage(ctx, *evt.ReplyToID); err == nil && parent.ConversationID == c.convo.ID {
				replyTo = evt.ReplyToID
			}
		}
		msg, err := deps.Store.CreateMessage(ctx, chat.NewMessage{
			ConversationID: c.convo.ID,
			SenderID:       c.userID,
			Content:        content,
			ImageURL:       evt.ImageURL,
			MessageType:    chat.InferMessageType(content, evt.ImageURL),
			ReplyToID:      replyTo,
		})
		if err != nil {
			c.enqueue(mustJSON(gin.H{"type": "error", "code": "send_failed", "message": "Could not send message."}))
			return
		}
		dto, err := deps.Store.HydrateMessage(ctx, *msg, 0)
		if err != nil {
			return
		}
		deps.Bus.Publish(ctx, room, gin.H{
			"type": "chat_message", "id": dto.ID, "content": dto.Content, "image_url": dto.ImageURL,
			"sender_name": dto.SenderName, "sender_id": c.userID, "timestamp": dto.Timestamp,
			"message_type": dto.MessageType, "reply_to": dto.ReplyTo, "client_temp_id": evt.ClientTempID,
			"event_code": dto.EventCode,
		})
		c.enqueue(mustJSON(gin.H{"type": "message_ack", "id": dto.ID, "client_temp_id": evt.ClientTempID, "status": "sent"}))
		notifyChatMessage(ctx, deps, c.convo, dto)

	case "edit_message":
		msg, err := deps.Store.EditMessage(ctx, evt.ID, c.userID, chat.SanitizeMessageContent(evt.Content))
		if err != nil {
			return
		}
		deps.Bus.Publish(ctx, room, gin.H{
			"type": "message_edited", "id": msg.ID, "content": msg.Content,
			"edited_at": msg.EditedAt, "sender_id": c.userID,
		})

	case "delete_message":
		msg, err := deps.Store.GetMessage(ctx, evt.ID)
		if err != nil || msg.ConversationID != c.convo.ID {
			return
		}
		ok, err := deps.Store.DeleteMessageForUser(ctx, msg, c.userID, evt.DeleteType)
		if err != nil || !ok {
			return
		}
		deps.Bus.Publish(ctx, room, gin.H{
			"type": "message_deleted", "id": evt.ID, "user_id": c.userID, "delete_type": evt.DeleteType,
		})

	case "message_reaction":
		msg, err := deps.Store.GetMessage(ctx, evt.ID)
		if err != nil || msg.ConversationID != c.convo.ID {
			return
		}
		reactions, err := deps.Store.ToggleReaction(ctx, evt.ID, c.userID, evt.Emoji)
		if err != nil {
			return
		}
		deps.Bus.Publish(ctx, room, gin.H{
			"type": "message_reacted", "id": evt.ID, "user_id": c.userID, "emoji": evt.Emoji, "reactions": reactions,
		})
		notifyMessageReaction(ctx, deps, c.convo, *msg, c.userID, evt.Emoji)

	case "typing":
		isTyping := evt.IsTyping == nil || *evt.IsTyping
		deps.Bus.Publish(ctx, room, gin.H{"type": "typing_status", "user_id": c.userID, "is_typing": isTyping})

	case "recording":
		isRecording := evt.IsRecording == nil || *evt.IsRecording
		deps.Bus.Publish(ctx, room, gin.H{"type": "recording_status", "user_id": c.userID, "is_recording": isRecording})

	case "mark_read":
		ids, err := deps.Store.MarkMessagesRead(ctx, c.convo.ID, c.userID)
		if err == nil && len(ids) > 0 {
			deps.Bus.Publish(ctx, room, gin.H{"type": "messages_read", "reader_id": c.userID, "message_ids": ids})
		}

	case "security_event":
		code := strings.ToUpper(strings.TrimSpace(evt.EventCode))
		if !models.SecurityEventCodes[code] {
			return
		}
		msg := c.recordSecurityEvent(ctx, deps, code)
		if msg == nil {
			return
		}
		dto, err := deps.Store.HydrateMessage(ctx, *msg, 0)
		if err != nil {
			return
		}
		deps.Bus.Publish(ctx, room, gin.H{
			"type": "chat_message", "id": dto.ID, "content": dto.Content, "image_url": "",
			"sender_name": dto.SenderName, "sender_id": c.userID, "timestamp": dto.Timestamp,
			"message_type": dto.MessageType, "event_code": dto.EventCode,
		})
		notifyChatMessage(ctx, deps, c.convo, dto)
	}
}

// notifyChatMessage and notifyMessageReaction mirror the same-named helpers
// in internal/chat/handlers.go for the REST path — kept separate here since
// Client isn't a *chat.Handlers, but the guard clauses (mute check, "don't
// notify yourself") must stay identical.
func notifyChatMessage(ctx context.Context, deps Deps, convo models.Conversation, dto chat.MessageDTO) {
	recipientID := convo.OtherUser(dto.SenderID)
	muted, err := deps.Store.IsMutedForUser(ctx, recipientID, convo.ID)
	if err != nil || muted {
		return
	}
	deps.Notify.ChatMessage(notify.ChatMessagePush{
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

func notifyMessageReaction(ctx context.Context, deps Deps, convo models.Conversation, msg models.Message, reactorID int64, emoji string) {
	if msg.SenderID == reactorID {
		return
	}
	muted, err := deps.Store.IsMutedForUser(ctx, msg.SenderID, convo.ID)
	if err != nil || muted {
		return
	}
	reactor, err := deps.Store.GetUser(ctx, reactorID)
	if err != nil {
		return
	}
	deps.Notify.MessageReaction(notify.MessageReactionPush{
		ConversationPublicID: convo.PublicID,
		MessageID:            msg.ID,
		RecipientID:          msg.SenderID,
		ReactorID:            reactorID,
		ReactorName:          chat.ActorDisplayName(*reactor),
		ReactorPhoto:         reactor.PhotoURL,
		Emoji:                emoji,
	})
}

func (c *Client) recordSecurityEvent(ctx context.Context, deps Deps, eventCode string) *models.Message {
	pref, err := deps.Store.GetPreference(ctx, c.userID, c.convo.ID)
	if err != nil {
		return nil
	}
	notifyEnabled := pref == nil || pref.NotifyScreenshots

	lastSame, err := deps.Store.LastSecurityEvent(ctx, c.convo.ID, c.userID, eventCode)
	if err != nil {
		return nil
	}
	if !chat.ShouldRecordSecurityEvent(eventCode, notifyEnabled, lastSame) {
		return nil
	}

	actor, err := deps.Store.GetUser(ctx, c.userID)
	if err != nil {
		return nil
	}
	content := chat.FormatSecurityEventContent(chat.ActorDisplayName(*actor), eventCode)

	msg, err := deps.Store.CreateMessage(ctx, chat.NewMessage{
		ConversationID: c.convo.ID,
		SenderID:       c.userID,
		Content:        content,
		MessageType:    models.MessageTypeSystem,
		EventCode:      eventCode,
	})
	if err != nil {
		return nil
	}
	return msg
}
