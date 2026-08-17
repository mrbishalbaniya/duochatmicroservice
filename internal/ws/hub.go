// Package ws implements the chat WebSocket surface: the per-connection
// consumer protocol (consumer.go, ported from chat/consumers.py) and a Hub
// that fans Redis Pub/Sub events out to local connections (hub.go), so any
// chat-service instance can deliver a message regardless of which instance
// holds the recipient's socket.
package ws

import (
	"context"
	"log"
	"strconv"
	"strings"
	"sync"

	"duo/chat-service/internal/realtime"
)

type Hub struct {
	bus *realtime.Bus

	mu      sync.RWMutex
	rooms   map[string]map[*Client]bool
	inboxes map[int64]map[*Client]bool
}

func NewHub(bus *realtime.Bus) *Hub {
	return &Hub{
		bus:     bus,
		rooms:   map[string]map[*Client]bool{},
		inboxes: map[int64]map[*Client]bool{},
	}
}

// Run subscribes to every chatsvc:room:* / chatsvc:inbox:* channel and
// forwards each payload to whichever local clients are in that room/inbox.
// One long-lived pattern subscription regardless of how many rooms are
// active locally.
func (h *Hub) Run(ctx context.Context) {
	pubsub := h.bus.Client().PSubscribe(ctx, "chatsvc:room:*", "chatsvc:inbox:*")
	defer pubsub.Close()

	ch := pubsub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			h.dispatch(msg.Channel, []byte(msg.Payload))
		}
	}
}

func (h *Hub) dispatch(channel string, payload []byte) {
	switch {
	case strings.HasPrefix(channel, "chatsvc:room:"):
		room := strings.TrimPrefix(channel, "chatsvc:room:")
		h.mu.RLock()
		clients := h.rooms[room]
		h.mu.RUnlock()
		for client := range clients {
			client.enqueue(payload)
		}
	case strings.HasPrefix(channel, "chatsvc:inbox:"):
		suffix := strings.TrimPrefix(channel, "chatsvc:inbox:")
		userID, err := strconv.ParseInt(suffix, 10, 64)
		if err != nil {
			return
		}
		h.mu.RLock()
		clients := h.inboxes[userID]
		h.mu.RUnlock()
		for client := range clients {
			client.enqueue(payload)
		}
	}
}

func (h *Hub) joinRoom(room string, client *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[room] == nil {
		h.rooms[room] = map[*Client]bool{}
	}
	h.rooms[room][client] = true
}

func (h *Hub) leaveRoom(room string, client *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.rooms[room], client)
	if len(h.rooms[room]) == 0 {
		delete(h.rooms, room)
	}
}

func (h *Hub) joinInbox(userID int64, client *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inboxes[userID] == nil {
		h.inboxes[userID] = map[*Client]bool{}
	}
	h.inboxes[userID][client] = true
}

func (h *Hub) leaveInbox(userID int64, client *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.inboxes[userID], client)
	if len(h.inboxes[userID]) == 0 {
		delete(h.inboxes, userID)
	}
}

func logf(format string, args ...any) { log.Printf(format, args...) }
