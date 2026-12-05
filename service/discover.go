package service

import (
	"context"
	"log"
	"time"

	"video-feed/apierror"
	"video-feed/models"
	"video-feed/repository"
)

// Discover 优先读取 Redis 时间线，首页读取报错时尝试重建，无法使用索引时查 MySQL。
func (s *VideoService) Discover(ctx context.Context, uid uint, cursor string, limit int) (*Page[models.Video], error) {
	cursorTs, cursorID := parseCursor(cursor)
	if limit <= 0 || limit > 50 {
		limit = 12
	}

	members, err := repository.DiscoverPage(ctx, cursorTs, cursorID, limit)
	if err != nil && cursorTs == 0 {
		// 时间线丢了就重建一次；singleflight 保证并发只重建一次。
		_, _, _ = discoverSF.Do("discover-rebuild", func() (interface{}, error) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if e := repository.RebuildDiscover(rctx); e != nil {
				log.Printf("[discover] 重建时间线失败: %v", e)
			}
			return nil, nil
		})
		members, err = repository.DiscoverPage(ctx, cursorTs, cursorID, limit)
	}

	if err == nil && len(members) > 0 {
		ids := make([]uint, 0, len(members))
		for _, it := range members {
			ids = append(ids, it.VideoID)
		}
		videos, qerr := repository.GetVideosByIDs(ctx, ids)
		if qerr != nil {
			return nil, apierror.Internal(qerr)
		}
		ordered := orderByTimeline(videos, members)
		if len(ordered) > 0 {
			fillVideoAuthors(ctx, ordered)
			fillLikedStatus(ctx, uid, ordered)

			page := newPage(ordered)
			if len(members) >= limit {
				last := members[len(members)-1]
				page.NextCursor = formatCursor(last.Ts, last.VideoID)
			}
			return page, nil
		}
	}

	// 冷数据 / Redis 不可用：MySQL keyset 回源。
	videos, err := repository.ListDiscoverDB(ctx, cursorTs, cursorID, limit)
	if err != nil {
		return nil, apierror.Internal(err)
	}
	fillVideoAuthors(ctx, videos)
	fillLikedStatus(ctx, uid, videos)

	page := newPage(videos)
	if len(videos) == limit {
		last := videos[len(videos)-1]
		page.NextCursor = formatCursor(last.CreatedTs, last.ID)
	}
	return page, nil
}
