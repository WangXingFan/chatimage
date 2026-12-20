package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

type mailTestTransport struct{ target *url.URL }

func (t mailTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Host, clone.URL.Scheme = t.target.Host, t.target.Scheme
	return http.DefaultTransport.RoundTrip(clone)
}

func TestMailOutlookPoolAndFailedFetchPreservesRotation(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(t.TempDir(), "mail.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	refreshCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/token") {
			r.ParseForm()
			expected := "old-refresh"
			if refreshCount > 0 {
				expected = "new-refresh"
			}
			if r.Form.Get("refresh_token") != expected {
				t.Errorf("refresh token = %q, want %q", r.Form.Get("refresh_token"), expected)
			}
			refreshCount++
			io.WriteString(w, `{"access_token":"new-access","refresh_token":"new-refresh"}`)
			return
		}
		w.WriteHeader(503)
		io.WriteString(w, `{"error":"temporary unavailable"}`)
	}))
	defer server.Close()
	target, _ := url.Parse(server.URL)
	proxy := NewProxyService(&config.Config{})
	proxy.Client("", false, false).Transport = mailTestTransport{target}
	svc := NewMailService(repo, proxy)
	provider, err := svc.SaveProvider(ctx, "", "Outlook", "outlook_token", true, map[string]string{
		"mailboxes": "first@outlook.com----ignored-password----client----old-refresh\nsecond@hotmail.com--------client----other-refresh", "protocol": "graph",
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := svc.CreateMailbox(ctx, provider.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateMailbox(ctx, provider.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.Address != "first@outlook.com" || second.Address != "second@hotmail.com" {
		t.Fatalf("pool selection: %s %s", first.Address, second.Address)
	}
	if _, err := svc.CreateMailbox(ctx, provider.ID, "", ""); err == nil {
		t.Fatal("exhausted pool should fail")
	}
	for range 2 {
		if _, err := svc.Messages(ctx, first.ID); err == nil {
			t.Fatal("upstream fetch failure should surface")
		}
	}
	saved, err := repo.Mailbox(ctx, first.ID)
	if err != nil || saved.Credentials["refresh_token"] != "new-refresh" || !strings.Contains(saved.LastError, "503") {
		t.Fatalf("rotation or error not saved: %+v %v", saved, err)
	}
	provider.Enabled = false
	repo.SaveMailProvider(ctx, provider)
	if _, err := svc.Messages(ctx, first.ID); err == nil {
		t.Fatal("disabled provider should not fetch mail")
	}
}
