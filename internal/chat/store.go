// Package chat is the chat-service's domain package: SQL access (store.go),
// pure business rules ported from chat/services.py (service.go), HTTP
// handlers ported from chat/views.py (handlers.go), and response shaping
// ported from chat/serializers.py (dto.go).
package chat

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"duo/chat-service/internal/models"
)

var ErrNotFound = errors.New("not found")
var ErrForbidden = errors.New("forbidden")

type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// ---- shadow users / matches (populated by internal/sync) ----------------

func (s *Store) UpsertUser(ctx context.Context, u models.User) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, username, full_name, photo_url, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (id) DO UPDATE SET
			username = EXCLUDED.username,
			full_name = EXCLUDED.full_name,
			photo_url = EXCLUDED.photo_url,
			updated_at = now()
	`, u.ID, u.Username, u.FullName, u.PhotoURL)
	return err
}

func (s *Store) GetUser(ctx context.Context, id int64) (*models.User, error) {
	var u models.User
	err := s.pool.QueryRow(ctx, `SELECT id, username, full_name, photo_url, updated_at FROM users WHERE id = $1`, id).
		Scan(&u.ID, &u.Username, &u.FullName, &u.PhotoURL, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Store) GetUsers(ctx context.Context, ids []int64) (map[int64]models.User, error) {
	out := map[int64]models.User{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT id, username, full_name, photo_url, updated_at FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u models.User
		if err := rows.Scan(&u.ID, &u.Username, &u.FullName, &u.PhotoURL, &u.UpdatedAt); err != nil {
			return nil, err
		}
		out[u.ID] = u
	}
	return out, rows.Err()
}

// UpsertMatch stores the shadow match and guarantees a conversation exists
// for it, mirroring chat/services.py's ensure_conversations_for_user.
func (s *Store) UpsertMatch(ctx context.Context, m models.Match) (*models.Conversation, error) {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO matches (id, user1_id, user2_id, matched_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET user1_id = EXCLUDED.user1_id, user2_id = EXCLUDED.user2_id
	`, m.ID, m.User1ID, m.User2ID, m.MatchedAt)
	if err != nil {
		return nil, fmt.Errorf("upsert match: %w", err)
	}
	return s.ensureConversationForMatch(ctx, m.ID)
}

func (s *Store) DeleteMatch(ctx context.Context, matchID int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM matches WHERE id = $1`, matchID)
	return err
}

func (s *Store) ensureConversationForMatch(ctx context.Context, matchID int64) (*models.Conversation, error) {
	var existingID int64
	err := s.pool.QueryRow(ctx, `SELECT id FROM conversations WHERE match_id = $1`, matchID).Scan(&existingID)
	if err == nil {
		return s.GetConversationByID(ctx, existingID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	for i := 0; i < 20; i++ {
		publicID, genErr := generatePublicID()
		if genErr != nil {
			return nil, genErr
		}
		var id int64
		insertErr := s.pool.QueryRow(ctx, `
			INSERT INTO conversations (match_id, public_id) VALUES ($1, $2)
			ON CONFLICT (public_id) DO NOTHING
			RETURNING id
		`, matchID, publicID).Scan(&id)
		if insertErr == nil {
			return s.GetConversationByID(ctx, id)
		}
		if !errors.Is(insertErr, pgx.ErrNoRows) {
			return nil, insertErr
		}
	}
	return nil, errors.New("could not allocate a unique conversation public_id")
}

// EnsureConversationsForUser backfills conversations for any shadow matches
// that don't have one yet (parity with GET /conversations/ in the Django
// view, which self-heals missing threads on read).
func (s *Store) EnsureConversationsForUser(ctx context.Context, userID int64) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id FROM matches m
		LEFT JOIN conversations c ON c.match_id = m.id
		WHERE (m.user1_id = $1 OR m.user2_id = $1) AND c.id IS NULL
	`, userID)
	if err != nil {
		return 0, err
	}
	var missing []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		missing = append(missing, id)
	}
	rows.Close()

	created := 0
	for _, matchID := range missing {
		if _, err := s.ensureConversationForMatch(ctx, matchID); err != nil {
			return created, err
		}
		created++
	}
	return created, nil
}

func generatePublicID() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(9_000_000_000))
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(n.Int64()+1_000_000_000, 10), nil
}

// ---- conversations --------------------------------------------------------

const conversationSelect = `
	SELECT c.id, c.match_id, c.public_id, c.user1_last_typed, c.user2_last_typed,
	       c.last_message_at, c.created_at, m.user1_id, m.user2_id, m.matched_at
	FROM conversations c
	JOIN matches m ON m.id = c.match_id
`

func scanConversation(row pgx.Row) (*models.Conversation, error) {
	var c models.Conversation
	err := row.Scan(&c.ID, &c.MatchID, &c.PublicID, &c.User1LastTyped, &c.User2LastTyped,
		&c.LastMessageAt, &c.CreatedAt, &c.MatchUser1ID, &c.MatchUser2ID, &c.MatchedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *Store) GetConversationByID(ctx context.Context, id int64) (*models.Conversation, error) {
	return scanConversation(s.pool.QueryRow(ctx, conversationSelect+" WHERE c.id = $1", id))
}

// ResolveConversation accepts the 10-digit public_id, with a legacy
// short-numeric-id fallback, matching chat/views.py's resolve_conversation.
func (s *Store) ResolveConversation(ctx context.Context, lookup string) (*models.Conversation, error) {
	key := strings.TrimSpace(lookup)
	convo, err := scanConversation(s.pool.QueryRow(ctx, conversationSelect+" WHERE c.public_id = $1", key))
	if err == nil {
		return convo, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if id, convErr := strconv.ParseInt(key, 10, 64); convErr == nil && len(key) < 10 {
		return scanConversation(s.pool.QueryRow(ctx, conversationSelect+" WHERE c.id = $1", id))
	}
	return nil, ErrNotFound
}

type ConversationRow struct {
	Conversation models.Conversation
	Pref         *models.ConversationPreference
	UnreadCount  int
}

// ListConversations mirrors query_optimization.conversation_list_queryset:
// optionally filter archived/unread, newest activity first.
func (s *Store) ListConversations(ctx context.Context, userID int64, showArchived, unreadOnly bool, limit, offset int) ([]ConversationRow, error) {
	query := conversationSelect + `
		LEFT JOIN conversation_preferences p ON p.conversation_id = c.id AND p.user_id = $1
		WHERE (m.user1_id = $1 OR m.user2_id = $1)
	`
	args := []any{userID}
	if showArchived {
		query += " AND p.is_archived = true"
	} else {
		query += " AND COALESCE(p.is_archived, false) = false"
	}
	if unreadOnly {
		query += ` AND EXISTS (
			SELECT 1 FROM messages msg
			WHERE msg.conversation_id = c.id AND msg.is_read = false AND msg.sender_id != $1
		)`
	}
	query += " ORDER BY c.last_message_at DESC NULLS LAST, c.created_at DESC LIMIT $2 OFFSET $3"
	args = append(args, limit, offset)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ConversationRow
	for rows.Next() {
		var c models.Conversation
		var pref models.ConversationPreference
		var prefID, prefUserID, prefConvoID *int64
		var nickname *string
		var isArchived, isMuted, isPinned, notifyScreenshots, secureChat *bool
		if err := rows.Scan(&c.ID, &c.MatchID, &c.PublicID, &c.User1LastTyped, &c.User2LastTyped,
			&c.LastMessageAt, &c.CreatedAt, &c.MatchUser1ID, &c.MatchUser2ID, &c.MatchedAt,
			&prefID, &prefUserID, &prefConvoID, &nickname, &isArchived, &isMuted, &isPinned,
			&notifyScreenshots, &secureChat, &pref.UpdatedAt); err != nil {
			return nil, err
		}
		row := ConversationRow{Conversation: c}
		if prefID != nil {
			pref.ID = *prefID
			pref.Nickname = derefStr(nickname)
			pref.IsArchived = derefBool(isArchived)
			pref.IsMuted = derefBool(isMuted)
			pref.IsPinned = derefBool(isPinned)
			pref.NotifyScreenshots = notifyScreenshots == nil || *notifyScreenshots
			pref.SecureChat = derefBool(secureChat)
			row.Pref = &pref
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func derefStr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
func derefBool(v *bool) bool {
	if v == nil {
		return false
	}
	return *v
}

func (s *Store) UnreadCounts(ctx context.Context, convoIDs []int64, userID int64) (map[int64]int, error) {
	out := map[int64]int{}
	if len(convoIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT conversation_id, COUNT(*) FROM messages
		WHERE conversation_id = ANY($1) AND is_read = false AND sender_id != $2
		GROUP BY conversation_id
	`, convoIDs, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		out[id] = count
	}
	return out, rows.Err()
}

func (s *Store) LastMessages(ctx context.Context, convoIDs []int64) (map[int64]models.Message, error) {
	out := map[int64]models.Message{}
	if len(convoIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (conversation_id) id, conversation_id, sender_id, content, image_url,
		       message_type, event_code, reply_to_id, "timestamp", delivered_at, read_at, edited_at,
		       is_read, is_deleted_for_everyone
		FROM messages
		WHERE conversation_id = ANY($1)
		ORDER BY conversation_id, "timestamp" DESC, id DESC
	`, convoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out[m.ConversationID] = m
	}
	return out, rows.Err()
}

// ---- messages ---------------------------------------------------------

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMessage(row rowScanner) (models.Message, error) {
	var m models.Message
	err := row.Scan(&m.ID, &m.ConversationID, &m.SenderID, &m.Content, &m.ImageURL, &m.MessageType,
		&m.EventCode, &m.ReplyToID, &m.Timestamp, &m.DeliveredAt, &m.ReadAt, &m.EditedAt, &m.IsRead,
		&m.IsDeletedForEveryone)
	return m, err
}

const messageSelect = `
	SELECT id, conversation_id, sender_id, content, image_url, message_type, event_code,
	       reply_to_id, "timestamp", delivered_at, read_at, edited_at, is_read, is_deleted_for_everyone
	FROM messages
`

func (s *Store) GetMessage(ctx context.Context, id int64) (*models.Message, error) {
	m, err := scanMessage(s.pool.QueryRow(ctx, messageSelect+" WHERE id = $1", id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (s *Store) ListMessages(ctx context.Context, convoID int64, limit int, beforeID *int64) ([]models.Message, error) {
	query := messageSelect + " WHERE conversation_id = $1"
	args := []any{convoID}
	if beforeID != nil {
		query += " AND id < $2"
		args = append(args, *beforeID)
	}
	query += fmt.Sprintf(" ORDER BY \"timestamp\" DESC, id DESC LIMIT %d", limit)

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []models.Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	// caller wants chronological order (oldest first), we queried newest first
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

type NewMessage struct {
	ConversationID int64
	SenderID       int64
	Content        string
	ImageURL       string
	MessageType    string
	EventCode      string
	ReplyToID      *int64
}

func (s *Store) CreateMessage(ctx context.Context, in NewMessage) (*models.Message, error) {
	var id int64
	var ts time.Time
	err := s.pool.QueryRow(ctx, `
		INSERT INTO messages (conversation_id, sender_id, content, image_url, message_type, event_code, reply_to_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id, "timestamp"
	`, in.ConversationID, in.SenderID, in.Content, in.ImageURL, in.MessageType, in.EventCode, in.ReplyToID).Scan(&id, &ts)
	if err != nil {
		return nil, err
	}
	if err := s.TouchConversationActivity(ctx, in.ConversationID, ts); err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, id)
}

func (s *Store) TouchConversationActivity(ctx context.Context, convoID int64, when time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE conversations SET last_message_at = $2 WHERE id = $1`, convoID, when)
	return err
}

func (s *Store) MarkMessagesRead(ctx context.Context, convoID, readerID int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE messages SET is_read = true, read_at = now()
		WHERE conversation_id = $1 AND sender_id != $2 AND is_read = false
		RETURNING id
	`, convoID, readerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := s.pool.Exec(ctx, `
			UPDATE messages SET delivered_at = now() WHERE id = ANY($1) AND delivered_at IS NULL
		`, ids); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func (s *Store) MarkMessagesDelivered(ctx context.Context, convoID, recipientID int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE messages SET delivered_at = now()
		WHERE conversation_id = $1 AND sender_id != $2 AND delivered_at IS NULL
		RETURNING id
	`, convoID, recipientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) DeleteMessageForUser(ctx context.Context, msg *models.Message, userID int64, deleteType string) (bool, error) {
	if deleteType == "for_everyone" {
		if msg.SenderID != userID {
			return false, nil
		}
		_, err := s.pool.Exec(ctx, `UPDATE messages SET is_deleted_for_everyone = true WHERE id = $1`, msg.ID)
		return err == nil, err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO message_deleted_by (message_id, user_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING
	`, msg.ID, userID)
	return err == nil, err
}

func (s *Store) IsDeletedForUser(ctx context.Context, messageID, userID int64) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_deleted_by WHERE message_id = $1 AND user_id = $2)`, messageID, userID).Scan(&exists)
	return exists, err
}

func (s *Store) ClearHistoryForUser(ctx context.Context, convoID, userID int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO message_deleted_by (message_id, user_id)
		SELECT id, $2 FROM messages WHERE conversation_id = $1
		ON CONFLICT DO NOTHING
	`, convoID, userID)
	return err
}

func (s *Store) EditMessage(ctx context.Context, messageID, userID int64, content string) (*models.Message, error) {
	msg, err := s.GetMessage(ctx, messageID)
	if err != nil {
		return nil, err
	}
	if msg.SenderID != userID || msg.IsDeletedForEveryone {
		return nil, ErrForbidden
	}
	_, err = s.pool.Exec(ctx, `UPDATE messages SET content = $2, edited_at = now() WHERE id = $1`, messageID, content)
	if err != nil {
		return nil, err
	}
	return s.GetMessage(ctx, messageID)
}

// ---- reactions ----------------------------------------------------------

func (s *Store) ReactionsSummary(ctx context.Context, messageID int64) (map[string][]int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT emoji, user_id FROM message_reactions WHERE message_id = $1 ORDER BY id`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var emoji string
		var userID int64
		if err := rows.Scan(&emoji, &userID); err != nil {
			return nil, err
		}
		out[emoji] = append(out[emoji], userID)
	}
	return out, rows.Err()
}

func (s *Store) ReactionsSummaryBatch(ctx context.Context, messageIDs []int64) (map[int64]map[string][]int64, error) {
	out := map[int64]map[string][]int64{}
	if len(messageIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT message_id, emoji, user_id FROM message_reactions WHERE message_id = ANY($1) ORDER BY id`, messageIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var msgID, userID int64
		var emoji string
		if err := rows.Scan(&msgID, &emoji, &userID); err != nil {
			return nil, err
		}
		if out[msgID] == nil {
			out[msgID] = map[string][]int64{}
		}
		out[msgID][emoji] = append(out[msgID][emoji], userID)
	}
	return out, rows.Err()
}

func (s *Store) ToggleReaction(ctx context.Context, messageID, userID int64, emoji string) (map[string][]int64, error) {
	var existed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_reactions WHERE message_id=$1 AND user_id=$2 AND emoji=$3)`,
		messageID, userID, emoji).Scan(&existed)
	if err != nil {
		return nil, err
	}
	if existed {
		if _, err := s.pool.Exec(ctx, `DELETE FROM message_reactions WHERE message_id=$1 AND user_id=$2 AND emoji=$3`, messageID, userID, emoji); err != nil {
			return nil, err
		}
	} else {
		if _, err := s.pool.Exec(ctx, `INSERT INTO message_reactions (message_id, user_id, emoji) VALUES ($1,$2,$3)`, messageID, userID, emoji); err != nil {
			return nil, err
		}
	}
	return s.ReactionsSummary(ctx, messageID)
}

// ---- blocking / reporting / preferences ---------------------------------

func (s *Store) IsBlocked(ctx context.Context, a, b int64) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM user_blocks
			WHERE (blocker_id = $1 AND blocked_id = $2) OR (blocker_id = $2 AND blocked_id = $1)
		)
	`, a, b).Scan(&exists)
	return exists, err
}

func (s *Store) CreateBlock(ctx context.Context, blocker, blocked int64) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO user_blocks (blocker_id, blocked_id) VALUES ($1, $2) ON CONFLICT DO NOTHING
	`, blocker, blocked)
	return err
}

func (s *Store) CreateReport(ctx context.Context, reporter, reported int64, convoID *int64, reason string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO user_reports (reporter_id, reported_id, conversation_id, reason) VALUES ($1,$2,$3,$4)
	`, reporter, reported, convoID, reason)
	return err
}

func (s *Store) GetOrCreatePreference(ctx context.Context, userID, convoID int64) (*models.ConversationPreference, error) {
	var p models.ConversationPreference
	err := s.pool.QueryRow(ctx, `
		INSERT INTO conversation_preferences (user_id, conversation_id) VALUES ($1, $2)
		ON CONFLICT (user_id, conversation_id) DO UPDATE SET user_id = EXCLUDED.user_id
		RETURNING id, user_id, conversation_id, nickname, is_archived, is_muted, is_pinned, notify_screenshots, secure_chat, updated_at
	`, userID, convoID).Scan(&p.ID, &p.UserID, &p.ConversationID, &p.Nickname, &p.IsArchived, &p.IsMuted,
		&p.IsPinned, &p.NotifyScreenshots, &p.SecureChat, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// IsMutedForUser reports whether userID has muted convoID, used to decide
// whether to fire a push notification (see internal/notify).
func (s *Store) IsMutedForUser(ctx context.Context, userID, convoID int64) (bool, error) {
	pref, err := s.GetPreference(ctx, userID, convoID)
	if err != nil {
		return false, err
	}
	return pref != nil && pref.IsMuted, nil
}

func (s *Store) GetPreference(ctx context.Context, userID, convoID int64) (*models.ConversationPreference, error) {
	var p models.ConversationPreference
	err := s.pool.QueryRow(ctx, `
		SELECT id, user_id, conversation_id, nickname, is_archived, is_muted, is_pinned, notify_screenshots, secure_chat, updated_at
		FROM conversation_preferences WHERE user_id = $1 AND conversation_id = $2
	`, userID, convoID).Scan(&p.ID, &p.UserID, &p.ConversationID, &p.Nickname, &p.IsArchived, &p.IsMuted,
		&p.IsPinned, &p.NotifyScreenshots, &p.SecureChat, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) PreferencesBatch(ctx context.Context, userID int64, convoIDs []int64) (map[int64]models.ConversationPreference, error) {
	out := map[int64]models.ConversationPreference{}
	if len(convoIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, conversation_id, nickname, is_archived, is_muted, is_pinned, notify_screenshots, secure_chat, updated_at
		FROM conversation_preferences WHERE user_id = $1 AND conversation_id = ANY($2)
	`, userID, convoIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p models.ConversationPreference
		if err := rows.Scan(&p.ID, &p.UserID, &p.ConversationID, &p.Nickname, &p.IsArchived, &p.IsMuted,
			&p.IsPinned, &p.NotifyScreenshots, &p.SecureChat, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out[p.ConversationID] = p
	}
	return out, rows.Err()
}

func (s *Store) UpdatePreference(ctx context.Context, p models.ConversationPreference) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE conversation_preferences SET nickname=$3, is_archived=$4, is_muted=$5, is_pinned=$6,
			notify_screenshots=$7, secure_chat=$8, updated_at=now()
		WHERE user_id=$1 AND conversation_id=$2
	`, p.UserID, p.ConversationID, p.Nickname, p.IsArchived, p.IsMuted, p.IsPinned, p.NotifyScreenshots, p.SecureChat)
	return err
}

// ---- typing ---------------------------------------------------------------

func (s *Store) SetTyping(ctx context.Context, convoID int64, isUser1 bool, when time.Time) error {
	col := "user2_last_typed"
	if isUser1 {
		col = "user1_last_typed"
	}
	_, err := s.pool.Exec(ctx, fmt.Sprintf(`UPDATE conversations SET %s = $2 WHERE id = $1`, col), convoID, when)
	return err
}

// ---- security events --------------------------------------------------

func (s *Store) LastSecurityEvent(ctx context.Context, convoID, senderID int64, eventCode string) (*time.Time, error) {
	var ts time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT "timestamp" FROM messages
		WHERE conversation_id = $1 AND sender_id = $2 AND message_type = 'system' AND event_code = $3
		ORDER BY "timestamp" DESC LIMIT 1
	`, convoID, senderID, eventCode).Scan(&ts)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ts, nil
}
