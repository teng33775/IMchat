package repository

import (
	"context"
	"encoding/json"
	"time"

	"chat-app/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Store struct {
	db *gorm.DB
}

func NewStore(db *gorm.DB) *Store {
	return &Store{db: db}
}

func (s *Store) CreateUser(ctx context.Context, user *model.User) error {
	return s.db.WithContext(ctx).Create(user).Error
}

func (s *Store) FindUser(ctx context.Context, username string) (model.User, error) {
	var user model.User
	err := s.db.WithContext(ctx).Where("username = ?", username).Take(&user).Error
	return user, err
}

func (s *Store) CreateSession(ctx context.Context, session *model.UserSession) error {
	return s.db.WithContext(ctx).Create(session).Error
}

func (s *Store) SessionActive(ctx context.Context, userID uint, tokenHash string) error {
	var session model.UserSession
	return s.db.WithContext(ctx).
		Where("user_id = ? AND token = ? AND expires_at > ?", userID, tokenHash, time.Now()).
		Take(&session).Error
}

func (s *Store) SetPresence(ctx context.Context, userID uint, status string, now time.Time) error {
	return s.db.WithContext(ctx).Model(&model.User{}).Where("id = ?", userID).
		Updates(map[string]any{"status": status, "last_seen": now}).Error
}

func (s *Store) CreateRoom(ctx context.Context, room *model.Room) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(room).Error; err != nil {
			return err
		}
		return tx.Create(&model.RoomMember{RoomID: room.ID, UserID: room.CreatedBy, Role: "owner"}).Error
	})
}

func (s *Store) JoinRoom(ctx context.Context, roomID, userID uint) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var room model.Room
		if err := tx.Where("id = ? AND type = ?", roomID, "public").Take(&room).Error; err != nil {
			return err
		}
		member := model.RoomMember{RoomID: roomID, UserID: userID, Role: "member"}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&member).Error
	})
}

func (s *Store) LeaveRoom(ctx context.Context, roomID, userID uint) (bool, error) {
	var left bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var members []model.RoomMember
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("room_id = ?", roomID).Find(&members).Error; err != nil {
			return err
		}
		var leaving model.RoomMember
		recipients := make([]model.DeliveryRecipient, 0, len(members))
		for _, member := range members {
			if member.UserID == userID {
				leaving = member
				continue
			}
			recipients = append(recipients, model.DeliveryRecipient{UserID: member.UserID})
		}
		if leaving.ID == 0 || leaving.Role == "owner" {
			return nil
		}
		var user model.User
		if err := tx.Select("username").Take(&user, userID).Error; err != nil {
			return err
		}
		if err := tx.Delete(&leaving).Error; err != nil {
			return err
		}
		msg := model.Message{
			SenderID: userID, RoomID: &roomID, Type: model.MessageTypeRoomLeave,
			Content: user.Username + " 离开了聊天室",
		}
		if err := tx.Create(&msg).Error; err != nil {
			return err
		}
		if err := enqueueDelivery(tx, &msg, recipients); err != nil {
			return err
		}
		left = true
		return nil
	})
	return left && err == nil, err
}

func roomMember(db *gorm.DB, roomID, userID uint) error {
	var member model.RoomMember
	return db.Where("room_id = ? AND user_id = ?", roomID, userID).Take(&member).Error
}

func (s *Store) GetRoom(ctx context.Context, roomID, userID uint) (model.Room, error) {
	var room model.Room
	db := s.db.WithContext(ctx)
	err := db.Where("id = ? AND (type = ? OR EXISTS (SELECT 1 FROM room_members WHERE room_id = rooms.id AND user_id = ?))",
		roomID, "public", userID).Take(&room).Error
	return room, err
}

func (s *Store) GetUserRooms(ctx context.Context, userID uint) ([]model.Room, error) {
	rooms := make([]model.Room, 0)
	db := s.db.WithContext(ctx)
	ids := db.Model(&model.RoomMember{}).Select("room_id").Where("user_id = ?", userID)
	err := db.Where("id IN (?)", ids).Order("id DESC").Find(&rooms).Error
	return rooms, err
}

func (s *Store) FindClientMessage(ctx context.Context, senderID uint, key string) (model.Message, error) {
	var msg model.Message
	err := s.db.WithContext(ctx).Preload("Attachment").Where("sender_id = ? AND client_message_id = ?", senderID, key).Take(&msg).Error
	return msg, err
}

func (s *Store) SaveMessage(ctx context.Context, msg *model.Message) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var recipients []uint
		if msg.RoomID != nil {
			// 锁定成员查询范围，使退房与群消息的收件人快照保持一致。
			var members []model.RoomMember
			if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).
				Where("room_id = ?", *msg.RoomID).Find(&members).Error; err != nil {
				return err
			}
			senderIsMember := false
			for _, member := range members {
				if member.UserID == msg.SenderID {
					senderIsMember = true
					continue
				}
				recipients = append(recipients, member.UserID)
			}
			if !senderIsMember {
				return gorm.ErrRecordNotFound
			}
		} else {
			var recipient model.User
			if err := tx.Select("id").Take(&recipient, *msg.ReceiverID).Error; err != nil {
				return err
			}
			recipients = append(recipients, recipient.ID)
		}
		if msg.ReplyToID != nil {
			quote, err := findQuote(tx, msg)
			if err != nil {
				return err
			}
			msg.Quote = &quote
		}
		if msg.AttachmentID != nil {
			var attachment model.Attachment
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND owner_id = ? AND kind = ? AND used_at IS NULL", *msg.AttachmentID, msg.SenderID, msg.Type).
				Take(&attachment).Error; err != nil {
				if err == gorm.ErrRecordNotFound {
					return ErrAttachmentUnavailable
				}
				return err
			}
			if err := tx.Model(&attachment).Update("used_at", time.Now()).Error; err != nil {
				return err
			}
			msg.Attachment = &attachment
		}
		if err := tx.Omit("Attachment").Create(msg).Error; err != nil {
			return err
		}
		notifications := make([]model.Notification, 0, len(recipients))
		for _, id := range recipients {
			notifications = append(notifications, model.Notification{
				UserID: id, MessageID: msg.ID, Type: "message", Title: "新消息",
			})
		}
		if len(notifications) > 0 {
			if err := tx.CreateInBatches(&notifications, 200).Error; err != nil {
				return err
			}
		}
		deliveryRecipients := make([]model.DeliveryRecipient, 0, len(notifications))
		for _, notification := range notifications {
			deliveryRecipients = append(deliveryRecipients, model.DeliveryRecipient{
				UserID: notification.UserID, NotificationID: notification.ID,
			})
		}
		return enqueueDelivery(tx, msg, deliveryRecipients)
	})
}

func enqueueDelivery(tx *gorm.DB, msg *model.Message, recipients []model.DeliveryRecipient) error {
	payload, err := json.Marshal(model.MessageDelivery{Message: *msg, Recipients: recipients})
	if err != nil {
		return err
	}
	return tx.Create(&model.DeliveryOutbox{MessageID: msg.ID, Payload: payload}).Error
}

func (s *Store) GetMessages(ctx context.Context, userID uint, targetID, roomID, beforeID *uint, page, size int) ([]model.Message, int64, error) {
	items := make([]model.Message, 0)
	var total int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&model.Message{}).Preload("Attachment")
		if roomID != nil {
			if err := roomMember(tx, *roomID, userID); err != nil {
				return err
			}
		}
		query = conversationScope(query, userID, targetID, roomID)
		if beforeID != nil {
			if *beforeID > 0 {
				query = query.Where("id < ?", *beforeID)
			}
			return query.Order("id DESC").Limit(size + 1).Find(&items).Error
		}
		if err := query.Count(&total).Error; err != nil {
			return err
		}
		return query.Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&items).Error
	})
	return items, total, err
}

func (s *Store) ListNotifications(ctx context.Context, userID uint, page, size int) ([]model.Notification, int64, error) {
	items := make([]model.Notification, 0)
	var total int64
	query := s.db.WithContext(ctx).Model(&model.Notification{}).Where("user_id = ?", userID)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Preload("Message.Attachment").Order("id DESC").Offset((page - 1) * size).Limit(size).Find(&items).Error
	return items, total, err
}

func (s *Store) UnreadNotifications(ctx context.Context, userID, after uint, size int) ([]model.Notification, error) {
	items := make([]model.Notification, 0)
	err := s.db.WithContext(ctx).Preload("Message.Attachment").
		Where("user_id = ? AND read_at IS NULL AND id > ?", userID, after).
		Order("id ASC").Limit(size).Find(&items).Error
	return items, err
}

func (s *Store) CountUnread(ctx context.Context, userID uint) (int64, error) {
	var total int64
	err := s.db.WithContext(ctx).Model(&model.Notification{}).
		Where("user_id = ? AND read_at IS NULL", userID).Count(&total).Error
	return total, err
}

func (s *Store) MarkRead(ctx context.Context, userID, id uint, byMessage bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Where("user_id = ?", userID)
		if byMessage {
			query = query.Where("message_id = ?", id)
		} else {
			query = query.Where("id = ?", id)
		}
		var item model.Notification
		if err := query.Take(&item).Error; err != nil {
			return err
		}
		now := time.Now()
		result := tx.Model(&model.Notification{}).Where("id = ? AND read_at IS NULL", item.ID).
			Updates(map[string]any{"read_at": now, "delivered_at": gorm.Expr("COALESCE(delivered_at, ?)", now)})
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		return tx.Model(&model.Message{}).Where("id = ? AND receiver_id = ?", item.MessageID, userID).
			Update("status", "read").Error
	})
}
