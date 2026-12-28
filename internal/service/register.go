package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/WangXingFan/chatimage/internal/repository"
	"github.com/WangXingFan/chatimage/internal/sentinel"
	"github.com/google/uuid"
)

const (
	registerDefaultTotal   = 10
	registerDefaultThreads = 3
	registerMaxTotal       = 1000
	registerMaxThreads     = 16
	registerMaxInterval    = 86400
	registerLogLimit       = 300
	registerCodeTimeout    = 120 * time.Second
	registerCodeInterval   = 2 * time.Second
	registerSentinelBase   = "https://sentinel.openai.com"
	registerSecChUA        = `"Chromium";v="157", "Google Chrome";v="157", "Not)A;Brand";v="24"`
)

type RegisterConfig struct {
	ProviderID   string `json:"provider_id"`
	Total        int    `json:"total"`
	Threads      int    `json:"threads"`
	IntervalSecs int    `json:"interval_secs"`
}

type RegisterLog struct {
	Time  string `json:"time"`
	Text  string `json:"text"`
	Level string `json:"level"`
}

type RegisterStats struct {
	Total          int     `json:"total"`
	Done           int     `json:"done"`
	Success        int     `json:"success"`
	Fail           int     `json:"fail"`
	Running        int     `json:"running"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	SuccessRate    float64 `json:"success_rate"`
	StartedAt      string  `json:"started_at,omitempty"`
	UpdatedAt      string  `json:"updated_at,omitempty"`
	FinishedAt     string  `json:"finished_at,omitempty"`
}

type RegisterSnapshot struct {
	ProviderID   string        `json:"provider_id"`
	Total        int           `json:"total"`
	Threads      int           `json:"threads"`
	IntervalSecs int           `json:"interval_secs"`
	Running      bool          `json:"running"`
	Stopping     bool          `json:"stopping"`
	Stats        RegisterStats `json:"stats"`
	Logs         []RegisterLog `json:"logs"`
}

type registerEndpoints struct {
	Auth     string
	Platform string
	Sentinel string
}

func defaultRegisterEndpoints() registerEndpoints {
	return registerEndpoints{Auth: openAIAuthBase, Platform: openAIPlatformBase, Sentinel: registerSentinelBase}
}

type RegisterService struct {
	mail    *MailService
	account *AccountService
	proxy   *ProxyService
	store   string

	endpoints    registerEndpoints
	codeTimeout  time.Duration
	codeInterval time.Duration

	mu        sync.Mutex
	cfg       RegisterConfig
	running   bool
	cancel    context.CancelFunc
	startedAt time.Time
	stats     RegisterStats
	logs      []RegisterLog
}

func NewRegisterService(mail *MailService, account *AccountService, proxy *ProxyService, storePath string) *RegisterService {
	service := &RegisterService{
		mail:         mail,
		account:      account,
		proxy:        proxy,
		store:        storePath,
		endpoints:    defaultRegisterEndpoints(),
		codeTimeout:  registerCodeTimeout,
		codeInterval: registerCodeInterval,
		cfg:          RegisterConfig{Total: registerDefaultTotal, Threads: registerDefaultThreads},
	}
	if data, err := os.ReadFile(storePath); err == nil {
		var saved RegisterConfig
		if json.Unmarshal(data, &saved) == nil {
			service.cfg = normalizeStoredRegisterConfig(saved)
		}
	}
	return service
}

func normalizeStoredRegisterConfig(config RegisterConfig) RegisterConfig {
	config.ProviderID = strings.TrimSpace(config.ProviderID)
	if config.Total < 1 {
		config.Total = registerDefaultTotal
	}
	if config.Total > registerMaxTotal {
		config.Total = registerMaxTotal
	}
	if config.Threads < 1 {
		config.Threads = registerDefaultThreads
	}
	if config.Threads > registerMaxThreads {
		config.Threads = registerMaxThreads
	}
	if config.IntervalSecs < 0 {
		config.IntervalSecs = 0
	}
	if config.IntervalSecs > registerMaxInterval {
		config.IntervalSecs = registerMaxInterval
	}
	return config
}

func (s *RegisterService) Snapshot() RegisterSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *RegisterService) snapshotLocked() RegisterSnapshot {
	logs := make([]RegisterLog, len(s.logs))
	copy(logs, s.logs)
	stats := s.stats
	if s.running && !s.startedAt.IsZero() {
		stats.ElapsedSeconds = roundRegisterDuration(time.Since(s.startedAt).Seconds())
	}
	return RegisterSnapshot{
		ProviderID:   s.cfg.ProviderID,
		Total:        s.cfg.Total,
		Threads:      s.cfg.Threads,
		IntervalSecs: s.cfg.IntervalSecs,
		Running:      s.running,
		Stopping:     s.running && s.cancel == nil,
		Stats:        stats,
		Logs:         logs,
	}
}

func (s *RegisterService) Update(config RegisterConfig) (RegisterSnapshot, error) {
	config.ProviderID = strings.TrimSpace(config.ProviderID)
	if config.Total < 1 || config.Total > registerMaxTotal {
		return s.Snapshot(), fmt.Errorf("注册数量需在 1 到 %d 之间", registerMaxTotal)
	}
	if config.Threads < 1 || config.Threads > registerMaxThreads {
		return s.Snapshot(), fmt.Errorf("并发线程需在 1 到 %d 之间", registerMaxThreads)
	}
	if config.IntervalSecs < 0 || config.IntervalSecs > registerMaxInterval {
		return s.Snapshot(), fmt.Errorf("注册间隔需在 0 到 %d 秒之间", registerMaxInterval)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.snapshotLocked(), errors.New("任务运行中，请先停止再修改配置")
	}
	previous := s.cfg
	s.cfg = config
	if err := s.saveLocked(); err != nil {
		s.cfg = previous
		return s.snapshotLocked(), fmt.Errorf("保存注册配置失败: %w", err)
	}
	return s.snapshotLocked(), nil
}

func (s *RegisterService) saveLocked() error {
	if s.store == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.store), 0755); err != nil {
		return err
	}
	return os.WriteFile(s.store, append(data, '\n'), 0644)
}

func (s *RegisterService) Start() (RegisterSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.snapshotLocked(), nil
	}
	if s.mail == nil || s.account == nil || s.proxy == nil {
		return s.snapshotLocked(), errors.New("注册服务未初始化")
	}
	providers, err := s.mail.Providers(context.Background())
	if err != nil {
		return s.snapshotLocked(), fmt.Errorf("读取邮箱服务失败: %w", err)
	}
	providerID := strings.TrimSpace(s.cfg.ProviderID)
	selected := false
	for _, provider := range providers {
		if provider.ID == providerID && provider.Enabled {
			selected = true
			break
		}
	}
	if providerID == "" {
		for _, provider := range providers {
			if provider.Enabled {
				providerID = provider.ID
				selected = true
				break
			}
		}
	}
	if !selected {
		if providerID == "" {
			return s.snapshotLocked(), errors.New("请先在邮箱页添加并启用邮箱服务")
		}
		return s.snapshotLocked(), errors.New("所选邮箱服务不存在或已停用")
	}
	s.cfg.ProviderID = providerID
	if err := s.saveLocked(); err != nil {
		return s.snapshotLocked(), fmt.Errorf("保存注册配置失败: %w", err)
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithCancel(context.Background())
	s.running = true
	s.cancel = cancel
	s.startedAt = now
	s.logs = []RegisterLog{}
	s.stats = RegisterStats{Total: s.cfg.Total, StartedAt: now.Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339)}
	s.appendLogLocked("info", fmt.Sprintf("注册任务启动，邮箱服务=%s，数量=%d，并发=%d，间隔=%d秒", providerID, s.cfg.Total, s.cfg.Threads, s.cfg.IntervalSecs))
	runConfig := s.cfg
	snapshot := s.snapshotLocked()
	go s.run(ctx, runConfig)
	return snapshot, nil
}

func (s *RegisterService) Stop() RegisterSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return s.snapshotLocked()
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
		s.appendLogLocked("warning", "已请求停止注册任务")
	}
	return s.snapshotLocked()
}

func (s *RegisterService) Reset() (RegisterSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.snapshotLocked(), errors.New("请先停止注册任务")
	}
	s.logs = []RegisterLog{}
	s.stats = RegisterStats{UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	return s.snapshotLocked(), nil
}

func (s *RegisterService) run(ctx context.Context, config RegisterConfig) {
	defer s.finishRun()
	jobs := make(chan int)
	var workers sync.WaitGroup
	workerCount := min(config.Threads, config.Total)
	for workerIndex := 0; workerIndex < workerCount; workerIndex++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					return
				}
				s.runTask(ctx, index, config.ProviderID)
			}
		}()
	}
	go dispatchRegisterJobs(ctx, config.Total, time.Duration(config.IntervalSecs)*time.Second, jobs)
	workers.Wait()
}

// dispatchRegisterJobs 按固定间隔派发注册任务；间隔为 0 时立即派发全部任务。
func dispatchRegisterJobs(ctx context.Context, total int, interval time.Duration, jobs chan<- int) {
	defer close(jobs)
	for index := 1; index <= total; index++ {
		if index > 1 && interval > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		select {
		case <-ctx.Done():
			return
		case jobs <- index:
		}
	}
}

func (s *RegisterService) runTask(ctx context.Context, index int, providerID string) {
	started := time.Now()
	s.mu.Lock()
	s.stats.Running++
	s.stats.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	s.mu.Unlock()

	err := s.registerOne(ctx, index, providerID)
	canceled := err != nil && ctx.Err() != nil

	s.mu.Lock()
	if s.stats.Running > 0 {
		s.stats.Running--
	}
	if !canceled {
		s.stats.Done++
		if err == nil {
			s.stats.Success++
		} else {
			s.stats.Fail++
		}
	}
	s.stats.ElapsedSeconds = roundRegisterDuration(time.Since(s.startedAt).Seconds())
	if finished := s.stats.Success + s.stats.Fail; finished > 0 {
		s.stats.SuccessRate = roundRegisterDuration(float64(s.stats.Success) * 100 / float64(finished))
	}
	now := time.Now().UTC().Format(time.RFC3339)
	s.stats.UpdatedAt = now
	if err != nil {
		if canceled {
			s.appendLogLocked("warning", fmt.Sprintf("[任务%d] 已停止", index))
		} else {
			s.appendLogLocked("error", fmt.Sprintf("[任务%d] 注册失败，本次耗时 %.1fs，原因: %v", index, time.Since(started).Seconds(), err))
		}
	}
	s.mu.Unlock()
}

func (s *RegisterService) finishRun() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	s.cancel = nil
	s.stats.Running = 0
	now := time.Now().UTC()
	if !s.startedAt.IsZero() {
		s.stats.ElapsedSeconds = roundRegisterDuration(now.Sub(s.startedAt).Seconds())
	}
	s.stats.UpdatedAt = now.Format(time.RFC3339)
	s.stats.FinishedAt = now.Format(time.RFC3339)
	s.appendLogLocked("warning", fmt.Sprintf("注册任务结束，成功%d，失败%d", s.stats.Success, s.stats.Fail))
}

func (s *RegisterService) registerOne(ctx context.Context, index int, providerID string) (resultErr error) {
	started := time.Now()
	s.step(index, "info", "任务启动")
	inbox, err := s.mail.CreateMailbox(ctx, providerID, "", "")
	if err != nil {
		return fmt.Errorf("创建邮箱失败: %w", err)
	}
	// 失败或取消时仅标记本地记录，由管理员确认后移除。
	defer func() {
		if resultErr == nil {
			return
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.mail.repo.MarkRegistrationFailed(saveCtx, inbox.ID); err != nil {
			s.step(index, "warning", "标记未完成邮箱失败: %v", err)
		}
	}()
	email := strings.TrimSpace(inbox.Address)
	if email == "" {
		return errors.New("邮箱服务未返回 address")
	}
	s.step(index, "info", "邮箱创建完成: %s", email)

	task, err := newRegisterTask(ctx, s, index, email)
	if err != nil {
		return err
	}
	tokens, err := task.run(ctx, inbox)
	if err != nil {
		return err
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	_, _, _, failures, err := s.account.Add(saveCtx, []repository.Account{{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		IDToken:      tokens.IDToken,
	}})
	if err != nil {
		return fmt.Errorf("保存账号失败: %w", err)
	}
	for _, failure := range failures {
		message := failure["error"]
		if message == "" {
			message = failure["token"]
		}
		s.step(index, "warning", "账号已保存，刷新状态暂未成功: %s", message)
	}
	s.step(index, "success", "%s 注册成功，本次耗时 %.1fs", email, time.Since(started).Seconds())
	return nil
}

func (s *RegisterService) waitForCode(ctx context.Context, mailboxID string) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, s.codeTimeout)
	defer cancel()
	var lastErr error
	for {
		messages, err := s.mail.Messages(waitCtx, mailboxID)
		if err == nil {
			for _, message := range messages {
				if code := strings.TrimSpace(message.Code); code != "" {
					return code, nil
				}
			}
		} else if waitCtx.Err() == nil {
			lastErr = err
		}
		select {
		case <-waitCtx.Done():
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				if lastErr != nil {
					return "", fmt.Errorf("等待注册验证码超时: %v", lastErr)
				}
				return "", errors.New("等待注册验证码超时")
			}
			return "", waitCtx.Err()
		case <-time.After(s.codeInterval):
		}
	}
}

func (s *RegisterService) step(index int, level string, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendLogLocked(level, fmt.Sprintf("[任务%d] %s", index, fmt.Sprintf(format, args...)))
}

func (s *RegisterService) appendLogLocked(level string, text string) {
	s.logs = append(s.logs, RegisterLog{Time: time.Now().UTC().Format(time.RFC3339), Text: text, Level: level})
	if len(s.logs) > registerLogLimit {
		s.logs = s.logs[len(s.logs)-registerLogLimit:]
	}
}

func roundRegisterDuration(value float64) float64 {
	return math.Round(value*10) / 10
}

type registerTokens struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
}

type registerTask struct {
	service      *RegisterService
	proxy        *ProxyService
	client       *http.Client
	jar          http.CookieJar
	index        int
	email        string
	password     string
	name         string
	birthdate    string
	deviceID     string
	userAgent    string
	verifier     string
	oauthCode    string
	authBase     string
	platformBase string
	sentinelBase string
}

func newRegisterTask(ctx context.Context, service *RegisterService, index int, email string) (*registerTask, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	proxy := service.proxy.forAccount(&email)
	transport := proxy.Client("", false, true).Transport
	task := &registerTask{
		service:      service,
		proxy:        proxy,
		client:       &http.Client{Transport: transport, Jar: jar, Timeout: 60 * time.Second},
		jar:          jar,
		index:        index,
		email:        email,
		password:     randomRegisterPassword(),
		name:         randomRegisterName(),
		birthdate:    randomRegisterBirthdate(),
		deviceID:     uuid.NewString(),
		userAgent:    openAIUserAgent,
		authBase:     strings.TrimRight(service.endpoints.Auth, "/"),
		platformBase: strings.TrimRight(service.endpoints.Platform, "/"),
		sentinelBase: strings.TrimRight(service.endpoints.Sentinel, "/"),
	}
	task.setAuthCookie("oai-did", task.deviceID)
	task.applyInitialClearance(ctx)
	return task, nil
}

func (r *registerTask) run(ctx context.Context, inbox repository.Mailbox) (registerTokens, error) {
	if err := r.authorize(ctx); err != nil {
		return registerTokens{}, err
	}
	if err := r.registerUser(ctx); err != nil {
		return registerTokens{}, err
	}
	r.step("info", "提交注册密码完成")
	if err := r.sendOTP(ctx); err != nil {
		return registerTokens{}, err
	}
	r.step("info", "发送验证码完成")
	r.step("info", "开始等待注册验证码")
	code, err := r.service.waitForCode(ctx, inbox.ID)
	if err != nil {
		return registerTokens{}, err
	}
	r.step("info", "收到注册验证码: %s", code)
	if err := r.validateOTP(ctx, code); err != nil {
		return registerTokens{}, err
	}
	r.step("info", "验证码校验完成")
	if err := r.createAccount(ctx); err != nil {
		return registerTokens{}, err
	}
	r.step("info", "创建账号资料完成")
	tokens, err := r.exchangeToken(ctx)
	if err != nil {
		return registerTokens{}, err
	}
	r.step("info", "换取 Token 完成")
	return tokens, nil
}

func (r *registerTask) step(level string, format string, args ...any) {
	r.service.step(r.index, level, format, args...)
}

func (r *registerTask) authorize(ctx context.Context) error {
	r.setAuthCookie("oai-did", r.deviceID)
	r.verifier = randomURLSafe(64)
	target := r.authorizeURL("signup")
	response, err := r.request(ctx, http.MethodGet, target, r.navigateHeaders(r.platformBase+"/"), nil)
	if err != nil {
		return fmt.Errorf("platform authorize 失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return registerHTTPError("platform authorize 失败", response)
	}
	r.step("info", "platform authorize 完成 url=%s", truncateRunes(response.FinalURL, 160))
	return nil
}

func (r *registerTask) authorizeURL(screenHint string) string {
	challengeHash := sha256.Sum256([]byte(r.verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeHash[:])
	params := url.Values{
		"issuer":                {r.authBase},
		"client_id":             {openAIPlatformClientID},
		"audience":              {openAIAudience},
		"redirect_uri":          {r.platformBase + "/auth/callback"},
		"device_id":             {r.deviceID},
		"screen_hint":           {screenHint},
		"max_age":               {"0"},
		"login_hint":            {r.email},
		"scope":                 {"openid profile email offline_access"},
		"response_type":         {"code"},
		"response_mode":         {"query"},
		"state":                 {randomURLSafe(32)},
		"nonce":                 {randomURLSafe(32)},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"auth0Client":           {openAIAuth0Client},
	}
	return r.authBase + "/api/accounts/authorize?" + params.Encode()
}

func (r *registerTask) registerUser(ctx context.Context) error {
	tokens, err := r.sentinelTokens(ctx, "username_password_create")
	if err != nil {
		return err
	}
	headers := r.commonHeaders(r.authBase + "/create-account/password")
	r.applySentinelHeaders(headers, tokens)
	response, err := r.request(ctx, http.MethodPost, r.authBase+"/api/accounts/user/register", headers, map[string]string{
		"username": r.email,
		"password": r.password,
	})
	if err != nil {
		return fmt.Errorf("提交注册密码失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return registerHTTPError("提交注册密码失败", response)
	}
	return nil
}

func (r *registerTask) sendOTP(ctx context.Context) error {
	headers := r.commonHeaders(r.authBase + "/email-verification")
	response, err := r.request(ctx, http.MethodGet, r.authBase+"/api/accounts/email-otp/send", headers, nil)
	if err != nil {
		return fmt.Errorf("发送验证码失败: %w", err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusFound {
		return registerHTTPError("发送验证码失败", response)
	}
	r.step("info", "发送验证码响应 %d: %s", response.StatusCode, truncateRunes(string(response.Body), 300))
	return nil
}

func (r *registerTask) validateOTP(ctx context.Context, code string) error {
	tokens, err := r.sentinelTokens(ctx, "email_otp_validate")
	if err != nil {
		return fmt.Errorf("校验验证码失败: %w", err)
	}
	headers := r.commonHeaders(r.authBase + "/email-verification")
	r.applySentinelHeaders(headers, tokens)
	response, err := r.request(ctx, http.MethodPost, r.authBase+"/api/accounts/email-otp/validate", headers, map[string]string{"code": code})
	if err != nil {
		return fmt.Errorf("校验验证码失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return registerHTTPError("校验验证码失败", response)
	}
	r.step("info", "验证码校验响应: %s", truncateRunes(string(response.Body), 500))
	return nil
}

func (r *registerTask) createAccount(ctx context.Context) error {
	tokens, err := r.sentinelTokens(ctx, "oauth_create_account")
	if err != nil {
		return err
	}
	headers := r.commonHeaders(r.authBase + "/about-you")
	r.applySentinelHeaders(headers, tokens)
	response, err := r.request(ctx, http.MethodPost, r.authBase+"/api/accounts/create_account", headers, map[string]string{
		"name":      r.name,
		"birthdate": r.birthdate,
	})
	if err != nil {
		return fmt.Errorf("创建账号资料失败: %w", err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusFound {
		if strings.Contains(string(response.Body), "registration_disallowed") && r.reauthorizeAfterDisallowed(ctx) {
			return nil
		}
		return registerHTTPError("创建账号资料失败", response)
	}
	var payload struct {
		ContinueURL string `json:"continue_url"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return fmt.Errorf("创建账号响应解析失败: %w", err)
	}
	continueURL := strings.TrimSpace(payload.ContinueURL)
	if continueURL == "" {
		return fmt.Errorf("创建账号未返回 continue_url: %s", truncateRunes(string(response.Body), 400))
	}
	parsed, err := url.Parse(continueURL)
	if err != nil {
		return fmt.Errorf("解析 continue_url 失败: %w", err)
	}
	r.oauthCode = strings.TrimSpace(parsed.Query().Get("code"))
	if r.oauthCode == "" {
		return fmt.Errorf("continue_url 缺少 code: %s", truncateRunes(continueURL, 400))
	}
	return nil
}

func (r *registerTask) reauthorizeAfterDisallowed(ctx context.Context) bool {
	target := r.authorizeURL("login_or_signup")
	response, err := r.request(ctx, http.MethodGet, target, r.navigateHeaders(r.platformBase+"/"), nil)
	if err != nil {
		r.step("warning", "registration_disallowed 后重新授权失败: %v", err)
		return false
	}
	r.step("info", "registration_disallowed 后重新授权落点: %s", truncateRunes(response.FinalURL, 220))
	parsed, err := url.Parse(response.FinalURL)
	if err != nil {
		return false
	}
	code := strings.TrimSpace(parsed.Query().Get("code"))
	if code == "" {
		return false
	}
	r.oauthCode = code
	return true
}

func (r *registerTask) exchangeToken(ctx context.Context) (registerTokens, error) {
	headers := map[string]string{
		"Accept":       "*/*",
		"Content-Type": "application/json",
		"Origin":       r.platformBase,
		"Referer":      r.platformBase + "/",
		"User-Agent":   r.userAgent,
		"auth0-client": openAIAuth0Client,
	}
	response, err := r.request(ctx, http.MethodPost, r.authBase+"/api/accounts/oauth/token", headers, map[string]string{
		"client_id":     openAIPlatformClientID,
		"code_verifier": r.verifier,
		"grant_type":    "authorization_code",
		"code":          r.oauthCode,
		"redirect_uri":  r.platformBase + "/auth/callback",
	})
	if err != nil {
		return registerTokens{}, fmt.Errorf("换取 Token 失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return registerTokens{}, registerHTTPError("换取 Token 失败", response)
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(response.Body, &result); err != nil {
		return registerTokens{}, fmt.Errorf("Token 响应解析失败: %w", err)
	}
	if strings.TrimSpace(result.AccessToken) == "" {
		return registerTokens{}, fmt.Errorf("换取 Token 失败: 未返回 access_token（%s）", registerResponseDetail(response.Body))
	}
	if strings.TrimSpace(result.RefreshToken) == "" {
		return registerTokens{}, errors.New("换取 Token 失败: 未返回 refresh_token")
	}
	return registerTokens{
		AccessToken:  strings.TrimSpace(result.AccessToken),
		RefreshToken: strings.TrimSpace(result.RefreshToken),
		IDToken:      strings.TrimSpace(result.IDToken),
	}, nil
}

type registerSentinelTokens struct {
	Token string
	SO    string
}

func (r *registerTask) applySentinelHeaders(headers map[string]string, tokens registerSentinelTokens) {
	headers["openai-sentinel-token"] = tokens.Token
	if tokens.SO != "" {
		headers["openai-sentinel-so-token"] = tokens.SO
	}
}

func (r *registerTask) sentinelTokens(ctx context.Context, flow string) (registerSentinelTokens, error) {
	config := sentinel.DefaultBrowserConfig
	config.UserAgent = r.userAgent
	requirements, err := config.RequirementsToken()
	if err != nil {
		return registerSentinelTokens{}, err
	}
	headers := map[string]string{
		"Accept":             "*/*",
		"Content-Type":       "text/plain;charset=UTF-8",
		"Origin":             originOf(r.sentinelBase),
		"Referer":            r.sentinelBase + "/backend-api/sentinel/frame.html",
		"User-Agent":         r.userAgent,
		"sec-ch-ua":          registerSecChUA,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"sec-fetch-dest":     "empty",
		"sec-fetch-mode":     "cors",
		"sec-fetch-site":     "same-origin",
		"priority":           "u=1, i",
	}
	response, err := r.request(ctx, http.MethodPost, r.sentinelBase+"/backend-api/sentinel/req", headers, struct {
		P    string `json:"p"`
		ID   string `json:"id"`
		Flow string `json:"flow"`
	}{requirements, r.deviceID, flow})
	if err != nil {
		return registerSentinelTokens{}, fmt.Errorf("Sentinel 请求失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return registerSentinelTokens{}, registerHTTPError("Sentinel 请求失败", response)
	}
	var payload struct {
		Token       string `json:"token"`
		ProofOfWork struct {
			Required   bool   `json:"required"`
			Seed       string `json:"seed"`
			Difficulty string `json:"difficulty"`
		} `json:"proofofwork"`
		Turnstile struct {
			Required bool   `json:"required"`
			DX       string `json:"dx"`
		} `json:"turnstile"`
		So struct {
			Required    bool   `json:"required"`
			CollectorDX string `json:"collector_dx"`
			SnapshotDX  string `json:"snapshot_dx"`
		} `json:"so"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		return registerSentinelTokens{}, fmt.Errorf("Sentinel 响应解析失败: %w", err)
	}
	challenge := strings.TrimSpace(payload.Token)
	if challenge == "" {
		return registerSentinelTokens{}, errors.New("Sentinel 未返回 challenge")
	}
	proof := ""
	if payload.ProofOfWork.Required && strings.TrimSpace(payload.ProofOfWork.Seed) != "" {
		proof, err = config.ProofToken(payload.ProofOfWork.Seed, payload.ProofOfWork.Difficulty)
	} else {
		proof, err = config.RequirementsToken()
	}
	if err != nil {
		return registerSentinelTokens{}, err
	}
	turnstile := ""
	if payload.Turnstile.Required && strings.TrimSpace(payload.Turnstile.DX) != "" {
		turnstile, err = sentinel.SolveDX(requirements, payload.Turnstile.DX)
		if err != nil {
			return registerSentinelTokens{}, fmt.Errorf("Sentinel turnstile 求解失败: %w", err)
		}
	}
	soHeader := ""
	if payload.So.Required && strings.TrimSpace(payload.So.CollectorDX) != "" && strings.TrimSpace(payload.So.SnapshotDX) != "" {
		soValue, err := sentinel.SolveSO(requirements, payload.So.CollectorDX, payload.So.SnapshotDX)
		if err != nil {
			return registerSentinelTokens{}, fmt.Errorf("Sentinel SO 求解失败: %w", err)
		}
		soHeader, err = sentinel.BuildSOHeader(soValue, challenge, r.deviceID, flow)
		if err != nil {
			return registerSentinelTokens{}, err
		}
	}
	r.setAuthCookie("oai-sc", "0"+challenge)
	tokenHeader, err := sentinel.BuildTokenHeader(proof, turnstile, challenge, r.deviceID, flow)
	if err != nil {
		return registerSentinelTokens{}, err
	}
	return registerSentinelTokens{Token: tokenHeader, SO: soHeader}, nil
}

func (r *registerTask) commonHeaders(referer string) map[string]string {
	return map[string]string{
		"Accept":             "application/json",
		"Accept-Language":    "en-US,en;q=0.9",
		"Content-Type":       "application/json",
		"Origin":             originOf(r.authBase),
		"Referer":            referer,
		"User-Agent":         r.userAgent,
		"oai-device-id":      r.deviceID,
		"sec-ch-ua":          registerSecChUA,
		"sec-ch-ua-mobile":   "?0",
		"sec-ch-ua-platform": `"Windows"`,
		"sec-fetch-dest":     "empty",
		"sec-fetch-mode":     "cors",
		"sec-fetch-site":     "same-origin",
		"priority":           "u=1, i",
	}
}

func (r *registerTask) navigateHeaders(referer string) map[string]string {
	return map[string]string{
		"Accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
		"Accept-Language": "en-US,en;q=0.9",
		"User-Agent":      r.userAgent,
		"Referer":         referer,
	}
}

type registerHTTPResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	FinalURL   string
}

func (r *registerTask) request(ctx context.Context, method string, target string, headers map[string]string, payload any) (*registerHTTPResponse, error) {
	var body []byte
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = encoded
	}
	send := func() (*registerHTTPResponse, error) {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		request, err := http.NewRequestWithContext(ctx, method, target, reader)
		if err != nil {
			return nil, err
		}
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		if request.Header.Get("User-Agent") == "" {
			request.Header.Set("User-Agent", r.userAgent)
		}
		response, err := r.client.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return nil, err
		}
		finalURL := ""
		if response.Request != nil && response.Request.URL != nil {
			finalURL = response.Request.URL.String()
		}
		return &registerHTTPResponse{StatusCode: response.StatusCode, Header: response.Header, Body: data, FinalURL: finalURL}, nil
	}
	result, err := send()
	if err != nil && ctx.Err() == nil {
		result, err = send()
	}
	if err == nil && isCloudflareChallenge(result) && r.refreshClearance(ctx) {
		result, err = send()
	}
	return result, err
}

func isCloudflareChallenge(response *registerHTTPResponse) bool {
	if response == nil || (response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusServiceUnavailable) {
		return false
	}
	body := strings.ToLower(string(response.Body))
	for _, marker := range []string{"<title>just a moment", "<title>attention required! | cloudflare", "cf-chl-", "__cf_chl_", "cf-browser-verification"} {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

func (r *registerTask) applyInitialClearance(ctx context.Context) {
	if r.proxy == nil || r.proxy.config == nil || !r.proxy.config.ProxyRuntime.Enabled || r.proxy.config.ProxyRuntime.Clearance.Mode == "none" {
		return
	}
	bundle := r.proxy.CachedClearance(r.authHost())
	if bundle.ExpiresAt.IsZero() || time.Now().After(bundle.ExpiresAt) {
		refreshed, err := r.proxy.RefreshClearance(ctx, r.authBase)
		if err == nil {
			bundle = refreshed
		}
	}
	if len(bundle.Cookies) > 0 || bundle.UserAgent != "" {
		r.applyClearance(bundle)
	}
}

func (r *registerTask) refreshClearance(ctx context.Context) bool {
	if r.proxy == nil || r.proxy.config == nil || !r.proxy.config.ProxyRuntime.Enabled || r.proxy.config.ProxyRuntime.Clearance.Mode == "none" {
		return false
	}
	bundle, err := r.proxy.RefreshClearance(ctx, r.authBase)
	if err != nil {
		return false
	}
	r.applyClearance(bundle)
	return true
}

func (r *registerTask) applyClearance(bundle Clearance) {
	if bundle.UserAgent != "" {
		r.userAgent = bundle.UserAgent
	}
	if len(bundle.Cookies) == 0 {
		return
	}
	authURL, err := url.Parse(r.authBase)
	if err != nil {
		return
	}
	cookies := make([]*http.Cookie, 0, len(bundle.Cookies))
	for name, value := range bundle.Cookies {
		cookies = append(cookies, &http.Cookie{Name: name, Value: value, Path: "/", Domain: cookieDomain(authURL.Hostname()), Secure: authURL.Scheme == "https"})
	}
	r.jar.SetCookies(&url.URL{Scheme: authURL.Scheme, Host: authURL.Host}, cookies)
}

func (r *registerTask) setAuthCookie(name string, value string) {
	authURL, err := url.Parse(r.authBase)
	if err != nil {
		return
	}
	r.jar.SetCookies(&url.URL{Scheme: authURL.Scheme, Host: authURL.Host}, []*http.Cookie{{
		Name:   name,
		Value:  value,
		Path:   "/",
		Domain: cookieDomain(authURL.Hostname()),
		Secure: authURL.Scheme == "https",
	}})
}

func (r *registerTask) authHost() string {
	parsed, err := url.Parse(r.authBase)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func cookieDomain(host string) string {
	if host == "" || host == "localhost" || net.ParseIP(host) != nil {
		return ""
	}
	return "." + host
}

func originOf(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(raw, "/")
	}
	return parsed.Scheme + "://" + parsed.Host
}

func registerHTTPError(prefix string, response *registerHTTPResponse) error {
	detail := registerResponseDetail(response.Body)
	if detail == "" {
		return fmt.Errorf("%s (HTTP %d)", prefix, response.StatusCode)
	}
	return fmt.Errorf("%s (HTTP %d): %s", prefix, response.StatusCode, detail)
}

func registerResponseDetail(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(trimmed, &payload) == nil {
		if nested, ok := payload["error"].(map[string]any); ok {
			message, _ := nested["message"].(string)
			code, _ := nested["code"].(string)
			if message != "" && code != "" {
				return truncateRunes(message+" ("+code+")", 400)
			}
			if message != "" {
				return truncateRunes(message, 400)
			}
			if code != "" {
				return truncateRunes(code, 400)
			}
		}
		for _, key := range []string{"error_description", "error", "message", "detail"} {
			if value, ok := payload[key].(string); ok && strings.TrimSpace(value) != "" {
				return truncateRunes(strings.TrimSpace(value), 400)
			}
		}
	}
	return truncateRunes(string(trimmed), 400)
}

func randomChoice[T any](values []T) T {
	return values[mrand.IntN(len(values))]
}

func randomRegisterPassword() string {
	const upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const lower = "abcdefghijklmnopqrstuvwxyz"
	const digits = "0123456789"
	const special = "!@#$%"
	const all = upper + lower + digits + special
	chars := []byte{
		upper[secureInt(len(upper))],
		lower[secureInt(len(lower))],
		digits[secureInt(len(digits))],
		special[secureInt(len(special))],
	}
	for len(chars) < 16 {
		chars = append(chars, all[secureInt(len(all))])
	}
	for index := len(chars) - 1; index > 0; index-- {
		swap := secureInt(index + 1)
		chars[index], chars[swap] = chars[swap], chars[index]
	}
	return string(chars)
}

func secureInt(limit int) int {
	if limit <= 1 {
		return 0
	}
	var buffer [8]byte
	_, _ = rand.Read(buffer[:])
	return int(binary.LittleEndian.Uint64(buffer[:]) % uint64(limit))
}

func randomRegisterName() string {
	first := randomChoice([]string{"James", "Robert", "John", "Michael", "David", "Mary", "Emma", "Olivia"})
	last := randomChoice([]string{"Smith", "Johnson", "Williams", "Brown", "Jones", "Garcia", "Miller"})
	return first + " " + last
}

func randomRegisterBirthdate() string {
	year := 1996 + mrand.IntN(11)
	month := 1 + mrand.IntN(12)
	day := 1 + mrand.IntN(28)
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}
