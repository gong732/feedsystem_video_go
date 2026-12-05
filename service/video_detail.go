package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand"
	"time"

	"video-feed/apierror"
	"video-feed/models"
	"video-feed/repository"

	"gorm.io/gorm"
)

// Detail 视频详情：缓存 -> singleflight 查库 -> 空值缓存；播放量走 Redis 实时值 + MySQL 持久化。
func (s *VideoService) Detail(ctx context.Context, uid, id uint) (*models.Video, error) {
	infoKey := repository.VideoInfoKey(id)
	nullKey := repository.VideoNullKey(id)

	if raw, ok := repository.CacheGet(ctx, infoKey); ok {
		var v models.Video
		if json.Unmarshal([]byte(raw), &v) == nil {
			v.Views = s.bumpViews(ctx, id)
			v.Liked, _ = repository.HasLike(ctx, uid, id)
			return &v, nil
		}
	}
	if _, ok := repository.CacheGet(ctx, nullKey); ok {
		return nil, apierror.NotFound("视频不存在")
	}

	shared, err, _ := videoSF.Do(infoKey, func() (interface{}, error) {
		v, err := repository.GetVideo(ctx, id)
		if err != nil {
			return nil, err
		}
		author, err := repository.FindUserByID(ctx, v.UserID)
		if err != nil {
			return nil, err
		}
		v.Author = *author
		v.Views = 0 // 实时播放量单独读，缓存里不存

		if data, mErr := json.Marshal(v); mErr == nil {
			ttl := 300*time.Second + time.Duration(rand.Intn(60))*time.Second
			_ = repository.CacheSet(ctx, infoKey, data, ttl)
		}
		return v, nil
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = repository.CacheSet(ctx, nullKey, []byte("1"), 60*time.Second)
			return nil, apierror.NotFound("视频不存在")
		}
		return nil, apierror.Internal(err)
	}

	v, ok := shared.(*models.Video)
	if !ok {
		return nil, apierror.Internal(errors.New("视频详情类型断言失败"))
	}
	out := *v
	out.Views = s.bumpViews(ctx, id)
	out.Liked, _ = repository.HasLike(ctx, uid, id)
	return &out, nil
}

// bumpViews 播放一次：MySQL +1 持久化，Redis 计数器 +1 供实时展示，分钟窗口 +1 供热榜。
func (s *VideoService) bumpViews(ctx context.Context, id uint) int64 {
	mysqlViews, err := repository.IncrementViewsMySQL(ctx, id)
	if err != nil {
		log.Printf("[views] MySQL 播放量更新失败 video=%d: %v", id, err)
		return 0
	}

	// 首次访问用 MySQL 值初始化计数器（写 mysqlViews-1，再 INCR 得到 mysqlViews）。
	if _, ok, err := repository.GetViewCounter(ctx, id); err != nil || !ok {
		_ = repository.SeedViewCounter(ctx, id, mysqlViews-1)
	}
	if v, err := repository.IncrViewCounter(ctx, id); err == nil {
		mysqlViews = v
	}
	_ = repository.IncrHotWindow(ctx, id)
	return mysqlViews
}
