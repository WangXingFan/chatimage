package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/WangXingFan/chatimage/internal/mailbox"
	"github.com/WangXingFan/chatimage/internal/repository"
)

type MailService struct {
	repo      *repository.Repository
	proxy     *ProxyService
	outlookMu sync.Mutex
}

func NewMailService(repo *repository.Repository, proxy *ProxyService) *MailService {
	return &MailService{repo: repo, proxy: proxy}
}

func (s *MailService) Providers(ctx context.Context) ([]repository.MailProvider, error) {
	return s.repo.MailProviders(ctx)
}

func (s *MailService) SaveProvider(ctx context.Context, id, name, kind string, enabled bool, values map[string]string) (repository.MailProvider, error) {
	item := repository.MailProvider{ID: id, Name: strings.TrimSpace(name), Type: kind, Enabled: enabled, Config: map[string]string{}}
	var previous repository.MailProvider
	if id != "" {
		var err error
		previous, err = s.repo.MailProvider(ctx, id)
		if err != nil {
			return item, err
		}
		if previous.Type != kind {
			return item, errors.New("已有连接不能更改服务类型，请添加新连接")
		}
	} else {
		item.ID = id32()
	}
	definition, ok := mailbox.Type(kind)
	if !ok {
		return item, errors.New("不支持的邮箱服务类型")
	}
	if item.Name == "" {
		item.Name = definition.Name
	}
	for _, field := range definition.Fields {
		value := values[field.Key]
		if mailbox.IsSecret(field) && value == "" {
			value = previous.Config[field.Key]
		}
		item.Config[field.Key] = value
	}
	if err := mailbox.Validate(kind, item.Config); err != nil {
		return item, err
	}
	return item, s.repo.SaveMailProvider(ctx, item)
}

func (s *MailService) DeleteProvider(ctx context.Context, id string) error {
	return s.repo.DeleteMailProvider(ctx, id)
}

func (s *MailService) ListMailboxes(ctx context.Context, filter repository.MailboxFilter) (repository.MailboxPage, error) {
	return s.repo.ListMailboxes(ctx, filter)
}

func (s *MailService) client(provider repository.MailProvider) *mailbox.Client {
	client := *s.proxy.Client("", false, false)
	client.Timeout = 30 * time.Second
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
			return errors.New("邮箱服务返回了跨站或过多重定向")
		}
		return nil
	}
	return &mailbox.Client{Kind: provider.Type, Config: provider.Config, HTTP: &client}
}

func (s *MailService) CreateMailbox(ctx context.Context, providerID, username, address string) (repository.Mailbox, error) {
	provider, err := s.repo.MailProvider(ctx, providerID)
	if err != nil {
		return repository.Mailbox{}, err
	}
	if !provider.Enabled {
		return repository.Mailbox{}, errors.New("该邮箱服务已停用")
	}
	if provider.Type == "outlook_token" {
		s.outlookMu.Lock()
		defer s.outlookMu.Unlock()
		if address == "" {
			credentials, err := mailbox.OutlookCredentials(provider.Config["mailboxes"])
			if err != nil {
				return repository.Mailbox{}, err
			}
			current, err := s.repo.Mailboxes(ctx, providerID)
			if err != nil {
				return repository.Mailbox{}, err
			}
			used := map[string]bool{}
			for _, item := range current {
				used[strings.ToLower(item.Address)] = true
			}
			for _, credential := range credentials {
				if !used[strings.ToLower(credential["email"])] {
					address = credential["email"]
					break
				}
			}
			if address == "" {
				return repository.Mailbox{}, errors.New("此 Outlook 连接中的邮箱已全部接入")
			}
		}
	}
	inbox, err := s.client(provider).Create(ctx, strings.TrimSpace(username), strings.TrimSpace(address))
	if err != nil {
		return repository.Mailbox{}, err
	}
	item := repository.Mailbox{ID: id32(), ProviderID: providerID, Address: strings.ToLower(inbox.Address), Credentials: inbox.Credentials, CreatedAt: time.Now().UTC()}
	if err := s.repo.CreateMailbox(ctx, item); err != nil {
		return item, fmt.Errorf("保存邮箱失败（地址可能已接入）: %w", err)
	}
	return item, nil
}

func (s *MailService) Messages(ctx context.Context, id string) ([]mailbox.Message, error) {
	// Serialize Outlook refreshes; successful token rotation is persisted even when fetching fails.
	// The other mail services do not rotate credentials and can be queried concurrently.
	item, err := s.repo.Mailbox(ctx, id)
	if err != nil {
		return nil, err
	}
	provider, err := s.repo.MailProvider(ctx, item.ProviderID)
	if err != nil {
		return nil, err
	}
	if !provider.Enabled {
		return nil, errors.New("该邮箱服务已停用")
	}
	if provider.Type == "outlook_token" {
		s.outlookMu.Lock()
		defer s.outlookMu.Unlock()
		item, err = s.repo.Mailbox(ctx, id)
		if err != nil {
			return nil, err
		}
	}
	inbox := mailbox.Inbox{Address: item.Address, Credentials: maps.Clone(item.Credentials)}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	result, fetchErr := s.client(provider).Messages(ctx, &inbox)
	lastError := ""
	if fetchErr != nil && !errors.Is(fetchErr, context.Canceled) {
		lastError = fetchErr.Error()
	} else if fetchErr != nil {
		lastError = item.LastError
	}
	if lastError == item.LastError && maps.Equal(inbox.Credentials, item.Credentials) {
		return result, fetchErr
	}
	item.Credentials, item.LastError = inbox.Credentials, lastError
	// The HTTP caller may have disconnected after a refresh_token was rotated.
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer saveCancel()
	if err := s.repo.UpdateMailbox(saveCtx, item); err != nil {
		return nil, fmt.Errorf("保存收信状态失败: %w", err)
	}
	return result, fetchErr
}

func (s *MailService) DeleteMailbox(ctx context.Context, id string) error {
	return s.repo.DeleteMailbox(ctx, id)
}

func (s *MailService) DeleteMailboxes(ctx context.Context, ids []string) (int64, error) {
	cleaned := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return 0, errors.New("请选择要移除的邮箱")
	}
	return s.repo.DeleteMailboxes(ctx, cleaned)
}
