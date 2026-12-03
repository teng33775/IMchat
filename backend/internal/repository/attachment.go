package repository

import (
	"context"
	"errors"
	"time"

	"chat-app/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrAttachmentUnavailable = errors.New("附件不存在、类型不匹配或已被使用")

func (s *Store) FindUpload(ctx context.Context, user uint, key string) (model.Attachment, error) {
	var attachment model.Attachment
	err := s.db.WithContext(ctx).Where("owner_id = ? AND upload_key = ?", user, key).Take(&attachment).Error
	return attachment, err
}

func (s *Store) SaveUpload(ctx context.Context, attachment *model.Attachment, blob *model.AttachmentBlob) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(attachment).Error; err != nil {
			return err
		}
		blob.AttachmentID = attachment.ID
		return tx.Create(blob).Error
	})
}

func (s *Store) OpenAttachment(ctx context.Context, id, user uint, thumbnail bool) (model.Attachment, []byte, error) {
	var attachment model.Attachment
	var data []byte
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where(`id = ? AND (owner_id = ? OR EXISTS (
			SELECT 1 FROM messages m WHERE m.attachment_id = attachments.id AND
			(m.receiver_id = ? OR EXISTS (
				SELECT 1 FROM room_members rm WHERE rm.room_id = m.room_id AND rm.user_id = ?
			))) )`, id, user, user, user).Take(&attachment).Error; err != nil {
			return err
		}
		var blob model.AttachmentBlob
		column := "data"
		if thumbnail {
			if attachment.Kind != "image" {
				return gorm.ErrRecordNotFound
			}
			column = "thumbnail"
		}
		if err := tx.Select(column).Where("attachment_id = ?", id).Take(&blob).Error; err != nil {
			return err
		}
		data = blob.Data
		if thumbnail {
			data = blob.Thumbnail
		}
		return nil
	})
	return attachment, data, err
}

func (s *Store) DeleteUnusedAttachments(ctx context.Context, cutoff time.Time) (int, error) {
	var count int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []uint
		if err := tx.Model(&model.Attachment{}).Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("used_at IS NULL AND created_at < ?", cutoff).Order("created_at").
			Limit(50).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if err := tx.Where("attachment_id IN ?", ids).Delete(&model.AttachmentBlob{}).Error; err != nil {
			return err
		}
		count = len(ids)
		return tx.Delete(&model.Attachment{}, ids).Error
	})
	return count, err
}
