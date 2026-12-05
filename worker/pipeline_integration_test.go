package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"video-feed/config"
	"video-feed/database"
	"video-feed/models"
	"video-feed/repository"
	"video-feed/service"

	"github.com/segmentio/kafka-go"
	"gorm.io/gorm"
)

// 只在一次性 MySQL 和 Redis 上运行。本测试会提交视频，并使用发现页缓存键。
func TestPublishedVideoPipeline(t *testing.T) {
	if os.Getenv("VIDEO_TEST_OUTBOX") != "1" {
		t.Skip("需要一次性 MySQL、Redis 和 Kafka，见 README")
	}
	cfg := config.Load()
	if cfg.MySQL.DBName != "video_feed_outbox_test" {
		t.Fatal("请使用专用数据库 video_feed_outbox_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	if err := database.InitMySQL(&cfg.MySQL); err != nil {
		t.Fatal(err)
	}
	defer database.CloseMySQL()
	if err := database.InitRedis(&cfg.Redis); err != nil {
		t.Fatal(err)
	}
	defer database.CloseRedis()
	if n, err := database.RDB.DBSize(ctx).Result(); err != nil || n != 0 {
		t.Fatalf("测试需要空 Redis，当前键数 %d，错误 %v", n, err)
	}
	if err := database.DB.Create(&models.Follow{UserID: 28, FollowUserID: 42}).Error; err != nil {
		t.Fatal(err)
	}

	assertPublishRollback(t, ctx)
	video, err := service.Videos.Create(ctx, 42, service.CreateVideoInput{Title: "outbox integration", VideoURL: "/static/videos/demo.mp4"})
	if err != nil {
		t.Fatal(err)
	}

	topic := fmt.Sprintf("video-published-test-%d", time.Now().UnixNano())
	addr := kafka.TCP(cfg.Kafka.Brokers...)
	client := &kafka.Client{Addr: addr, Timeout: 8 * time.Second}
	created, err := client.CreateTopics(ctx, &kafka.CreateTopicsRequest{Topics: []kafka.TopicConfig{
		{Topic: topic, NumPartitions: 1, ReplicationFactor: 1},
		{Topic: topic + ".dlq", NumPartitions: 1, ReplicationFactor: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for name, err := range created.Errors {
		if err != nil {
			t.Fatalf("创建 Topic %s: %v", name, err)
		}
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if _, err := client.DeleteTopics(ctx, &kafka.DeleteTopicsRequest{Topics: []string{topic, topic + ".dlq"}}); err != nil {
			t.Logf("删除临时 Topic %s: %v", topic, err)
		}
	}()
	writer := &kafka.Writer{Addr: addr, RequiredAcks: kafka.RequireAll, BatchSize: 1, WriteTimeout: 4 * time.Second}
	defer writer.Close()
	reader := &observedReader{
		Reader: kafka.NewReader(kafka.ReaderConfig{
			Brokers: cfg.Kafka.Brokers, Topic: topic, GroupID: topic, StartOffset: kafka.FirstOffset,
		}),
		commits: make(chan kafka.Message, 4),
	}
	defer reader.Close()

	// 让 Redis 拒绝 ZADD，确认出错期间不提交 Kafka 位点。
	if err := database.RDB.Set(ctx, "all_videos", "wrong-type for test", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	jobsCtx, stop := context.WithCancel(ctx)
	var jobs sync.WaitGroup
	jobs.Go(func() { RelayOutbox(jobsCtx, &failFirstWriter{next: writer}, topic) })
	jobs.Go(func() { ConsumeFeed(jobsCtx, reader, writer, topic+".dlq") })
	defer func() { stop(); jobs.Wait() }()

	for {
		var event models.OutboxEvent
		if err := database.DB.Where("video_id = ?", video.ID).Take(&event).Error; err != nil {
			t.Fatal(err)
		}
		if event.PublishedAt != nil {
			if event.Attempts < 2 {
				t.Fatal("预期 Kafka 写入失败后至少重试一次")
			}
			break
		}
		wait(ctx, 100*time.Millisecond)
		if ctx.Err() != nil {
			t.Fatal("Outbox 未完成投递", ctx.Err())
		}
	}
	for repository.RedisReady() {
		wait(ctx, 100*time.Millisecond)
		if ctx.Err() != nil {
			t.Fatal("未观察到消费时的 Redis 写入失败", ctx.Err())
		}
	}
	select {
	case <-reader.commits:
		t.Fatal("Redis 写入失败时不应提交消息")
	default:
	}

	if err := database.RDB.Del(ctx, "all_videos").Err(); err != nil {
		t.Fatal(err)
	}
	first := waitForCommit(t, ctx, reader)

	// 重新投递同一个事件，发现页与粉丝热区都应只有一个成员。
	if err := writer.WriteMessages(ctx, kafka.Message{Topic: topic, Key: first.Key, Value: first.Value}); err != nil {
		t.Fatal(err)
	}
	waitForCommit(t, ctx, reader)
	for _, key := range []string{"all_videos", "feed:hot:v2:28"} {
		got, err := database.RDB.ZRangeWithScores(ctx, key, 0, -1).Result()
		if err != nil || len(got) != 1 || got[0].Member != fmt.Sprintf("%020d", video.ID) || got[0].Score != float64(video.CreatedTs) {
			t.Fatalf("%s: got %v, err %v", key, got, err)
		}
	}

	const invalid = "invalid json"
	if err := writer.WriteMessages(ctx, kafka.Message{Topic: topic, Value: []byte(invalid)}); err != nil {
		t.Fatal(err)
	}
	waitForCommit(t, ctx, reader)
	dlq := kafka.NewReader(kafka.ReaderConfig{Brokers: cfg.Kafka.Brokers, Topic: topic + ".dlq", Partition: 0})
	defer dlq.Close()
	bad, err := dlq.FetchMessage(ctx)
	if err != nil || string(bad.Value) != invalid {
		t.Fatalf("死信内容 %q，错误 %v", bad.Value, err)
	}
}

func assertPublishRollback(t *testing.T, ctx context.Context) {
	t.Helper()
	const callback = "test:outbox_write_failure"
	create := database.DB.Callback().Create()
	if err := create.Before("gorm:create").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "outbox_events" {
			_ = tx.AddError(errors.New("test outbox insert failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer create.Remove(callback)
	const title = "must roll back"
	if _, err := service.Videos.Create(ctx, 42, service.CreateVideoInput{Title: title, VideoURL: "/demo.mp4"}); err == nil {
		t.Fatal("Outbox 写入报错时应拒绝发布")
	}
	var rows int64
	if err := database.DB.Model(&models.Video{}).Where("title = ?", title).Count(&rows).Error; err != nil || rows != 0 {
		t.Fatalf("视频应随 Outbox 写入失败回滚，rows=%d err=%v", rows, err)
	}
}

type failFirstWriter struct {
	next   messageWriter
	failed bool
}

func (w *failFirstWriter) WriteMessages(ctx context.Context, msgs ...kafka.Message) error {
	if !w.failed {
		w.failed = true
		return errors.New("test Kafka outage")
	}
	return w.next.WriteMessages(ctx, msgs...)
}

type observedReader struct {
	*kafka.Reader
	commits chan kafka.Message
}

func (r *observedReader) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	if err := r.Reader.CommitMessages(ctx, msgs...); err != nil {
		return err
	}
	for _, msg := range msgs {
		select {
		case r.commits <- msg:
		case <-ctx.Done():
		}
	}
	return nil
}

func waitForCommit(t *testing.T, ctx context.Context, reader *observedReader) kafka.Message {
	t.Helper()
	select {
	case msg := <-reader.commits:
		return msg
	case <-ctx.Done():
		t.Fatal("等待更新 Redis 和提交 Kafka 位点超时", ctx.Err())
		return kafka.Message{}
	}
}
