package service

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WangXingFan/chatimage/internal/config"
	"github.com/WangXingFan/chatimage/internal/repository"
)

func TestResinAccountLease(t *testing.T) {
	// 只收集本地代理收到的认证头，不向上游转发请求。
	headers := make(chan string, 8)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get("Proxy-Authorization")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer gateway.Close()
	cfg := &config.Config{ProxyRuntime: config.ProxyRuntime{
		Enabled: true, EgressMode: "resin", Clearance: config.ClearanceSettings{Mode: "none"},
		ProxyURL: strings.Replace(gateway.URL, "://", "://Team.old:p%40ss@", 1),
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	identity := func() string {
		t.Helper()
		select {
		case header := <-headers:
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Basic "))
			user, password, _ := strings.Cut(string(raw), ":")
			if err != nil || !strings.HasPrefix(user, "Team.a") || strings.Contains(user, "@") || password != "p@ss" {
				t.Fatal("unexpected Resin proxy authentication")
			}
			return user
		default:
			t.Fatal("request did not reach the Resin proxy")
			return ""
		}
	}
	backend := func(proxy *ProxyService, email, token string) string {
		t.Helper()
		svc := NewAccountService(nil, proxy).WithUpstreamBaseURLs("https://127.0.0.1:1", "")
		client := svc.newBackendAPI(repository.Account{Email: &email}, token)
		if _, err := client.MemorySettings(ctx); err == nil {
			t.Fatal("expected the local proxy to reject CONNECT")
		}
		return identity()
	}

	proxy := NewProxyService(cfg)
	email := "alice@example.org"
	first := backend(proxy, email, "old")
	accounts := NewAccountService(nil, proxy)
	if id := accounts.ResinAccount(repository.Account{Email: &email}); first != "Team."+id {
		t.Fatal("displayed Resin account does not match the proxy identity")
	}
	if backend(NewProxyService(cfg), " Alice@Example.org ", "new") != first {
		t.Fatal("Resin identity changed across restart or token refresh")
	}
	if backend(proxy, "bob@example.org", "other") == first {
		t.Fatal("different accounts shared a Resin identity")
	}
	response, err := proxy.oauthClient("", &email).Get("http://127.0.0.1:1/")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if identity() != first {
		t.Fatal("OAuth and backend requests used different Resin identities")
	}
}

func TestResinProxyPriority(t *testing.T) {
	cfg := &config.Config{ProxyRuntime: config.ProxyRuntime{
		Enabled: true, EgressMode: "resin", ProxyURL: "http://Default:pass@resin:2260",
	}}
	proxy := NewProxyService(cfg)
	email := "user@example.org"
	account := proxy.forAccount(&email)
	main, _ := account.proxy("", false, true)
	if resource, _ := account.proxy("", true, true); resource != main || main == cfg.ProxyRuntime.ProxyURL {
		t.Fatal("resources should follow the account lease by default")
	}
	cfg.ProxyRuntime.ResourceProxyURL = "http://resource:8080"
	if resource, _ := account.proxy("", true, true); resource != cfg.ProxyRuntime.ResourceProxyURL {
		t.Fatal("dedicated resource proxy was ignored")
	}
	if explicit, _ := account.proxy("http://manual:8080", true, true); explicit != "http://manual:8080" {
		t.Fatal("manual account proxy was ignored")
	}
	cfg.ProxyRuntime.EgressMode = "single_proxy"
	if single, _ := proxy.forAccount(&email).proxy("", false, true); single != cfg.ProxyRuntime.ProxyURL {
		t.Fatal("non-Resin proxy was changed")
	}
}
