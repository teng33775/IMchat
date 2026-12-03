package websocket

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"chat-app/pkg/config"

	"github.com/gorilla/websocket"
)

type Message struct {
	ReplyToID       *uint   `json:"reply_to_id,omitempty"`
	ReplyAtMS       *int    `json:"reply_at_ms,omitempty"`
	ClientMessageID *string `json:"client_msg_id,omitempty"`
	Type            string  `json:"type"`
	To              *uint   `json:"to,omitempty"`
	RoomID          *uint   `json:"room_id,omitempty"`
	Content         string  `json:"content,omitempty"`
}

func NewUpgrader(cfg config.WebSocket) websocket.Upgrader {
	return websocket.Upgrader{
		ReadBufferSize:   cfg.ReadBufferSize,
		WriteBufferSize:  cfg.WriteBufferSize,
		HandshakeTimeout: cfg.HandshakeTimeout,
		Error: func(w http.ResponseWriter, _ *http.Request, status int, _ error) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "WebSocket 升级失败"})
		},
	}
}

func (c *Client) Send(ctx context.Context, event any) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	select {
	case <-c.done:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	case c.send <- payload:
		return nil
	}
}

func (c *Client) Run(ctx context.Context, cfg config.WebSocket, receive func(context.Context, []byte), pong func()) {
	writerCtx, stop := context.WithCancel(ctx)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer stop()
		c.writePump(writerCtx, cfg.PingPeriod)
	}()
	defer func() {
		stop()
		_ = c.conn.Close()
		<-writerDone
	}()
	c.conn.SetReadLimit(cfg.MaxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(cfg.PongWait))
	c.conn.SetPongHandler(func(string) error {
		err := c.conn.SetReadDeadline(time.Now().Add(cfg.PongWait))
		pong()
		return err
	})

	for writerCtx.Err() == nil {
		frame, payload, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		if frame != websocket.TextMessage {
			_ = c.Send(writerCtx, map[string]string{"type": "error", "message": "请发送 JSON 文本帧"})
			continue
		}
		receive(writerCtx, payload)
	}
}

func (c *Client) writePump(ctx context.Context, pingPeriod time.Duration) {
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()
	defer c.conn.Close()
	for {
		kind := websocket.TextMessage
		var payload []byte
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case payload = <-c.send:
		case <-ticker.C:
			kind = websocket.PingMessage
		}
		_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := c.conn.WriteMessage(kind, payload); err != nil {
			return
		}
	}
}
