package service

import (
	"context"

	"chat-app/internal/model"
	"chat-app/internal/repository"
	"chat-app/pkg/websocket"
)

type Notifications struct {
	store *repository.Store
}

func NewNotifications(store *repository.Store) *Notifications {
	return &Notifications{store: store}
}

func (s *Notifications) List(ctx context.Context, user uint, page, size int) ([]model.Notification, int64, error) {
	return s.store.ListNotifications(ctx, user, page, size)
}

func (s *Notifications) MarkAsRead(ctx context.Context, user, id uint, byMessage bool) error {
	return s.store.MarkRead(ctx, user, id, byMessage)
}

func (s *Notifications) GetUnreadCount(ctx context.Context, user uint) (int64, error) {
	return s.store.CountUnread(ctx, user)
}

func (s *Notifications) PushOfflineMessages(ctx context.Context, client *websocket.Client) error {
	var after uint
	const batch = 100
	for {
		items, err := s.store.UnreadNotifications(ctx, client.UserID, after, batch)
		if err != nil {
			return err
		}
		for _, item := range items {
			event := MessageEvent{Type: "message", NotificationID: item.ID, Offline: true, Data: item.Message}
			if err := client.Send(ctx, event); err != nil {
				return err
			}
			after = item.ID
		}
		if len(items) < batch {
			return nil
		}
	}
}
