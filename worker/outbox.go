package worker

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"time"

	"video-feed/repository"

	"github.com/segmentio/kafka-go"
)

type videoPublished struct {
	EventID uint `json:"event_id"`
	VideoID uint `json:"video_id"`
}

type messageWriter interface {
	WriteMessages(context.Context, ...kafka.Message) error
}

// RelayOutbox 投递 MySQL 中已提交的发布事件，Kafka 确认后才标记已投递。
func RelayOutbox(ctx context.Context, writer messageWriter, topic string) {
	const lease = 30 * time.Second
	for ctx.Err() == nil {
		dbCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		event, err := repository.ClaimOutbox(dbCtx, lease)
		cancel()
		if err != nil || event == nil {
			if err != nil && ctx.Err() == nil {
				log.Printf("[outbox] 领取失败: %v", err)
			}
			wait(ctx, time.Second)
			continue
		}

		payload, err := json.Marshal(videoPublished{EventID: event.ID, VideoID: event.VideoID})
		if err == nil {
			sendCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			err = writer.WriteMessages(sendCtx, kafka.Message{
				Topic: topic,
				Key:   []byte(strconv.FormatUint(uint64(event.VideoID), 10)),
				Value: payload,
			})
			cancel()
		}
		if ctx.Err() != nil {
			return // 下次启动后可重新领取未完成的事件。
		}
		var retryAfter time.Duration
		if err != nil {
			retryAfter = time.Second << min(event.Attempts-1, 6)
			log.Printf("[outbox] event=%d attempt=%d 投递失败，%s 后重试: %v", event.ID, event.Attempts, retryAfter, err)
		}
		dbCtx, cancel = context.WithTimeout(ctx, 5*time.Second)
		err = repository.FinishOutbox(dbCtx, *event, retryAfter)
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("[outbox] event=%d 更新投递状态失败: %v", event.ID, err)
		}
	}
}

func wait(ctx context.Context, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
