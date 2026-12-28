package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WangXingFan/chatimage/internal/config"
	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	netproxy "golang.org/x/net/proxy"
)

type Clearance struct {
	Cookies   map[string]string
	UserAgent string
	ExpiresAt time.Time
}

type ProxyService struct {
	*proxyState
	resinAccount string
}

type proxyState struct {
	config     *config.Config
	mu         sync.RWMutex
	clearance  map[string]Clearance
	clientMu   sync.Mutex
	clients    map[string]*http.Client
	tlsClient  map[string]tls_client.HttpClient
	clientKeys []string
	tlsKeys    []string
}

const maxCachedClients = 128

// 调用方持有 clientMu。按创建顺序淘汰，只关闭闲置连接。
func cacheClient[T interface{ CloseIdleConnections() }](clients map[string]T, keys *[]string, key string, client T) {
	if len(*keys) >= maxCachedClients {
		old := (*keys)[0]
		*keys = (*keys)[1:]
		clients[old].CloseIdleConnections()
		delete(clients, old)
	}
	clients[key] = client
	*keys = append(*keys, key)
}

func NewProxyService(config *config.Config) *ProxyService {
	return &ProxyService{proxyState: &proxyState{
		config:    config,
		clearance: map[string]Clearance{},
		clients:   map[string]*http.Client{},
		tlsClient: map[string]tls_client.HttpClient{},
	}}
}

// 账号按邮箱去重。用其摘要绑定 Resin 租约，令牌更新和服务重启都不改变标识。
func (s *ProxyService) forAccount(email *string) *ProxyService {
	runtime := s.config.ProxyRuntime
	if !runtime.Enabled || runtime.EgressMode != "resin" || runtime.ProxyURL == "" || email == nil {
		return s
	}
	key := strings.ToLower(strings.TrimSpace(*email))
	if key == "" {
		return s
	}
	digest := sha256.Sum256([]byte(key))
	return &ProxyService{proxyState: s.proxyState, resinAccount: "a" + hex.EncodeToString(digest[:12])}
}

// OAuth 仅在有 Resin 账号租约时跟随运行时代理，其他模式沿用原有策略。
func (s *ProxyService) oauthClient(accountProxy string, email *string) *http.Client {
	account := s.forAccount(email)
	return account.Client(accountProxy, false, account.resinAccount != "")
}

func (s *ProxyService) Client(accountProxy string, resource bool, upstream bool) *http.Client {
	proxyURL, _ := s.proxy(accountProxy, resource, upstream)
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if client := s.clients[proxyURL]; client != nil {
		return client
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxyURL != "" {
		parsed, err := url.Parse(normalizeProxyURL(proxyURL))
		if err == nil && (parsed.Scheme == "socks5" || parsed.Scheme == "socks5h") {
			var auth *netproxy.Auth
			if parsed.User != nil {
				password, _ := parsed.User.Password()
				auth = &netproxy.Auth{User: parsed.User.Username(), Password: password}
			}
			if dialer, err := netproxy.SOCKS5("tcp", parsed.Host, auth, netproxy.Direct); err == nil {
				transport.DialContext = func(_ context.Context, network string, address string) (net.Conn, error) {
					return dialer.Dial(network, address)
				}
			}
		} else if err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	client := &http.Client{Transport: transport, Timeout: 300 * time.Second}
	cacheClient(s.clients, &s.clientKeys, proxyURL, client)
	return client
}

func (s *ProxyService) TLSClient(accountProxy string, resource bool, timeoutSeconds ...int) (tls_client.HttpClient, error) {
	proxyURL, _ := s.proxy(accountProxy, resource, true)
	timeout := 300
	if len(timeoutSeconds) > 0 {
		timeout = timeoutSeconds[0]
	}
	key := proxyURL + "|" + strconv.Itoa(timeout)
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if client := s.tlsClient[key]; client != nil {
		return client, nil
	}
	client, err := newTLSClient(proxyURL, timeout)
	if err == nil {
		cacheClient(s.tlsClient, &s.tlsKeys, key, client)
	}
	return client, err
}

func newTLSClient(proxyURL string, timeout int) (tls_client.HttpClient, error) {
	options := []tls_client.HttpClientOption{tls_client.WithTimeoutSeconds(timeout), tls_client.WithClientProfile(profiles.Chrome_146), tls_client.WithRandomTLSExtensionOrder()}
	if proxyURL != "" {
		options = append(options, tls_client.WithProxyUrl(normalizeProxyURL(proxyURL)))
	}
	return tls_client.NewHttpClient(tls_client.NewNoopLogger(), options...)
}

func (s *ProxyService) UpstreamClearance(ctx context.Context, targetURL string) (string, map[string]string) {
	if !s.config.ProxyRuntime.Enabled || s.config.ProxyRuntime.Clearance.Mode == "none" {
		return "", nil
	}
	bundle := s.CachedClearance("chatgpt.com")
	if time.Now().After(bundle.ExpiresAt) {
		bundle, _ = s.RefreshClearance(ctx, targetURL)
	}
	return bundle.UserAgent, bundle.Cookies
}

func (s *ProxyService) RefreshClearance(ctx context.Context, targetURL string) (Clearance, error) {
	settings := s.config.ProxyRuntime.Clearance
	if !s.config.ProxyRuntime.Enabled || settings.Mode == "none" {
		return Clearance{}, errors.New("clearance is disabled")
	}
	parsed, err := url.Parse(targetURL)
	if err != nil {
		return Clearance{}, err
	}
	if settings.Mode == "manual" {
		cookies := parseCookies(settings.CFCookies)
		if settings.CFClearance != "" {
			cookies["cf_clearance"] = settings.CFClearance
		}
		bundle := Clearance{Cookies: cookies, UserAgent: settings.UserAgent, ExpiresAt: time.Now().Add(time.Duration(settings.RefreshInterval) * time.Second)}
		s.mu.Lock()
		s.clearance[parsed.Hostname()] = bundle
		s.mu.Unlock()
		return bundle, nil
	}
	payload, _ := json.Marshal(map[string]any{"cmd": "request.get", "url": targetURL, "maxTimeout": settings.TimeoutSeconds * 1000, "proxy": map[string]string{"url": s.config.ProxyRuntime.ProxyURL}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, settings.FlareSolverrURL+"/v1", strings.NewReader(string(payload)))
	if err != nil {
		return Clearance{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := s.Client("", false, false).Do(req)
	if err != nil {
		return Clearance{}, err
	}
	defer response.Body.Close()
	var result struct {
		Status   string `json:"status"`
		Solution struct {
			UserAgent string `json:"userAgent"`
			Cookies   []struct {
				Name   string `json:"name"`
				Value  string `json:"value"`
				Domain string `json:"domain"`
			} `json:"cookies"`
		} `json:"solution"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return Clearance{}, err
	}
	if result.Status != "ok" {
		return Clearance{}, errors.New("clearance refresh returned no bundle")
	}
	cookies := map[string]string{}
	for _, item := range result.Solution.Cookies {
		if item.Domain == "" || parsed.Hostname() == strings.TrimPrefix(item.Domain, ".") || strings.HasSuffix(parsed.Hostname(), item.Domain) {
			cookies[item.Name] = item.Value
		}
	}
	bundle := Clearance{Cookies: cookies, UserAgent: result.Solution.UserAgent, ExpiresAt: time.Now().Add(time.Duration(settings.RefreshInterval) * time.Second)}
	s.mu.Lock()
	s.clearance[parsed.Hostname()] = bundle
	s.mu.Unlock()
	return bundle, nil
}

func (s *ProxyService) CachedClearance(host string) Clearance {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.clearance[host]
}

func (s *ProxyService) Status() map[string]any {
	s.mu.RLock()
	hosts := make([]string, 0, len(s.clearance))
	for host := range s.clearance {
		hosts = append(hosts, host)
	}
	s.mu.RUnlock()
	runtime := s.config.ProxyRuntime
	proxyURL, proxySource := s.proxy("", false, true)
	return map[string]any{"enabled": runtime.Enabled, "egress_mode": runtime.EgressMode, "proxy_source": proxySource, "has_proxy": proxyURL != "", "clearance_enabled": runtime.Enabled && runtime.Clearance.Mode != "none", "clearance_mode": runtime.Clearance.Mode, "has_clearance_bundle": len(hosts) > 0, "cached_clearance_hosts": hosts}
}

func (s *ProxyService) Test(ctx context.Context, proxyURL string) map[string]any {
	started := time.Now()
	proxySource := "input"
	clientProxy := proxyURL
	if proxyURL == "" {
		proxyURL, proxySource = s.proxy("", false, true)
		clientProxy = ""
	}
	client, err := s.TLSClient(clientProxy, false)
	if err != nil {
		return map[string]any{"ok": false, "status": 0, "latency_ms": time.Since(started).Milliseconds(), "error": redactProxyCredentials(err.Error()), "proxy_source": proxySource, "has_proxy": proxyURL != ""}
	}
	req, err := fhttp.NewRequestWithContext(ctx, fhttp.MethodGet, "https://chatgpt.com/api/auth/csrf", nil)
	if err != nil {
		return map[string]any{"ok": false, "status": 0, "latency_ms": time.Since(started).Milliseconds(), "error": redactProxyCredentials(err.Error()), "proxy_source": proxySource, "has_proxy": proxyURL != ""}
	}
	response, err := client.Do(req)
	latency := time.Since(started).Milliseconds()
	if err != nil {
		return map[string]any{"ok": false, "status": 0, "latency_ms": latency, "error": redactProxyCredentials(err.Error()), "proxy_source": proxySource, "has_proxy": proxyURL != ""}
	}
	defer response.Body.Close()
	return map[string]any{"ok": response.StatusCode < 500, "status": response.StatusCode, "latency_ms": latency, "error": nil, "proxy_source": proxySource, "has_proxy": proxyURL != ""}
}

func (s *ProxyService) proxy(accountProxy string, resource bool, upstream bool) (string, string) {
	if accountProxy != "" {
		return normalizeProxyURL(accountProxy), "account"
	}
	runtime := s.config.ProxyRuntime
	if upstream && runtime.Enabled && (runtime.EgressMode == "single_proxy" || runtime.EgressMode == "resin") {
		if resource && runtime.ResourceProxyURL != "" {
			return normalizeProxyURL(runtime.ResourceProxyURL), "runtime_resource"
		}
		if runtime.ProxyURL != "" {
			proxyURL := normalizeProxyURL(runtime.ProxyURL)
			if runtime.EgressMode == "resin" && s.resinAccount != "" {
				proxyURL = resinProxyURL(proxyURL, s.resinAccount)
			}
			return proxyURL, "runtime"
		}
	}
	if s.config.Proxy != "" {
		return normalizeProxyURL(s.config.Proxy), "global"
	}
	return "", "direct"
}

func resinProxyURL(proxyURL, account string) string {
	base, err := url.Parse(proxyURL)
	if err != nil {
		return proxyURL
	}
	platform, password := "Default", ""
	if base.User != nil {
		password, _ = base.User.Password()
		if name, _, _ := strings.Cut(base.User.Username(), "."); name != "" {
			platform = name
		}
	}
	base.User = url.UserPassword(platform+"."+account, password)
	return base.String()
}

var proxyCredentials = regexp.MustCompile(`(?i)((?:https?|socks5h?|socks)://)[^\s/@:]+:[^\s/@]+@`)

func redactProxyCredentials(value string) string {
	return proxyCredentials.ReplaceAllString(value, `${1}[REDACTED]@`)
}

func normalizeProxyURL(value string) string {
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	if strings.HasPrefix(value, "socks://") {
		return "socks5h://" + strings.TrimPrefix(value, "socks://")
	}
	if strings.HasPrefix(value, "socks5://") {
		return "socks5h://" + strings.TrimPrefix(value, "socks5://")
	}
	return value
}

func parseCookies(value string) map[string]string {
	result := map[string]string{}
	for _, item := range strings.Split(value, ";") {
		name, content, ok := strings.Cut(item, "=")
		if ok {
			result[name] = content
		}
	}
	return result
}
