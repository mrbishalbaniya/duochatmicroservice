package chat

import (
	"context"
	"time"

	"duo/chat-service/internal/models"
)

// ReplyPreview mirrors chat/serializers.py's ReplyPreviewSerializer.
type ReplyPreview struct {
	ID          int64  `json:"id"`
	Content     string `json:"content"`
	SenderName  string `json:"sender_name"`
	ImageURL    string `json:"image_url"`
	MessageType string `json:"message_type"`
}

// MessageDTO mirrors chat/serializers.py's MessageSerializer output shape.
type MessageDTO struct {
	ID                   int64              `json:"id"`
	Content              string             `json:"content"`
	ImageURL             string             `json:"image_url"`
	MessageType          string             `json:"message_type"`
	Timestamp            time.Time          `json:"timestamp"`
	DeliveredAt          *time.Time         `json:"delivered_at"`
	ReadAt               *time.Time         `json:"read_at"`
	EditedAt             *time.Time         `json:"edited_at"`
	IsRead               bool               `json:"is_read"`
	SenderID             int64              `json:"sender_id"`
	SenderName           string             `json:"sender_name"`
	SenderPhoto          string             `json:"sender_photo"`
	IsMine               bool               `json:"is_mine"`
	Reactions            map[string][]int64 `json:"reactions"`
	ReplyTo              *ReplyPreview      `json:"reply_to"`
	IsDeletedForEveryone bool               `json:"is_deleted_for_everyone"`
	IsDeletedForMe       bool               `json:"is_deleted_for_me"`
	EventCode            string             `json:"event_code"`
}

// HydrateMessages batch-loads sender/reactions/reply/deleted-by data and
// builds response DTOs for a slice of messages, in the style of the Django
// view's select_related/prefetch_related calls.
func (s *Store) HydrateMessages(ctx context.Context, msgs []models.Message, requestUserID int64) ([]MessageDTO, error) {
	if len(msgs) == 0 {
		return []MessageDTO{}, nil
	}

	senderIDs := map[int64]bool{}
	msgIDs := make([]int64, 0, len(msgs))
	replyIDs := []int64{}
	for _, m := range msgs {
		senderIDs[m.SenderID] = true
		msgIDs = append(msgIDs, m.ID)
		if m.ReplyToID != nil {
			replyIDs = append(replyIDs, *m.ReplyToID)
		}
	}

	replies := map[int64]models.Message{}
	for _, id := range replyIDs {
		if msg, err := s.GetMessage(ctx, id); err == nil {
			replies[id] = *msg
			senderIDs[msg.SenderID] = true
		}
	}

	userIDs := make([]int64, 0, len(senderIDs))
	for id := range senderIDs {
		userIDs = append(userIDs, id)
	}
	users, err := s.GetUsers(ctx, userIDs)
	if err != nil {
		return nil, err
	}

	reactions, err := s.ReactionsSummaryBatch(ctx, msgIDs)
	if err != nil {
		return nil, err
	}

	deletedFor := map[int64]bool{}
	if requestUserID != 0 {
		rows, err := s.pool.Query(ctx, `SELECT message_id FROM message_deleted_by WHERE user_id = $1 AND message_id = ANY($2)`, requestUserID, msgIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			deletedFor[id] = true
		}
		rows.Close()
	}

	out := make([]MessageDTO, 0, len(msgs))
	for _, m := range msgs {
		sender := users[m.SenderID]
		dto := MessageDTO{
			ID:                   m.ID,
			Content:              m.Content,
			ImageURL:             m.ImageURL,
			MessageType:          m.MessageType,
			Timestamp:            m.Timestamp,
			DeliveredAt:          m.DeliveredAt,
			ReadAt:               m.ReadAt,
			EditedAt:             m.EditedAt,
			IsRead:               m.IsRead,
			SenderID:             m.SenderID,
			SenderName:           ActorDisplayName(sender),
			SenderPhoto:          sender.PhotoURL,
			IsMine:               requestUserID != 0 && m.SenderID == requestUserID,
			Reactions:            reactions[m.ID],
			IsDeletedForEveryone: m.IsDeletedForEveryone,
			IsDeletedForMe:       deletedFor[m.ID],
			EventCode:            m.EventCode,
		}
		if dto.Reactions == nil {
			dto.Reactions = map[string][]int64{}
		}
		if m.ReplyToID != nil {
			if parent, ok := replies[*m.ReplyToID]; ok && !parent.IsDeletedForEveryone {
				parentSender := users[parent.SenderID]
				dto.ReplyTo = &ReplyPreview{
					ID:          parent.ID,
					Content:     parent.Content,
					SenderName:  ActorDisplayName(parentSender),
					ImageURL:    parent.ImageURL,
					MessageType: parent.MessageType,
				}
			}
		}
		if dto.IsDeletedForEveryone {
			dto.Content = "This message was deleted"
			dto.ImageURL = ""
		}
		out = append(out, dto)
	}
	return out, nil
}

func (s *Store) HydrateMessage(ctx context.Context, msg models.Message, requestUserID int64) (MessageDTO, error) {
	dtos, err := s.HydrateMessages(ctx, []models.Message{msg}, requestUserID)
	if err != nil || len(dtos) == 0 {
		return MessageDTO{}, err
	}
	return dtos[0], nil
}

// ConversationDTO mirrors chat/serializers.py's ConversationSerializer.
type ConversationDTO struct {
	ID                int64       `json:"id"`
	PublicID          string      `json:"public_id"`
	MatchID           int64       `json:"match_id"`
	MatchCreatedAt    time.Time   `json:"match_created_at"`
	OtherUserID       int64       `json:"other_user_id"`
	OtherUserProfile  models.User `json:"other_user_profile"`
	OtherUserNickname string      `json:"other_user_nickname"`
	LastMessage       *MessageDTO `json:"last_message"`
	LastMessageAt     *time.Time  `json:"last_message_at"`
	CreatedAt         time.Time   `json:"created_at"`
	IsOtherUserTyping bool        `json:"is_other_user_typing"`
	UnreadCount       int         `json:"unread_count"`
	IsArchived        bool        `json:"is_archived"`
	IsMuted           bool        `json:"is_muted"`
	IsPinned          bool        `json:"is_pinned"`
	NotifyScreenshots bool        `json:"notify_screenshots"`
	SecureChat        bool        `json:"secure_chat"`
}

func (s *Store) BuildConversationDTO(ctx context.Context, c models.Conversation, requestUserID int64) (ConversationDTO, error) {
	otherID := c.OtherUser(requestUserID)
	users, err := s.GetUsers(ctx, []int64{otherID})
	if err != nil {
		return ConversationDTO{}, err
	}

	pref, err := s.GetPreference(ctx, requestUserID, c.ID)
	if err != nil {
		return ConversationDTO{}, err
	}

	unread, err := s.UnreadCounts(ctx, []int64{c.ID}, requestUserID)
	if err != nil {
		return ConversationDTO{}, err
	}

	last, err := s.LastMessages(ctx, []int64{c.ID})
	if err != nil {
		return ConversationDTO{}, err
	}

	dto := ConversationDTO{
		ID:                c.ID,
		PublicID:          c.PublicID,
		MatchID:           c.MatchID,
		MatchCreatedAt:    c.MatchedAt,
		OtherUserID:       otherID,
		OtherUserProfile:  users[otherID],
		LastMessageAt:     c.LastMessageAt,
		CreatedAt:         c.CreatedAt,
		IsOtherUserTyping: isOtherUserTyping(c, requestUserID),
		UnreadCount:       unread[c.ID],
		NotifyScreenshots: true,
	}
	if pref != nil {
		dto.OtherUserNickname = pref.Nickname
		dto.IsArchived = pref.IsArchived
		dto.IsMuted = pref.IsMuted
		dto.IsPinned = pref.IsPinned
		dto.NotifyScreenshots = pref.NotifyScreenshots
		dto.SecureChat = pref.SecureChat
	}
	if lastMsg, ok := last[c.ID]; ok {
		msgDTO, err := s.HydrateMessage(ctx, lastMsg, requestUserID)
		if err != nil {
			return ConversationDTO{}, err
		}
		dto.LastMessage = &msgDTO
	}
	return dto, nil
}

func isOtherUserTyping(c models.Conversation, requestUserID int64) bool {
	var lastTyped *time.Time
	if c.MatchUser1ID == requestUserID {
		lastTyped = c.User2LastTyped
	} else {
		lastTyped = c.User1LastTyped
	}
	if lastTyped == nil {
		return false
	}
	return time.Since(*lastTyped) < 5*time.Second
}
