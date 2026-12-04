package service

import (
	"context"
	"strconv"

	"video-feed/apierror"
	"video-feed/models"
	"video-feed/repository"
)

// FeedService 关注流：热时间线（Redis）+ 冷区（MySQL keyset）组合。
type FeedService struct{}

// Get 关注流。三种模式：
//
//	since            拉新：时间戳:ID，兼容旧版纯时间戳
//	cursor > 0       翻页：直接从 MySQL 取比 cursor 更老的（保证翻页不重复）
//	since = cursor=0 首页：Redis 热时间线优先，不足再补 MySQL 冷区
func (s *FeedService) Get(ctx context.Context, me uint, since, cursor string, limit int) (*Page[models.Video], error) {
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	need := limit + 1
	cursorTs, cursorID := parseCursor(cursor)
	sinceTs, sinceID := parseCursor(since)
	legacySince := false
	if since != "" && since != "0" && sinceTs == 0 {
		ts, err := strconv.ParseInt(since, 10, 64)
		if err != nil || ts <= 0 {
			return nil, apierror.BadRequest("拉新游标不合法")
		}
		sinceTs = ts
		legacySince = true
	}

	followIDs, err := repository.FollowIDs(ctx, me)
	if err != nil {
		return nil, apierror.Internal(err)
	}
	if len(followIDs) == 0 {
		return newPage([]models.Video{}), nil
	}

	var pool []models.Video
	followSet := make(map[uint]struct{}, len(followIDs))
	for _, id := range followIDs {
		followSet[id] = struct{}{}
	}

	switch {
	case sinceTs > 0:
		// 兼容旧版 since=时间戳 的严格大于语义。
		if legacySince {
			sinceID = ^uint(0)
		}
		if cursorTs > 0 {
			if cursorTs < sinceTs || (cursorTs == sinceTs && cursorID < sinceID) {
				return nil, apierror.BadRequest("拉新分页游标不合法")
			}
			sinceTs, sinceID = cursorTs, cursorID
		}
		videos, err := repository.ListNewDB(ctx, followIDs, sinceTs, sinceID, need)
		if err != nil {
			return nil, apierror.Internal(err)
		}
		page := newPage[models.Video](nil)
		if len(videos) > limit {
			videos = videos[:limit]
			last := videos[len(videos)-1]
			page.NextCursor = formatCursor(last.CreatedTs, last.ID)
		}
		sortByTs(videos)
		page.List = videos
		fillVideoAuthors(ctx, page.List)
		fillLikedStatus(ctx, me, page.List)
		return page, nil

	case cursorTs > 0:
		// 翻页：热区最多 200 条，翻页直接走 MySQL，避免"重复第一页"。
		dbVideos, err := repository.ListFeedColdDB(ctx, followIDs, cursorTs, cursorID, nil, need)
		if err != nil {
			return nil, apierror.Internal(err)
		}
		pool = dbVideos

	default:
		// 首页：热时间线 + 冷区补齐。
		var hotIDs []uint
		if hot, err := repository.FeedHot(ctx, me); err == nil && len(hot) > 0 {
			items := hot
			if len(items) > need {
				items = items[:need]
			}
			videos, err := s.loadByTimeline(ctx, items)
			if err != nil {
				return nil, apierror.Internal(err)
			}
			pool = videos
			for _, it := range items {
				hotIDs = append(hotIDs, it.VideoID)
			}
		}
		if len(pool) < need {
			var cTs int64
			var cID uint
			if len(pool) > 0 {
				cTs = pool[len(pool)-1].CreatedTs
				cID = pool[len(pool)-1].ID
			}
			dbVideos, err := repository.ListFeedColdDB(ctx, followIDs, cTs, cID, hotIDs, need-len(pool))
			if err != nil {
				return nil, apierror.Internal(err)
			}
			pool = mergeVideos(pool, dbVideos)
		}
	}

	// 热时间线可能残留"取关前的旧视频"，按当前关注集合过滤。
	if len(pool) > 0 {
		before := len(pool)
		kept := pool[:0]
		for _, v := range pool {
			if _, ok := followSet[v.UserID]; ok {
				kept = append(kept, v)
			}
		}
		pool = kept
		// 热区包含已取关作者时，从 MySQL 重取首页，避免过滤后误判到底。
		if cursorTs == 0 && sinceTs == 0 && len(pool) < before {
			videos, err := repository.ListFeedColdDB(ctx, followIDs, 0, 0, nil, need)
			if err != nil {
				return nil, apierror.Internal(err)
			}
			pool = videos
		}
	}

	sortByTs(pool)
	page := newPage[models.Video](nil)
	if len(pool) > limit {
		pool = pool[:limit]
		last := pool[len(pool)-1]
		page.NextCursor = formatCursor(last.CreatedTs, last.ID)
	}
	page.List = pool

	fillVideoAuthors(ctx, page.List)
	fillLikedStatus(ctx, me, page.List)
	return page, nil
}

func (s *FeedService) loadByTimeline(ctx context.Context, items []repository.TimelineItem) ([]models.Video, error) {
	ids := make([]uint, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.VideoID)
	}
	videos, err := repository.GetVideosByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	return orderByTimeline(videos, items), nil
}

func mergeVideos(a, b []models.Video) []models.Video {
	seen := make(map[uint]bool, len(a)+len(b))
	out := make([]models.Video, 0, len(a)+len(b))
	for _, v := range a {
		if !seen[v.ID] {
			seen[v.ID] = true
			out = append(out, v)
		}
	}
	for _, v := range b {
		if !seen[v.ID] {
			seen[v.ID] = true
			out = append(out, v)
		}
	}
	return out
}
