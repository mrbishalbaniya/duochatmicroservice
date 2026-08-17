// Package realtime wraps Redis Pub/Sub so multiple chat-service instances can
// fan a message out to every WebSocket connection for a room, regardless of
// which instance holds the socket. Keys/channels use a "chatsvc:" prefix so
// they never collide with the monolith's own Redis usage (Django cache keys
// are prefixed "duo", channels_redis uses "asgi:*") on the shared REDIS_URL.
package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

type Bus struct {
	client *redis.Client
}

func NewBus(redisURL string) (*Bus, error) {
	opt, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	client := redis.NewClient(opt)
	if err := client.Ping(context.Background()).Err(); err != nil {
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return &Bus{client: client}, nil
}

func (b *Bus) Close() error { return b.client.Close() }

// Client exposes the underlying redis.Client for callers that need
// primitives Bus doesn't wrap directly (e.g. ws.Hub's PSubscribe).
func (b *Bus) Client() *redis.Client { return b.client }

func RoomChannel(conversationID string) string { return "chatsvc:room:" + conversationID }
func InboxChannel(userID int64) string         { return fmt.Sprintf("chatsvc:inbox:%d", userID) }

func (b *Bus) Publish(ctx context.Context, channel string, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	return b.client.Publish(ctx, channel, payload).Err()
}

func (b *Bus) Subscribe(ctx context.Context, channels ...string) *redis.PubSub {
	return b.client.Subscribe(ctx, channels...)
}

// AllowEvent implements a small distributed rate limit (per user, per event
// type) so one abusive socket can't flood a room across every instance.
func (b *Bus) AllowEvent(ctx context.Context, userID int64, eventType string, limit int64, window time.Duration) bool {
	if eventType == "" {
		eventType = "unknown"
	}
	key := fmt.Sprintf("chatsvc:rl:%d:%s", userID, eventType)
	count, err := b.client.Incr(ctx, key).Result()
	if err != nil {
		return true // fail open — Redis hiccups shouldn't block chat
	}
	if count == 1 {
		b.client.Expire(ctx, key, window)
	}
	return count <= limit
}
