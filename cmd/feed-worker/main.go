package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"video-feed/config"
	"video-feed/database"
	"video-feed/worker"

	"github.com/segmentio/kafka-go"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, config.Load()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, cfg *config.Config) error {
	if len(cfg.Kafka.Brokers) == 0 {
		return fmt.Errorf("VIDEO_KAFKA_BROKERS 至少需要一个 Kafka 地址")
	}
	if err := database.OpenMySQL(&cfg.MySQL); err != nil {
		return err
	}
	defer database.CloseMySQL()

	writer := &kafka.Writer{
		Addr:         kafka.TCP(cfg.Kafka.Brokers...),
		Balancer:     &kafka.Hash{},
		RequiredAcks: kafka.RequireAll,
		BatchSize:    1,
		MaxAttempts:  1, // 失败由 Outbox 或消费循环控制重试。
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	}
	defer writer.Close()

	reader := kafka.NewReader(kafka.ReaderConfig{
		Brokers:        cfg.Kafka.Brokers,
		Topic:          cfg.Kafka.Topic,
		GroupID:        cfg.Kafka.Group,
		StartOffset:    kafka.FirstOffset,
		CommitInterval: 0, // 同步提交，错误交由消费循环处理。
	})
	defer reader.Close()

	var jobs sync.WaitGroup
	jobs.Go(func() { worker.RelayOutbox(ctx, writer, cfg.Kafka.Topic) })
	jobs.Go(func() {
		if connectRedis(ctx, &cfg.Redis) {
			defer database.CloseRedis()
			worker.ConsumeFeed(ctx, reader, writer, cfg.Kafka.Topic+".dlq")
		}
	})
	log.Printf("[feed-worker] 已启动 topic=%s group=%s", cfg.Kafka.Topic, cfg.Kafka.Group)
	jobs.Wait()
	return nil
}

func connectRedis(ctx context.Context, cfg *config.RedisConfig) bool {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := database.InitRedis(cfg); err == nil {
			return true
		} else {
			log.Printf("[feed-worker] Redis 尚不可用: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return false
}
