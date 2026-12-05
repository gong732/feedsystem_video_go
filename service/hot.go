package service

import (
	"context"

	"video-feed/apierror"
	"video-feed/models"
	"video-feed/repository"
)

// Hot 热榜：最近 60 个分钟窗口合并；为空或 Redis 故障时按 MySQL 总播放量兜底。
func (s *VideoService) Hot(ctx context.Context, uid uint, n int) ([]models.Video, error) {
	if n <= 0 || n > 50 {
		n = 10
	}

	ids, err := repository.HotVideoIDs(ctx, n)
	if err != nil || len(ids) == 0 {
		return s.hotFromDB(ctx, uid, n)
	}

	videos, err := repository.GetVideosByIDs(ctx, ids)
	if err != nil {
		return nil, apierror.Internal(err)
	}
	ordered := make([]models.Video, 0, len(ids))
	m := make(map[uint]models.Video, len(videos))
	for _, v := range videos {
		m[v.ID] = v
	}
	for _, id := range ids {
		if v, ok := m[id]; ok {
			ordered = append(ordered, v)
		}
	}
	if len(ordered) < n {
		// 分钟窗口只有最近 1 小时，重启后通常很稀疏：用 MySQL 总播放量补足榜单，
		// 保证首屏不是"只有 1 条"。
		dbVideos, derr := repository.ListHotDB(ctx, n)
		if derr == nil {
			seen := make(map[uint]bool, len(ordered))
			for _, v := range ordered {
				seen[v.ID] = true
			}
			for _, v := range dbVideos {
				if seen[v.ID] {
					continue
				}
				ordered = append(ordered, v)
				if len(ordered) >= n {
					break
				}
			}
		}
	}
	if len(ordered) == 0 {
		return s.hotFromDB(ctx, uid, n)
	}
	fillVideoAuthors(ctx, ordered)
	fillLikedStatus(ctx, uid, ordered)
	return ordered, nil
}

func (s *VideoService) hotFromDB(ctx context.Context, uid uint, n int) ([]models.Video, error) {
	videos, err := repository.ListHotDB(ctx, n)
	if err != nil {
		return nil, apierror.Internal(err)
	}
	fillVideoAuthors(ctx, videos)
	fillLikedStatus(ctx, uid, videos)
	return videos, nil
}
