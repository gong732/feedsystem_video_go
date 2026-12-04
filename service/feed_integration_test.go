package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"video-feed/config"
	"video-feed/database"
	"video-feed/models"
	"video-feed/repository"
)

func TestFeedRefreshWithMySQLAndRedis(t *testing.T) {
	cfg := config.Load()
	if err := database.InitMySQL(&cfg.MySQL); err != nil {
		t.Skipf("需要 MySQL: %v", err)
	}
	defer database.CloseMySQL()
	if err := database.InitRedis(&cfg.Redis); err != nil {
		t.Skipf("需要 Redis: %v", err)
	}
	defer database.CloseRedis()

	original := database.DB
	tx := original.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	database.DB = tx
	defer func() {
		tx.Rollback()
		database.DB = original
	}()

	ctx := context.Background()
	suffix := time.Now().UnixNano()
	viewer := models.User{Username: fmt.Sprintf("tv%d", suffix), Password: "test"}
	author := models.User{Username: fmt.Sprintf("ta%d", suffix), Password: "test"}
	if err := tx.Create(&viewer).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&author).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.Create(&models.Follow{UserID: viewer.ID, FollowUserID: author.ID}).Error; err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UnixMilli()
	var ids []uint
	for i := 0; i < 26; i++ {
		video := models.Video{UserID: author.ID, Title: "feed test", VideoURL: "http://example.com/v.mp4", Status: 1, CreatedTs: ts}
		if err := tx.Create(&video).Error; err != nil {
			t.Fatal(err)
		}
		ids = append(ids, video.ID)
	}

	// Redis 热区只放入最后一条，拉新仍应从 MySQL 取全。
	key := fmt.Sprintf("feed:hot:v2:%d", viewer.ID)
	exists, err := database.RDB.Exists(ctx, key).Result()
	if err != nil {
		t.Fatal(err)
	}
	if exists != 0 {
		t.Fatalf("测试用户的 Redis key 已存在，拒绝覆盖: %s", key)
	}
	defer database.RDB.Del(ctx, key)
	if err := repository.BackfillFeedHot(ctx, viewer.ID, []repository.TimelineItem{{VideoID: ids[25], Ts: ts}}); err != nil {
		t.Fatal(err)
	}
	since := formatCursor(ts, ids[0])
	cursor := ""
	var got []uint
	for {
		page, err := Feeds.Get(ctx, viewer.ID, since, cursor, 10)
		if err != nil {
			t.Fatal(err)
		}
		for i := len(page.List) - 1; i >= 0; i-- {
			got = append(got, page.List[i].ID)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == cursor {
			t.Fatal("拉新游标未前进")
		}
		cursor = page.NextCursor
	}
	if !slices.Equal(got, ids[1:]) {
		t.Fatalf("拉新结果 %v，期望 %v", got, ids[1:])
	}
}
