package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"video-feed/repository"

	"github.com/segmentio/kafka-go"
	"gorm.io/gorm"
)

type messageReader interface {
	FetchMessage(context.Context) (kafka.Message, error)
	CommitMessages(context.Context, ...kafka.Message) error
}

// ConsumeFeed 顺序处理消息，完成 Redis 写入或保存坏消息后再提交位点。
func ConsumeFeed(ctx context.Context, reader messageReader, writer messageWriter, deadLetterTopic string) {
	for ctx.Err() == nil {
		msg, err := reader.FetchMessage(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("[feed-worker] 拉取失败: %v", err)
				wait(ctx, 2*time.Second)
			}
			continue
		}

		if !retryMessage(ctx, msg, "处理", func() error {
			return handleFeedMessage(ctx, msg, writer, deadLetterTopic)
		}) {
			return
		}
		if !retryMessage(ctx, msg, "提交位点", func() error {
			commitCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			return reader.CommitMessages(commitCtx, msg)
		}) {
			return
		}
	}
}

func retryMessage(ctx context.Context, msg kafka.Message, action string, run func() error) bool {
	for delay := time.Second; ctx.Err() == nil; delay = min(delay*2, 30*time.Second) {
		if err := run(); err == nil {
			return true
		} else if ctx.Err() == nil {
			log.Printf("[feed-worker] %s失败 partition=%d offset=%d: %v", action, msg.Partition, msg.Offset, err)
			wait(ctx, delay)
		}
	}
	return false
}

func handleFeedMessage(ctx context.Context, msg kafka.Message, writer messageWriter, deadLetterTopic string) error {
	var event videoPublished
	if err := json.Unmarshal(msg.Value, &event); err != nil || event.VideoID == 0 || event.EventID == 0 {
		sendCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		if err := writer.WriteMessages(sendCtx, kafka.Message{
			Topic: deadLetterTopic,
			Key:   msg.Key,
			Value: msg.Value,
			Headers: []kafka.Header{
				{Key: "source_topic", Value: []byte(msg.Topic)},
				{Key: "source_partition", Value: []byte(strconv.Itoa(msg.Partition))},
				{Key: "source_offset", Value: []byte(strconv.FormatInt(msg.Offset, 10))},
			},
		}); err != nil {
			return fmt.Errorf("写死信: %w", err)
		}
		log.Printf("[feed-worker] 无效发布事件已写入 %s partition=%d offset=%d", deadLetterTopic, msg.Partition, msg.Offset)
		return nil
	}
	return distributeVideo(ctx, event.VideoID)
}

func distributeVideo(ctx context.Context, id uint) error {
	if !repository.RedisReady() {
		return repository.ErrCacheDisabled
	}

	video, err := repository.GetVideo(ctx, id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil // 已删除或下架的视频无需分发。
	}
	if err != nil {
		return fmt.Errorf("查视频 %d: %w", id, err)
	}
	if err := repository.PushDiscover(ctx, id, video.CreatedTs); err != nil {
		return fmt.Errorf("更新发现页 video=%d: %w", id, err)
	}

	const batchSize = 200
	var cursor uint
	for {
		follows, err := repository.ListFollowerPage(ctx, video.UserID, cursor, batchSize)
		if err != nil {
			return fmt.Errorf("查粉丝 video=%d: %w", id, err)
		}
		// 分页方法多查一条以判断下一页，这里只写入本批。
		hasMore := len(follows) > batchSize
		if hasMore {
			follows = follows[:batchSize]
		}
		followers := make([]uint, 0, len(follows))
		for _, follow := range follows {
			followers = append(followers, follow.UserID)
		}
		if len(followers) > 0 {
			if err := repository.PushFeedHotBatch(ctx, followers, id, video.CreatedTs); err != nil {
				return fmt.Errorf("更新关注流 video=%d: %w", id, err)
			}
		}
		if !hasMore {
			return nil
		}
		cursor = follows[len(follows)-1].ID
	}
}
