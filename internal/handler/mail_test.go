package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/service"
)

func TestMailAdminLifecycle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/admin/new_address":
			io.WriteString(w, `{"address":"demo@example.org","jwt":"private-inbox-token"}`)
		case "/api/mails":
			if r.Header.Get("Authorization") != "Bearer private-inbox-token" {
				t.Error("inbox credential was not retained")
			}
			io.WriteString(w, `{"results":[{"id":"message-1","subject":"验证码 123456","text":"Hello"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	env := setupAccountMemoryEnv(t, upstream.URL, upstream.URL)
	mailSvc := service.NewMailService(env.repo, service.NewProxyService(&config.Config{}))
	admin := env.engine.Group("/api", Identity(service.NewAuthService(env.repo, "admin-secret")), Admin)
	NewMailHandler(mailSvc).RegisterRoutes(admin)
	request := func(method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		response := httptest.NewRecorder()
		env.engine.ServeHTTP(response, req)
		return response
	}
	for _, route := range []struct{ method, path string }{
		{"GET", "/api/mail/types"}, {"GET", "/api/mail/providers"}, {"POST", "/api/mail/providers"}, {"POST", "/api/mail/providers/id"}, {"DELETE", "/api/mail/providers/id"},
		{"GET", "/api/mail/mailboxes"}, {"POST", "/api/mail/mailboxes"}, {"GET", "/api/mail/mailboxes/id/messages"}, {"DELETE", "/api/mail/mailboxes/id"},
	} {
		if result := request(route.method, route.path, "", nil); result.Code != 401 {
			t.Fatalf("anonymous request: %s %s = %d", route.method, route.path, result.Code)
		}
		if result := request(route.method, route.path, "sk-non-admin-user-key", nil); result.Code != 403 {
			t.Fatalf("non-admin request: %s %s = %d", route.method, route.path, result.Code)
		}
	}
	result := request("POST", "/api/mail/providers", "admin-secret", map[string]any{
		"name": "测试邮箱", "type": "cloudflare_temp_email", "enabled": true,
		"config": map[string]string{"api_base": upstream.URL, "admin_password": "private-admin-password", "domain": "example.org"},
	})
	if result.Code != 200 || strings.Contains(result.Body.String(), "private-admin-password") {
		t.Fatalf("provider response: %d %s", result.Code, result.Body)
	}
	var provider struct {
		Provider struct {
			ID string `json:"id"`
		} `json:"provider"`
	}
	json.Unmarshal(result.Body.Bytes(), &provider)
	id := provider.Provider.ID
	if id == "" {
		t.Fatal("missing provider id")
	}
	result = request("POST", "/api/mail/providers/"+id, "admin-secret", map[string]any{
		"name": "改名", "type": "cloudflare_temp_email", "enabled": true,
		"config": map[string]string{"api_base": upstream.URL, "admin_password": "", "domain": "example.org"},
	})
	if result.Code != 200 {
		t.Fatal(result.Body.String())
	}
	saved, err := env.repo.MailProvider(context.Background(), id)
	if err != nil || saved.Config["admin_password"] != "private-admin-password" {
		t.Fatal("blank secret overwrote stored credential")
	}
	result = request("POST", "/api/mail/mailboxes", "admin-secret", map[string]string{"provider_id": id, "username": "demo"})
	if result.Code != 200 || strings.Contains(result.Body.String(), "private-inbox-token") {
		t.Fatalf("mailbox response: %d %s", result.Code, result.Body)
	}
	var inbox struct {
		Mailbox struct {
			ID string `json:"id"`
		} `json:"mailbox"`
	}
	json.Unmarshal(result.Body.Bytes(), &inbox)
	result = request("GET", "/api/mail/mailboxes/"+inbox.Mailbox.ID+"/messages", "admin-secret", nil)
	if result.Code != 200 || !strings.Contains(result.Body.String(), "123456") {
		t.Fatalf("messages response: %d %s", result.Code, result.Body)
	}
	for _, path := range []string{"/api/mail/providers", "/api/mail/mailboxes"} {
		result = request("GET", path, "admin-secret", nil)
		if result.Code != 200 || strings.Contains(result.Body.String(), "private-") {
			t.Fatalf("list leaked secret: %s", result.Body)
		}
	}
	request("DELETE", "/api/mail/providers/"+id, "admin-secret", nil)
	remaining, err := env.repo.Mailboxes(context.Background(), "")
	if err != nil || len(remaining) != 0 {
		t.Fatal("deleting provider did not remove its local mailboxes")
	}
}
