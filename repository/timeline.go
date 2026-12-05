package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"video-feed/database"

	"github.com/redis/go-redis/v9"
)

const (
	allVideosKey     = "all_videos"
	discoverLimit    = 10_000
	feedHotKeyPrefix = "feed:hot:v2:" // 旧热区使用变长 ID；新热区为空时由 MySQL 补齐。
	feedHotLimit     = 200
)

func feedHotKey(uid uint) string {
	return fmt.Sprintf("%s%d", feedHotKeyPrefix, uid)
}

// 同毫秒时 Redis 按 member 字节序排序；固定宽度使其与 MySQL 的数字 ID 顺序一致。
func timelineEntry(id uint, ts int64) redis.Z {
	return redis.Z{Score: float64(ts), Member: fmt.Sprintf("%020d", id)}
}

// DiscoverPage 发现页时间线。
func DiscoverPage(ctx context.Context, cursorTs int64, cursorID uint, limit int) ([]TimelineItem, error) {
	if !RedisReady() {
		return nil, ErrCacheDisabled
	}

	// 第一页：直接取最新 limit 条
	if cursorTs == 0 {
		zs, err := database.RDB.ZRevRangeWithScores(ctx, allVideosKey, 0,
			int64(limit-1)).Result()
		if err != nil {
			return nil, NoteRedisError(err)
		}
		return redisZToItems(zs), nil
	}

	items := make([]TimelineItem, 0, limit)

	// ① 同毫秒（score == cursorTs）且 id < cursorID 的条目，按 id 倒序排在前面
	same, err := database.RDB.ZRangeByScoreWithScores(ctx, allVideosKey,
		&redis.ZRangeBy{
			Min: strconv.FormatInt(cursorTs, 10),
			Max: strconv.FormatInt(cursorTs, 10),
		}).Result()
	if err != nil {
		return nil, NoteRedisError(err)
	}
	sameItems := redisZToItems(same)
	kept := make([]TimelineItem, 0, len(sameItems))
	for _, it := range sameItems {
		if it.VideoID < cursorID {
			kept = append(kept, it)
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		return kept[i].VideoID > kept[j].VideoID
	})
	if len(kept) >= limit {
		return kept[:limit], nil
	}
	items = append(items, kept...)

	// ② 严格更老（score < cursorTs）的条目，补足剩余
	if len(items) < limit {
		older, err := database.RDB.ZRevRangeByScoreWithScores(ctx,
			allVideosKey, &redis.ZRangeBy{
				Max:    "(" + strconv.FormatInt(cursorTs, 10),
				Min:    "-inf",
				Offset: 0,
				Count:  int64(limit - len(items)),
			}).Result()
		if err != nil {
			return nil, NoteRedisError(err)
		}
		items = append(items, redisZToItems(older)...)
	}

	return items, nil
}

// RebuildDiscover 用 MySQL 重新构建全站时间线。
// WATCH 防止查询 MySQL 后，覆盖 Worker 刚写入 Redis 的视频。
func RebuildDiscover(ctx context.Context) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	for attempt := 0; attempt < 3; attempt++ {
		var queryErr error
		err := database.RDB.Watch(ctx, func(tx *redis.Tx) error {
			videos, err := ListDiscoverDB(ctx, 0, 0, discoverLimit)
			if err != nil {
				queryErr = err
				return err
			}
			entries := make([]redis.Z, 0, len(videos))
			for _, v := range videos {
				entries = append(entries, timelineEntry(v.ID, v.CreatedTs))
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				pipe.Del(ctx, allVideosKey)
				if len(entries) > 0 {
					pipe.ZAdd(ctx, allVideosKey, entries...)
				}
				return nil
			})
			return err
		}, allVideosKey)
		if queryErr != nil {
			return queryErr
		}
		if !errors.Is(err, redis.TxFailedErr) {
			return NoteRedisError(err)
		}
	}
	return fmt.Errorf("重建发现页时 Redis 时间线持续变化: %w", redis.TxFailedErr)
}

// PushDiscover 发布视频时写入全站时间线，并裁剪到最新 10000 条。
func PushDiscover(ctx context.Context, videoID uint, ts int64) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	pipe := database.RDB.TxPipeline()
	pipe.ZAdd(ctx, allVideosKey, timelineEntry(videoID, ts))
	pipe.ZRemRangeByRank(ctx, allVideosKey, 0, -discoverLimit-1)
	_, err := pipe.Exec(ctx)
	return NoteRedisError(err)
}

// FeedHot 取某用户热时间线（时间倒序）。
func FeedHot(ctx context.Context, uid uint) ([]TimelineItem, error) {
	if !RedisReady() {
		return nil, ErrCacheDisabled
	}
	zs, err := database.RDB.ZRevRangeWithScores(ctx, feedHotKey(uid), 0, -1).Result()
	if err != nil {
		return nil, NoteRedisError(err)
	}
	return redisZToItems(zs), nil
}

// PushFeedHotBatch 发布 fanout：一次 pipeline 写所有粉丝，避免 N 次往返。
func PushFeedHotBatch(ctx context.Context, followerIDs []uint, videoID uint, ts int64) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	if len(followerIDs) == 0 {
		return nil
	}
	entry := timelineEntry(videoID, ts)
	pipe := database.RDB.Pipeline()
	for _, uid := range followerIDs {
		key := feedHotKey(uid)
		pipe.ZAdd(ctx, key, entry)
		pipe.ZRemRangeByRank(ctx, key, 0, -feedHotLimit-1)
	}
	_, err := pipe.Exec(ctx)
	return NoteRedisError(err)
}

// BackfillFeedHot 关注成功时把对方最近视频补写进新粉丝的热时间线。
func BackfillFeedHot(ctx context.Context, uid uint, items []TimelineItem) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	if len(items) == 0 {
		return nil
	}
	key := feedHotKey(uid)
	entries := make([]redis.Z, 0, len(items))
	for _, it := range items {
		entries = append(entries, timelineEntry(it.VideoID, it.Ts))
	}
	pipe := database.RDB.TxPipeline()
	pipe.ZAdd(ctx, key, entries...)
	pipe.ZRemRangeByRank(ctx, key, 0, -feedHotLimit-1)
	_, err := pipe.Exec(ctx)
	return NoteRedisError(err)
}
