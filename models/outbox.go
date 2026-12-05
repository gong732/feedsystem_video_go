package models

import "time"

// OutboxEvent 在发布视频的事务内保存。第一版只有视频发布这一种事件。
type OutboxEvent struct {
	ID          uint `gorm:"primaryKey"`
	VideoID     uint `gorm:"not null;uniqueIndex"`
	CreatedAt   time.Time
	PublishedAt *time.Time `gorm:"index:idx_outbox_ready,priority:1"`
	AvailableAt time.Time  `gorm:"not null;index:idx_outbox_ready,priority:2"`
	Attempts    uint64     `gorm:"not null;default:0"`
}
