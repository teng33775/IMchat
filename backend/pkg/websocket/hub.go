package websocket

import (
	"encoding/json"
	"sync"

	"github.com/gorilla/websocket"
)

type Hub struct {
	mu sync.Mutex
	users map[uint]map[*Client]struct{}
	closed bool
}

func NewHub() *Hub {
	return &Hub{users: make(map[uint]map[*Client]struct{})}
}

func (h *Hub) Register(c *Client) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.users[c.UserID] == nil {
		h.users[c.UserID] = make(map[*Client]struct{})
	}
	h.users[c.UserID][c] = struct{}{}
	return true
}

func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(c)
}

func (h *Hub) remove(c *Client) {
	connections := h.users[c.UserID]
	if _, ok := connections[c]; !ok {
		return
	}
	delete(connections, c)
	if len(connections) == 0 {
		delete(h.users, c.UserID)
	}
	close(c.done)
	_ = c.conn.Close()
}

func (h *Hub) SendToUser(userID uint, event any) {
	payload, err := json.Marshal(event)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.users[userID] {
		select {
		case c.send <- payload:
		default:
			h.remove(c)
		}
	}
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for _, connections := range h.users {
		for c := range connections {
			h.remove(c)
		}
	}
}

type Client struct {
	UserID uint
	conn *websocket.Conn
	send chan []byte
	done chan struct{}
}

func NewClient(userID uint, conn *websocket.Conn) *Client {
	return &Client{UserID: userID, conn: conn, send: make(chan []byte, 256), done: make(chan struct{})}
}
