package service

import (
	"context"
	"log"
	"time"

	"github.com/WangXingFan/chatimage/internal/config"
)

type Scheduler struct {
	accounts *AccountService
	images   *ImageService
	uploads  *UploadService
	tasks    *TaskService
	logs     *LogService
	config   *config.Config
}

func NewScheduler(accounts *AccountService, images *ImageService, uploads *UploadService, tasks *TaskService, logs *LogService, config *config.Config) *Scheduler {
	return &Scheduler{accounts: accounts, images: images, uploads: uploads, tasks: tasks, logs: logs, config: config}
}
func (s *Scheduler) Run(ctx context.Context) { go s.refreshAccounts(ctx); go s.cleanupImages(ctx) }
func (s *Scheduler) refreshAccounts(ctx context.Context) {
	minutes, changed := s.config.RefreshSchedule()
	if minutes > 0 {
		s.accounts.RefreshScheduled(ctx)
	}
	for {
		var tick <-chan time.Time
		if minutes > 0 {
			tick = time.After(time.Duration(minutes) * time.Minute)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
			minutes, _ = s.config.RefreshSchedule()
		case <-tick:
			s.accounts.RefreshScheduled(ctx)
		}
	}
}
func (s *Scheduler) cleanupImages(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()
	for {
		if err := s.images.CleanupExpired(ctx); err != nil {
			log.Printf("清理过期图片失败: %v", err)
		}
		if s.uploads != nil {
			s.uploads.CleanupExpired(ctx)
		}
		s.images.Cleanup(ctx, int64(s.config.Image.MinFreeMB), false)
		s.tasks.CleanupExpired(ctx)
		if days := s.config.RetentionDays(); days > 0 {
			s.logs.CleanupExpired(ctx, time.Now().AddDate(0, 0, -days))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
