package chat

import (
	"strings"
	"time"
	"unicode"

	"duo/chat-service/internal/models"
)

const MaxMessageLength = 5000
const securityEventDebounce = 2 * time.Second

// SanitizeMessageContent trims whitespace, strips control characters (except
// newlines/tabs) and truncates — a pragmatic port of
// duo_project.security.sanitize.sanitize_plain_text for plain-text chat
// content (no HTML is ever allowed through either implementation).
func SanitizeMessageContent(content string) string {
	var b strings.Builder
	for _, r := range content {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if len(cleaned) > MaxMessageLength {
		cleaned = string([]rune(cleaned)[:MaxMessageLength])
	}
	return cleaned
}

func InferMessageType(content, imageURL string) string {
	url := strings.ToLower(imageURL)
	if url != "" {
		for _, ext := range []string{".webm", ".ogg", ".mp3", ".wav", ".m4a", ".aac"} {
			if strings.Contains(url, ext) {
				return models.MessageTypeVoice
			}
		}
		return models.MessageTypeImage
	}
	return models.MessageTypeText
}

func ActorDisplayName(u models.User) string {
	name := strings.TrimSpace(u.FullName)
	if name != "" {
		return name
	}
	if u.Username != "" {
		return u.Username
	}
	return "Someone"
}

func FormatSecurityEventContent(actorName, eventCode string) string {
	switch eventCode {
	case models.SecurityEventScreenshot:
		return actorName + " took a screenshot."
	case models.SecurityEventRecordingStarted:
		return actorName + " started screen recording."
	case models.SecurityEventRecordingStopped:
		return actorName + " stopped screen recording."
	default:
		return actorName + " triggered a security event."
	}
}

// ShouldRecordSecurityEvent applies the notify_screenshots preference and a
// short debounce window, matching chat/services.py's
// should_record_security_event.
func ShouldRecordSecurityEvent(eventCode string, notifyEnabled bool, lastSameEvent *time.Time) bool {
	if !models.SecurityEventCodes[eventCode] {
		return false
	}
	if !notifyEnabled {
		return false
	}
	if lastSameEvent != nil && time.Since(*lastSameEvent) < securityEventDebounce {
		return false
	}
	return true
}
