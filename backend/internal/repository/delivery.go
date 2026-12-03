package repository

import (
	"context"
	"time"

	"chat-app/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Store) DeliveryPosition(ctx context.Context) (uint64, error) {
	var sequence model.DeliverySequence
	err := s.db.WithContext(ctx).Take(&sequence, 1).Error
	return sequence.Last, err
}

// DispatchDeliveries assigns positions only to committed outbox rows. Holding the
// sequence lock until commit prevents a gateway from skipping a late commit.
func (s *Store) DispatchDeliveries(ctx context.Context, limit int) (int, error) {
	var count int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var sequence model.DeliverySequence
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&sequence, 1).Error; err != nil {
			return err
		}
		var pending []model.DeliveryOutbox
		if err := tx.Select("message_id").Where("sequence IS NULL").Order("message_id").
			Limit(limit).Find(&pending).Error; err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		now := time.Now()
		for _, row := range pending {
			sequence.Last++
			if err := tx.Model(&row).Updates(map[string]any{"sequence": sequence.Last, "dispatched_at": now}).Error; err != nil {
				return err
			}
		}
		count = len(pending)
		return tx.Model(&sequence).Update("last", sequence.Last).Error
	})
	return count, err
}

type DeliveryTimeline struct {
	MessageID        uint       `json:"message_id"`
	SavedAt          time.Time  `json:"saved_at"`
	Dispatched       bool       `json:"dispatched"`
	DispatchedAt     *time.Time `json:"dispatched_at"`
	RecipientCount   int        `json:"recipient_count"`
	DeliveredCount   int        `json:"delivered_count"`
	ReadCount        int        `json:"read_count"`
	FirstDeliveredAt *time.Time `json:"first_delivered_at"`
	FirstReadAt      *time.Time `json:"first_read_at"`
}

func (s *Store) Timeline(ctx context.Context, id, sender uint) (DeliveryTimeline, error) {
	var result DeliveryTimeline
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var msg model.Message
		if err := tx.Select("id", "created_at").Where("id = ? AND sender_id = ?", id, sender).Take(&msg).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.Notification{}).Where("message_id = ?", id).
			Select(`COUNT(*) AS recipient_count, COUNT(COALESCE(delivered_at, read_at)) AS delivered_count,
				COUNT(read_at) AS read_count, MIN(delivered_at) AS first_delivered_at, MIN(read_at) AS first_read_at`).
			Scan(&result).Error; err != nil {
			return err
		}
		var rows []model.DeliveryOutbox
		if err := tx.Select("sequence", "dispatched_at").Where("message_id = ?", id).Limit(1).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) > 0 {
			result.Dispatched = rows[0].Sequence != nil
			result.DispatchedAt = rows[0].DispatchedAt
		}
		result.MessageID, result.SavedAt = msg.ID, msg.CreatedAt
		return nil
	})
	return result, err
}

func (s *Store) AcknowledgeDelivery(ctx context.Context, user uint, ids []uint) error {
	return s.db.WithContext(ctx).Model(&model.Notification{}).
		Where("user_id = ? AND message_id IN ? AND delivered_at IS NULL AND read_at IS NULL", user, ids).
		Update("delivered_at", time.Now()).Error
}

func (s *Store) ReadDeliveries(ctx context.Context, after uint64, limit int) ([]model.DeliveryOutbox, error) {
	var rows []model.DeliveryOutbox
	err := s.db.WithContext(ctx).Where("sequence > ?", after).Order("sequence").Limit(limit).Find(&rows).Error
	return rows, err
}
