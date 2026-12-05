package repository

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"video-feed/database"

	"github.com/redis/go-redis/v9"
)

const (
	hotWindowPrefix = "hot:video:1m:"
	hotMergePrefix  = "hot:video:merge:1m:"
	viewKeyPrefix   = "video:views:"
)

func viewKey(id uint) string {
	return fmt.Sprintf("%s%d", viewKeyPrefix, id)
}

// IncrHotWindow 播放 +1 记到"当前分钟"的窗口 ZSet，2 小时后自动过期。
// 用 UTC 分钟，避免服务器时区变化导致窗口 key 错位。
func IncrHotWindow(ctx context.Context, videoID uint) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	minute := time.Now().UTC().Format("200601021504")
	key := hotWindowPrefix + minute
	pipe := database.RDB.TxPipeline()
	pipe.ZIncrBy(ctx, key, 1, strconv.FormatUint(uint64(videoID), 10))
	pipe.Expire(ctx, key, 2*time.Hour)
	_, err := pipe.Exec(ctx)
	return NoteRedisError(err)
}

// HotVideoIDs 合并最近 60 个分钟窗口，返回热度倒序的视频 id。
// 结果写入带 TTL 的快照 key，翻页期间榜单稳定。
func HotVideoIDs(ctx context.Context, n int) ([]uint, error) {
	if !RedisReady() {
		return nil, ErrCacheDisabled
	}

	now := time.Now().UTC()
	keys := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		keys = append(keys, hotWindowPrefix+now.Add(-time.Duration(i)*time.Minute).Format("200601021504"))
	}
	dest := hotMergePrefix + now.Format("200601021504")

	pipe := database.RDB.TxPipeline()
	pipe.ZUnionStore(ctx, dest, &redis.ZStore{Keys: keys, Aggregate: "SUM"})
	pipe.Expire(ctx, dest, 90*time.Second)
	cmd := pipe.ZRevRange(ctx, dest, 0, int64(n-1))
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, NoteRedisError(err)
	}

	members, err := cmd.Result()
	if err != nil {
		return nil, NoteRedisError(err)
	}
	ids := make([]uint, 0, len(members))
	for _, m := range members {
		id, err := strconv.ParseUint(m, 10, 64)
		if err != nil || id == 0 {
			continue
		}
		ids = append(ids, uint(id))
	}
	return ids, nil
}

// IncrViewCounter 实时播放量 +1，返回新值。
func IncrViewCounter(ctx context.Context, videoID uint) (int64, error) {
	if !RedisReady() {
		return 0, ErrCacheDisabled
	}
	v, err := database.RDB.Incr(ctx, viewKey(videoID)).Result()
	return v, NoteRedisError(err)
}

// GetViewCounter 读实时播放量。
func GetViewCounter(ctx context.Context, videoID uint) (int64, bool, error) {
	if !RedisReady() {
		return 0, false, ErrCacheDisabled
	}
	v, err := database.RDB.Get(ctx, viewKey(videoID)).Int64()
	if err == redis.Nil {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, NoteRedisError(err)
	}
	return v, true, nil
}

// SeedViewCounter 首次访问时用 MySQL 值初始化实时计数器（不覆盖已有值）。
func SeedViewCounter(ctx context.Context, videoID uint, views int64) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	return NoteRedisError(database.RDB.SetNX(ctx, viewKey(videoID), views, 0).Err())
}
