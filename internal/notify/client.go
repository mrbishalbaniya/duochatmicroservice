// Package notify calls back into the Django monolith for the two things
// that stay centralized there: push notifications (FCM setup/templates/
// DeviceToken already live in the `notifications` app) and unmatching
// (Match/Swipe rows are monolith-owned authoritative data, not shadowed
// here). Every call is best-effort: a monolith outage must never block a
// chat send.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL, token string) *Client {
	return &Client{
		baseURL: baseURL,
		token:   token,
		http:    &http.Client{Timeout: 5 * time.Second},
	}
}

func (c *Client) post(path string, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("notify: marshal failed for %s: %v", path, err)
		return
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		log.Printf("notify: build request failed for %s: %v", path, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		log.Printf("notify: call to %s failed (monolith unreachable, continuing): %v", path, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		log.Printf("notify: %s returned status %d", path, resp.StatusCode)
	}
}

// ChatMessagePush carries everything the monolith needs to send a "new
// message" push without looking anything up itself — chat-service's message
// ids are meaningless to the monolith, since the two services have
// separate databases. Mirrors the fields notifications/workers.py's
// execute_chat_message_push used to read off its own (now unrelated)
// chat.Message row.
type ChatMessagePush struct {
	ConversationPublicID string `json:"conversation_public_id"`
	SenderID             int64  `json:"sender_id"`
	SenderName           string `json:"sender_name"`
	SenderPhoto          string `json:"sender_photo"`
	RecipientID          int64  `json:"recipient_id"`
	MessageType          string `json:"message_type"`
	Content              string `json:"content"`
	HasImage             bool   `json:"has_image"`
}

// MessageReactionPush mirrors execute_message_reaction_push similarly.
type MessageReactionPush struct {
	ConversationPublicID string `json:"conversation_public_id"`
	MessageID            int64  `json:"message_id"`
	RecipientID          int64  `json:"recipient_id"`
	ReactorID            int64  `json:"reactor_id"`
	ReactorName          string `json:"reactor_name"`
	ReactorPhoto         string `json:"reactor_photo"`
	Emoji                string `json:"emoji"`
}

// ChatMessage notifies the monolith to push a "new message" notification.
// Fired in a goroutine by handlers — never blocks the HTTP response.
func (c *Client) ChatMessage(payload ChatMessagePush) {
	go c.post("/api/internal/notifications/chat-message/", payload)
}

func (c *Client) MessageReaction(payload MessageReactionPush) {
	go c.post("/api/internal/notifications/chat-reaction/", payload)
}

// RequestUnmatch asks the monolith to perform the authoritative unmatch
// (delete matching.Match, set both swipes to SKIP). The monolith's existing
// Match post_delete signal then calls back to DELETE /internal/matches/:id
// here to drop the shadow copy — see duo_project/realtime/signals.py.
func (c *Client) RequestUnmatch(matchID, userID, otherUserID int64) error {
	body, _ := json.Marshal(map[string]any{
		"match_id":      matchID,
		"user_id":       userID,
		"other_user_id": otherUserID,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.baseURL+"/api/internal/matching/unmatch/", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return &httpStatusError{resp.StatusCode}
	}
	return nil
}

type httpStatusError struct{ Code int }

func (e *httpStatusError) Error() string { return "unexpected status from monolith" }
