package service

import (
	"context"
	"strings"

	"video-feed/apierror"
	"video-feed/models"
	"video-feed/repository"

	"gorm.io/gorm"
)

// VideoService 视频发布、发现页、详情、热榜。
type VideoService struct{}

// CreateVideoInput 发布视频的入参（handler 绑定后传入）。
type CreateVideoInput struct {
	Title       string
	Description string
	VideoURL    string
	CoverURL    string
	Duration    int
}

// Create 在一个 MySQL 事务中保存视频和待投递事件。
func (s *VideoService) Create(ctx context.Context, uid uint, in CreateVideoInput) (*models.Video, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, apierror.BadRequest("标题不能为空")
	}
	if len([]rune(title)) > 128 {
		return nil, apierror.BadRequest("标题最长 128 个字符")
	}
	if strings.TrimSpace(in.VideoURL) == "" {
		return nil, apierror.BadRequest("视频地址不能为空")
	}
	if in.Duration < 0 {
		return nil, apierror.BadRequest("时长不合法")
	}

	v := models.Video{
		UserID:      uid,
		Title:       title,
		Description: strings.TrimSpace(in.Description),
		VideoURL:    strings.TrimSpace(in.VideoURL),
		CoverURL:    strings.TrimSpace(in.CoverURL),
		Duration:    in.Duration,
		Status:      1,
	}
	if err := repository.Tx(ctx, func(tx *gorm.DB) error {
		if err := repository.CreateVideoTx(tx, &v); err != nil {
			return err
		}
		return repository.CreateVideoPublishedEvent(tx, v.ID)
	}); err != nil {
		return nil, apierror.Internal(err)
	}
	return &v, nil
}
