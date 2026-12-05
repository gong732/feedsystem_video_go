package repository

import (
	"context"
	"errors"
	"time"

	"video-feed/database"
	"video-feed/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func CreateVideoPublishedEvent(tx *gorm.DB, videoID uint) error {
	return tx.Create(&models.OutboxEvent{VideoID: videoID, AvailableAt: time.Now()}).Error
}

// ClaimOutbox 短事务领取一条事件。租约到期后，未投递的事件可重新领取。
func ClaimOutbox(ctx context.Context, lease time.Duration) (*models.OutboxEvent, error) {
	var event models.OutboxEvent
	err := Tx(ctx, func(tx *gorm.DB) error {
		now := time.Now()
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("published_at IS NULL AND available_at <= ?", now).
			Order("available_at, id").Limit(1).Find(&event).Error; err != nil {
			return err
		}
		if event.ID == 0 {
			return nil
		}
		event.Attempts++
		return tx.Model(&event).Updates(map[string]any{
			"available_at": now.Add(lease),
			"attempts":     event.Attempts,
		}).Error
	})
	if err != nil {
		return nil, err
	}
	if event.ID == 0 {
		return nil, nil
	}
	return &event, nil
}

// FinishOutbox 用领取次数校验租约归属，防止旧 Worker 覆盖重新领取后的状态。
// retryAfter 为 0 表示 Kafka 已确认，否则安排下一次投递。
func FinishOutbox(ctx context.Context, event models.OutboxEvent, retryAfter time.Duration) error {
	column, at := "published_at", time.Now()
	if retryAfter > 0 {
		column, at = "available_at", at.Add(retryAfter)
	}
	result := database.DB.WithContext(ctx).Model(&models.OutboxEvent{}).
		Where("id = ? AND attempts = ? AND published_at IS NULL", event.ID, event.Attempts).
		UpdateColumn(column, at)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("outbox 领取状态已变化")
	}
	return nil
}
