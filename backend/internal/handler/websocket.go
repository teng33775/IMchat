package handler

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"chat-app/internal/service"
	"chat-app/pkg/config"
	"chat-app/pkg/websocket"

	"github.com/gin-gonic/gin"
)

func (a *API) HandleWebSocket(hub *websocket.Hub, cfg config.WebSocket) gin.HandlerFunc {
	upgrader := websocket.NewUpgrader(cfg)
	return func(c *gin.Context) {
		userID := c.GetUint("user_id")
		expires := c.MustGet("expires_at").(time.Time)
		conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		client := websocket.NewClient(userID, conn)
		if !hub.Register(client) {
			return
		}
		defer hub.Unregister(client)

		ctx, cancel := context.WithDeadline(c.Request.Context(), expires)
		defer cancel()
		presenceCall := func(call func(context.Context, uint) error) {
			timeout, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			if err := call(timeout, userID); err != nil {
				log.Printf("更新用户 %d 在线状态失败: %v", userID, err)
			}
		}
		presenceCall(a.Presence.Connect)
		defer presenceCall(a.Presence.Disconnect)

		replayDone := make(chan struct{})
		go func() {
			defer close(replayDone)
			replayCtx, stop := context.WithTimeout(ctx, 30*time.Second)
			defer stop()
			if err := a.Notifications.PushOfflineMessages(replayCtx, client); err != nil && ctx.Err() == nil {
				log.Printf("用户 %d 离线消息补发失败: %v", userID, err)
				if replayCtx.Err() == nil {
					_ = client.Send(replayCtx, map[string]string{"type": "error", "message": "离线消息补发失败，可通过通知接口查询"})
				}
			}
		}()
		client.Run(ctx, cfg, func(frameCtx context.Context, payload []byte) {
			a.handleFrame(frameCtx, client, payload)
		}, func() {
			presenceCall(a.Presence.UpdateLastSeen)
		})
		cancel()
		<-replayDone
	}
}

func (a *API) handleFrame(ctx context.Context, client *websocket.Client, payload []byte) {
	var msg websocket.Message
	err := json.Unmarshal(payload, &msg)
	if err != nil {
		err = service.ErrInvalid
	} else {
		switch msg.Type {
		case "ping":
			_ = client.Send(ctx, map[string]any{"type": "pong", "timestamp": time.Now().Unix()})
			return
		case "message":
			timeout, stop := context.WithTimeout(ctx, 10*time.Second)
			saved, sendErr := a.Chat.SendMessage(timeout, client.UserID, service.MessageRequest{
				ReceiverID: msg.To, RoomID: msg.RoomID, Content: msg.Content, Type: "text",
				ClientMessageID: msg.ClientMessageID,
				ReplyToID:       msg.ReplyToID, ReplyAtMS: msg.ReplyAtMS,
			})
			stop()
			err = sendErr
			if err == nil && msg.ClientMessageID != nil {
				_ = client.Send(ctx, map[string]any{"type": "message_ack", "data": saved})
			}
		default:
			err = service.ErrInvalid
		}
	}
	if err != nil {
		_, message := errorResponse(err)
		_ = client.Send(ctx, map[string]string{"type": "error", "message": message})
	}
}
