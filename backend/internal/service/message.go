package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"chat-app/internal/model"
	"chat-app/internal/repository"

	"gorm.io/gorm"
)

type Chat struct {
	store *repository.Store
}

type MessageRequest struct {
	ClientMessageID *string `json:"client_msg_id"`
	ReceiverID      *uint   `json:"receiver_id"`
	RoomID          *uint   `json:"room_id"`
	AttachmentID    *uint   `json:"attachment_id"`
	ReplyToID       *uint   `json:"reply_to_id"`
	ReplyAtMS       *int    `json:"reply_at_ms"`
	Content         string  `json:"content"`
	Type            string  `json:"type"`
}

type MessageEvent struct {
	Type           string         `json:"type"`
	NotificationID uint           `json:"notification_id,omitempty"`
	Offline        bool           `json:"offline,omitempty"`
	Data           *model.Message `json:"data"`
}

func NewChat(store *repository.Store) *Chat {
	return &Chat{store: store}
}

var clientMessageIDPattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
var ErrMessageKeyConflict = errors.New("client_msg_id 已用于不同的消息")
var ErrQuoteTarget = repository.ErrQuoteTarget
var ErrQuoteAnchor = repository.ErrQuoteAnchor

func validTarget(person, room *uint) bool {
	return (person != nil && *person > 0 && room == nil) ||
		(room != nil && *room > 0 && person == nil)
}

func (s *Chat) SendMessage(ctx context.Context, userID uint, req MessageRequest) (model.Message, error) {
	if !validTarget(req.ReceiverID, req.RoomID) || !utf8.ValidString(req.Content) ||
		utf8.RuneCountInString(req.Content) > 2000 {
		return model.Message{}, ErrInvalid
	}
	if (req.ReplyToID != nil && *req.ReplyToID == 0) ||
		(req.ReplyAtMS != nil && (req.ReplyToID == nil || *req.ReplyAtMS < 0)) {
		return model.Message{}, ErrQuoteAnchor
	}
	switch req.Type {
	case "":
		req.Type = "text"
	case "text", "image", "file", "voice":
	default:
		return model.Message{}, ErrInvalid
	}
	if req.AttachmentID != nil {
		if *req.AttachmentID == 0 || (req.Type != "image" && req.Type != "voice") {
			return model.Message{}, ErrInvalid
		}
	} else if req.Type == "voice" || strings.TrimSpace(req.Content) == "" {
		return model.Message{}, ErrInvalid
	}
	if req.ClientMessageID != nil {
		if !clientMessageIDPattern.MatchString(*req.ClientMessageID) {
			return model.Message{}, ErrInvalid
		}
		msg, err := s.findRetry(ctx, userID, req)
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return msg, err
		}
	}
	msg := model.Message{SenderID: userID, ReceiverID: req.ReceiverID, RoomID: req.RoomID,
		ClientMessageID: req.ClientMessageID, AttachmentID: req.AttachmentID,
		ReplyToID: req.ReplyToID, ReplyAtMS: req.ReplyAtMS,
		Content: req.Content, Type: req.Type, Status: "sent"}
	err := s.store.SaveMessage(ctx, &msg)
	if err != nil && req.ClientMessageID != nil {
		// A concurrent request may have committed after the first lookup.
		existing, lookupErr := s.findRetry(ctx, userID, req)
		if lookupErr == nil || errors.Is(lookupErr, ErrMessageKeyConflict) {
			return existing, lookupErr
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) && req.RoomID != nil {
		return msg, ErrForbidden
	}
	if errors.Is(err, repository.ErrAttachmentUnavailable) {
		return msg, ErrAttachmentUnavailable
	}
	return msg, err
}

func (s *Chat) findRetry(ctx context.Context, sender uint, req MessageRequest) (model.Message, error) {
	msg, err := s.store.FindClientMessage(ctx, sender, *req.ClientMessageID)
	if err != nil {
		return msg, err
	}
	if !sameID(msg.ReceiverID, req.ReceiverID) || !sameID(msg.RoomID, req.RoomID) ||
		!sameID(msg.AttachmentID, req.AttachmentID) || !sameID(msg.ReplyToID, req.ReplyToID) ||
		!sameID(msg.ReplyAtMS, req.ReplyAtMS) || msg.Content != req.Content || msg.Type != req.Type {
		return model.Message{}, ErrMessageKeyConflict
	}
	return msg, nil
}

func sameID[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s *Chat) GetMessage(ctx context.Context, user, id uint) (model.Message, error) {
	return s.store.GetMessage(ctx, id, user)
}

func (s *Chat) Timeline(ctx context.Context, user, id uint) (repository.DeliveryTimeline, error) {
	return s.store.Timeline(ctx, id, user)
}

func (s *Chat) AcknowledgeDelivery(ctx context.Context, user uint, ids []uint) error {
	if len(ids) == 0 || len(ids) > 50 {
		return ErrInvalid
	}
	for _, id := range ids {
		if id == 0 {
			return ErrInvalid
		}
	}
	return s.store.AcknowledgeDelivery(ctx, user, ids)
}

func (s *Chat) GetMessages(ctx context.Context, userID uint, targetID, roomID, beforeID *uint, page, size int) ([]model.Message, int64, error) {
	if !validTarget(targetID, roomID) {
		return nil, 0, ErrInvalid
	}
	items, total, err := s.store.GetMessages(ctx, userID, targetID, roomID, beforeID, page, size)
	if errors.Is(err, gorm.ErrRecordNotFound) && roomID != nil {
		return nil, 0, ErrForbidden
	}
	return items, total, err
}
