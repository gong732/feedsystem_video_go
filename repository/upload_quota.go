package repository

import (
	"context"
	"fmt"
	"time"

	"video-feed/database"

	"github.com/redis/go-redis/v9"
)

const uploadQuotaPrefix = "upload:quota:"

// UploadQuotaUsed 当天已上传字节数。
func UploadQuotaUsed(ctx context.Context, uid uint, day string) (int64, error) {
	if !RedisReady() {
		return 0, ErrCacheDisabled
	}
	v, err := database.RDB.Get(ctx, uploadQuotaKey(uid, day)).Int64()
	if err == redis.Nil {
		return 0, nil
	}
	return v, NoteRedisError(err)
}

// AddUploadQuota 上传成功后累加当天用量。
func AddUploadQuota(ctx context.Context, uid uint, day string, add int64) error {
	if !RedisReady() {
		return ErrCacheDisabled
	}
	key := uploadQuotaKey(uid, day)
	pipe := database.RDB.TxPipeline()
	pipe.IncrBy(ctx, key, add)
	pipe.Expire(ctx, key, 48*time.Hour)
	_, err := pipe.Exec(ctx)
	return NoteRedisError(err)
}

func uploadQuotaKey(uid uint, day string) string {
	return fmt.Sprintf("%s%d:%s", uploadQuotaPrefix, uid, day)
}
