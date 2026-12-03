package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"chat-app/internal/deliveryrpc"
	"chat-app/internal/deliveryrpc/deliverypb"
	"chat-app/internal/model"
	"chat-app/internal/repository"
	"chat-app/pkg/websocket"
)

const deliveryBatchSize = 64
const deliveryPollInterval = 50 * time.Millisecond

// StartDelivery starts an independent reader on each gateway. The database
// serializes dispatchers, so one or several instances can safely dispatch.
func StartDelivery(ctx context.Context, store *repository.Store, hub *websocket.Hub, dispatch bool, grpcAddr, secret string) (func(), error) {
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	position, err := store.DeliveryPosition(startup)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("读取消息投递位置: %w", err)
	}
	var workers sync.WaitGroup
	start := func(work func()) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			work()
		}()
	}
	push := func(id uint64, payload []byte) error { return pushDelivery(hub, id, payload) }
	if grpcAddr != "" {
		conn, err := deliveryrpc.Dial(grpcAddr, secret)
		if err != nil {
			return nil, err
		}
		if dispatch {
			start(func() { RunDispatcher(ctx, store) })
		}
		start(func() {
			defer conn.Close()
			deliveryrpc.Follow(ctx, deliverypb.NewDeliveryServiceClient(conn), position, push)
		})
		return workers.Wait, nil
	}
	if dispatch {
		start(func() { RunDispatcher(ctx, store) })
	}
	start(func() {
		pollDelivery(ctx, "消息推送", func(call context.Context) (int, error) {
			rows, err := store.ReadDeliveries(call, position, deliveryBatchSize)
			if err != nil {
				return 0, err
			}
			for _, row := range rows {
				if err := push(uint64(row.MessageID), row.Payload); err != nil {
					return 0, err
				}
				position = *row.Sequence
			}
			return len(rows), nil
		})
	})
	return workers.Wait, nil
}

func RunDispatcher(ctx context.Context, store *repository.Store) {
	pollDelivery(ctx, "消息分发", func(call context.Context) (int, error) {
		return store.DispatchDeliveries(call, deliveryBatchSize)
	})
}

func pushDelivery(hub *websocket.Hub, id uint64, payload []byte) error {
	var event model.MessageDelivery
	if err := json.Unmarshal(payload, &event); err != nil {
		return fmt.Errorf("解码消息 %d: %w", id, err)
	}
	msg := &event.Message
	if msg.Type != model.MessageTypeRoomLeave && (msg.ReceiverID == nil || *msg.ReceiverID != msg.SenderID) {
		hub.SendToUser(msg.SenderID, MessageEvent{Type: "message", Data: msg})
	}
	for _, recipient := range event.Recipients {
		hub.SendToUser(recipient.UserID, MessageEvent{
			Type: "message", NotificationID: recipient.NotificationID, Data: msg,
		})
	}
	return nil
}

func pollDelivery(ctx context.Context, name string, work func(context.Context) (int, error)) {
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		count, err := work(call)
		cancel()
		delay := deliveryPollInterval
		if err != nil && ctx.Err() == nil {
			log.Printf("%s失败，稍后重试: %v", name, err)
			delay = time.Second
		} else if count == deliveryBatchSize {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
