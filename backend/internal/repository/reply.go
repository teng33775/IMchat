package repository

import (
	"context"
	"errors"

	"chat-app/internal/model"
	"gorm.io/gorm"
)

var ErrQuoteTarget = errors.New("只能引用同一会话中的消息")
var ErrQuoteAnchor = errors.New("语音引用的时间点无效")

func conversationScope(query *gorm.DB, user uint, targetID, roomID *uint) *gorm.DB {
	if roomID != nil {
		return query.Where("room_id = ?", *roomID)
	}
	return query.Where("room_id IS NULL AND ((sender_id = ? AND receiver_id = ?) OR (sender_id = ? AND receiver_id = ?))",
		user, *targetID, *targetID, user)
}

func findQuote(tx *gorm.DB, reply *model.Message) (model.MessageQuote, error) {
	var source model.Message
	query := conversationScope(tx.Preload("Attachment"), reply.SenderID, reply.ReceiverID, reply.RoomID)
	if err := query.Take(&source, *reply.ReplyToID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.MessageQuote{}, ErrQuoteTarget
		}
		return model.MessageQuote{}, err
	}
	if reply.ReplyAtMS != nil && (source.Type != "voice" || source.Attachment == nil ||
		*reply.ReplyAtMS >= source.Attachment.DurationMS) {
		return model.MessageQuote{}, ErrQuoteAnchor
	}
	content := []rune(source.Content)
	excerpt := source.Content
	if len(content) > 100 {
		excerpt = string(content[:100]) + "…"
	}
	return model.MessageQuote{ID: source.ID, SenderID: source.SenderID, Type: source.Type, Excerpt: excerpt}, nil
}

func (s *Store) GetMessage(ctx context.Context, id, user uint) (model.Message, error) {
	var msg model.Message
	err := s.db.WithContext(ctx).Preload("Attachment").Where(`messages.id = ? AND (
		(room_id IS NULL AND (sender_id = ? OR receiver_id = ?))
		OR EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = messages.room_id AND rm.user_id = ?)
	)`, id, user, user, user).Take(&msg).Error
	return msg, err
}
