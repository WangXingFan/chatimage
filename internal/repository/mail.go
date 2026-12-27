package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type MailProvider struct {
	ID      string            `json:"id" gorm:"type:varchar(32);primaryKey"`
	Name    string            `json:"name" gorm:"size:255;not null"`
	Type    string            `json:"type" gorm:"size:40;not null"`
	Enabled bool              `json:"enabled"`
	Config  map[string]string `json:"-" gorm:"type:text;serializer:json"`
}

type Mailbox struct {
	ID          string            `json:"id" gorm:"type:varchar(32);primaryKey"`
	ProviderID  string            `json:"provider_id" gorm:"size:32;uniqueIndex:mailbox_address"`
	Address     string            `json:"address" gorm:"size:254;uniqueIndex:mailbox_address"`
	Credentials map[string]string `json:"-" gorm:"type:text;serializer:json"`
	CreatedAt   time.Time         `json:"created_at"`
	LastError   string            `json:"last_error" gorm:"type:text"`
}

func (r *Repository) MailProviders(ctx context.Context) ([]MailProvider, error) {
	items := []MailProvider{}
	err := r.db.WithContext(ctx).Order("name, id").Find(&items).Error
	return items, err
}

func (r *Repository) MailProvider(ctx context.Context, id string) (MailProvider, error) {
	var item MailProvider
	err := r.db.WithContext(ctx).First(&item, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrNotFound
	}
	return item, err
}

func (r *Repository) SaveMailProvider(ctx context.Context, item MailProvider) error {
	return r.db.WithContext(ctx).Save(&item).Error
}

func (r *Repository) DeleteMailProvider(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("provider_id = ?", id).Delete(&Mailbox{}).Error; err != nil {
			return err
		}
		return tx.Delete(&MailProvider{}, "id = ?", id).Error
	})
}

func (r *Repository) Mailboxes(ctx context.Context, providerID string) ([]Mailbox, error) {
	items := []Mailbox{}
	query := r.db.WithContext(ctx).Order("created_at DESC, id")
	if providerID != "" {
		query = query.Where("provider_id = ?", providerID)
	}
	err := query.Find(&items).Error
	return items, err
}

func (r *Repository) Mailbox(ctx context.Context, id string) (Mailbox, error) {
	var item Mailbox
	err := r.db.WithContext(ctx).First(&item, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrNotFound
	}
	return item, err
}

func (r *Repository) CreateMailbox(ctx context.Context, item Mailbox) error {
	return r.db.WithContext(ctx).Create(&item).Error
}

func (r *Repository) UpdateMailbox(ctx context.Context, item Mailbox) error {
	return r.db.WithContext(ctx).Model(&Mailbox{}).Where("id = ?", item.ID).
		Select("Credentials", "LastError").Updates(&item).Error
}

func (r *Repository) DeleteMailbox(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Delete(&Mailbox{}, "id = ?", id).Error
}

func (r *Repository) DeleteMailboxes(ctx context.Context, ids []string) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	result := r.db.WithContext(ctx).Where("id IN ?", ids).Delete(&Mailbox{})
	return result.RowsAffected, result.Error
}
