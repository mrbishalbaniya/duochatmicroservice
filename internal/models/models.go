// Package models holds the chat-service's own row types. User and Match are
// shadow copies of monolith-owned data, kept in sync via internal/sync.
package models

import "time"

type User struct {
	ID        int64     `db:"id" json:"id"`
	Username  string    `db:"username" json:"username"`
	FullName  string    `db:"full_name" json:"full_name"`
	PhotoURL  string    `db:"photo_url" json:"photo_url"`
	UpdatedAt time.Time `db:"updated_at" json:"-"`
}

type Match struct {
	ID        int64     `db:"id" json:"id"`
	User1ID   int64     `db:"user1_id" json:"user1_id"`
	User2ID   int64     `db:"user2_id" json:"user2_id"`
	MatchedAt time.Time `db:"matched_at" json:"matched_at"`
}

func (m Match) OtherUser(userID int64) int64 {
	if m.User1ID == userID {
		return m.User2ID
	}
	return m.User1ID
}

type Conversation struct {
	ID             int64      `db:"id" json:"id"`
	MatchID        int64      `db:"match_id" json:"match_id"`
	PublicID       string     `db:"public_id" json:"public_id"`
	User1LastTyped *time.Time `db:"user1_last_typed" json:"-"`
	User2LastTyped *time.Time `db:"user2_last_typed" json:"-"`
	LastMessageAt  *time.Time `db:"last_message_at" json:"last_message_at"`
	CreatedAt      time.Time  `db:"created_at" json:"created_at"`

	// Populated by joins, not persisted directly on this table.
	MatchUser1ID int64     `db:"-" json:"-"`
	MatchUser2ID int64     `db:"-" json:"-"`
	MatchedAt    time.Time `db:"-" json:"match_created_at"`
}

func (c Conversation) OtherUser(userID int64) int64 {
	if c.MatchUser1ID == userID {
		return c.MatchUser2ID
	}
	return c.MatchUser1ID
}

func (c Conversation) IsMember(userID int64) bool {
	return c.MatchUser1ID == userID || c.MatchUser2ID == userID
}

type ConversationPreference struct {
	ID                int64     `db:"id" json:"-"`
	UserID            int64     `db:"user_id" json:"-"`
	ConversationID    int64     `db:"conversation_id" json:"-"`
	Nickname          string    `db:"nickname" json:"nickname"`
	IsArchived        bool      `db:"is_archived" json:"is_archived"`
	IsMuted           bool      `db:"is_muted" json:"is_muted"`
	IsPinned          bool      `db:"is_pinned" json:"is_pinned"`
	NotifyScreenshots bool      `db:"notify_screenshots" json:"notify_screenshots"`
	SecureChat        bool      `db:"secure_chat" json:"secure_chat"`
	UpdatedAt         time.Time `db:"updated_at" json:"-"`
}

const (
	MessageTypeText   = "text"
	MessageTypeImage  = "image"
	MessageTypeVoice  = "voice"
	MessageTypeSystem = "system"
)

const (
	SecurityEventScreenshot       = "SCREENSHOT_TAKEN"
	SecurityEventRecordingStarted = "SCREEN_RECORDING_STARTED"
	SecurityEventRecordingStopped = "SCREEN_RECORDING_STOPPED"
)

var SecurityEventCodes = map[string]bool{
	SecurityEventScreenshot:       true,
	SecurityEventRecordingStarted: true,
	SecurityEventRecordingStopped: true,
}

type Message struct {
	ID                   int64      `db:"id" json:"id"`
	ConversationID       int64      `db:"conversation_id" json:"-"`
	SenderID             int64      `db:"sender_id" json:"sender_id"`
	Content              string     `db:"content" json:"content"`
	ImageURL             string     `db:"image_url" json:"image_url"`
	MessageType          string     `db:"message_type" json:"message_type"`
	EventCode            string     `db:"event_code" json:"event_code"`
	ReplyToID            *int64     `db:"reply_to_id" json:"-"`
	Timestamp            time.Time  `db:"timestamp" json:"timestamp"`
	DeliveredAt          *time.Time `db:"delivered_at" json:"delivered_at"`
	ReadAt               *time.Time `db:"read_at" json:"read_at"`
	EditedAt             *time.Time `db:"edited_at" json:"edited_at"`
	IsRead               bool       `db:"is_read" json:"is_read"`
	IsDeletedForEveryone bool       `db:"is_deleted_for_everyone" json:"is_deleted_for_everyone"`
}

type MessageReaction struct {
	ID        int64     `db:"id"`
	MessageID int64     `db:"message_id"`
	UserID    int64     `db:"user_id"`
	Emoji     string    `db:"emoji"`
	CreatedAt time.Time `db:"created_at"`
}

type UserBlock struct {
	ID        int64     `db:"id"`
	BlockerID int64     `db:"blocker_id"`
	BlockedID int64     `db:"blocked_id"`
	CreatedAt time.Time `db:"created_at"`
}

type UserReport struct {
	ID             int64     `db:"id"`
	ReporterID     int64     `db:"reporter_id"`
	ReportedID     int64     `db:"reported_id"`
	ConversationID *int64    `db:"conversation_id"`
	Reason         string    `db:"reason"`
	CreatedAt      time.Time `db:"created_at"`
}
