package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WangXingFan/chatimage/internal/config"
	"github.com/WangXingFan/chatimage/internal/repository"
	"github.com/WangXingFan/chatimage/internal/sentinel"
)

func TestSentinelTokens(t *testing.T) {
	config := sentinel.DefaultBrowserConfig
	requirements, err := config.RequirementsToken()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(requirements, "gAAAAAC") || !strings.HasSuffix(requirements, "~S") {
		t.Fatalf("unexpected requirements prefix: %s", requirements)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(requirements, "gAAAAAC"), "~S"))
	if err != nil {
		t.Fatal(err)
	}
	var fields []any
	if err := json.Unmarshal(decoded, &fields); err != nil || len(fields) != 25 {
		t.Fatalf("unexpected requirements payload: len=%d err=%v", len(fields), err)
	}

	proof, err := config.ProofToken("seed", "069fba")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(proof, "gAAAAAB") || !strings.HasSuffix(proof, "~S") {
		t.Fatalf("unexpected proof token: %s", proof)
	}
	payload := strings.TrimSuffix(strings.TrimPrefix(proof, "gAAAAAB"), "~S")
	if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
		t.Fatal(err)
	}
	hash := uint32(2166136261)
	for _, char := range "seed" + payload {
		hash ^= uint32(char)
		hash *= 16777619
	}
	hash ^= hash >> 16
	hash *= 2246822507
	hash ^= hash >> 13
	hash *= 3266489909
	hash ^= hash >> 16
	if hex := fmt.Sprintf("%08x", hash); hex[:6] > "069fba" {
		t.Fatalf("proof does not meet difficulty: %s", hex)
	}
}

func registerTestJWT(email, accountID string) string {
	claims := map[string]any{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_plan_type":  "free",
			"chatgpt_account_id": accountID,
			"chatgpt_user_id":    "user-1",
		},
		"https://api.openai.com/profile": map[string]any{"email": email},
		"exp":                            time.Now().Add(30 * 24 * time.Hour).Unix(),
		"iat":                            time.Now().Unix(),
	}
	payload, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestRegisterServiceMockFlow(t *testing.T) {
	ctx := context.Background()
	repo, err := repository.Open("sqlite:///" + filepath.ToSlash(filepath.Join(t.TempDir(), "register.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	mailServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/admin/new_address":
			io.WriteString(w, `{"address":"demo@example.org","jwt":"inbox-token"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/mails":
			if r.Header.Get("Authorization") != "Bearer inbox-token" {
				t.Errorf("inbox token not sent: %q", r.Header.Get("Authorization"))
			}
			io.WriteString(w, `{"results":[{"id":"msg-1","subject":"Your code 123456","text":"Hello"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mailServer.Close()

	var flowMu sync.Mutex
	flows := []string{}
	sentinelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost || r.URL.Path != "/backend-api/sentinel/req" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Flow string `json:"flow"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		flowMu.Lock()
		flows = append(flows, body.Flow)
		flowMu.Unlock()
		io.WriteString(w, `{"token":"challenge-token","proofofwork":{"required":true,"seed":"seed","difficulty":"069fba"}}`)
	}))
	defer sentinelServer.Close()

	accessToken := registerTestJWT("demo@example.org", "acct-1")
	authServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/accounts/authorize":
			if r.URL.Query().Get("login_hint") != "demo@example.org" {
				t.Errorf("unexpected login_hint: %q", r.URL.Query().Get("login_hint"))
			}
			if cookie, err := r.Cookie("oai-did"); err != nil || cookie.Value == "" {
				t.Errorf("missing oai-did cookie: %v", err)
			}
			io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/user/register":
			if r.Header.Get("openai-sentinel-token") == "" {
				t.Error("register missing sentinel token")
			}
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["username"] != "demo@example.org" || body["password"] == "" {
				t.Errorf("unexpected register body: %v", body)
			}
			io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/accounts/email-otp/send":
			io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/email-otp/validate":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "123456" {
				t.Errorf("unexpected otp code: %q", body["code"])
			}
			io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/create_account":
			if r.Header.Get("openai-sentinel-token") == "" {
				t.Error("create_account missing sentinel token")
			}
			io.WriteString(w, `{"continue_url":"https://platform.example/auth/callback?code=oauth-code"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts/oauth/token":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["code"] != "oauth-code" || body["code_verifier"] == "" || body["grant_type"] != "authorization_code" {
				t.Errorf("unexpected token exchange: %v", body)
			}
			json.NewEncoder(w).Encode(map[string]string{"access_token": accessToken, "refresh_token": "rt", "id_token": "idt"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer authServer.Close()

	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("ChatGPT-Account-ID") != "acct-1" {
			t.Errorf("missing account header: %q", r.Header.Get("ChatGPT-Account-ID"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/backend-api/conversation/init":
			io.WriteString(w, `{"limits_progress":[{"feature_name":"image_gen","remaining":5}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/backend-api/accounts/check/v4-2023-04-27":
			io.WriteString(w, `{"accounts":{"acct-1":{"account":{"account_id":"acct-1","plan_type":"free"},"entitlement":{"has_active_subscription":false}}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer backendServer.Close()

	proxySvc := NewProxyService(&config.Config{})
	mailSvc := NewMailService(repo, proxySvc)
	provider, err := mailSvc.SaveProvider(ctx, "", "mock", "cloudflare_temp_email", true, map[string]string{
		"api_base": mailServer.URL, "admin_password": "secret", "domain": "example.org",
	})
	if err != nil {
		t.Fatal(err)
	}
	accountSvc := NewAccountService(repo, proxySvc).WithUpstreamBaseURLs(backendServer.URL, authServer.URL)
	svc := NewRegisterService(mailSvc, accountSvc, proxySvc, filepath.Join(t.TempDir(), "register.json"))
	svc.endpoints = registerEndpoints{Auth: authServer.URL, Platform: "https://platform.example", Sentinel: sentinelServer.URL}
	svc.codeInterval = 10 * time.Millisecond
	svc.codeTimeout = 2 * time.Second
	if _, err := svc.Update(RegisterConfig{ProviderID: provider.ID, Total: 1, Threads: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()

	deadline := time.Now().Add(5 * time.Second)
	snapshot := svc.Snapshot()
	for snapshot.Running {
		if time.Now().After(deadline) {
			t.Fatalf("register timed out: %#v logs=%v", snapshot.Stats, snapshot.Logs)
		}
		time.Sleep(10 * time.Millisecond)
		snapshot = svc.Snapshot()
	}
	if snapshot.Stats.Success != 1 || snapshot.Stats.Fail != 0 {
		t.Fatalf("unexpected stats: %#v logs=%v", snapshot.Stats, snapshot.Logs)
	}
	saved, err := repo.AccountByEmail(ctx, "demo@example.org")
	if err != nil {
		t.Fatal(err)
	}
	if saved.RefreshToken != "rt" || saved.Type != "free" || saved.AccountID != "acct-1" {
		t.Fatalf("unexpected saved account: %#v", saved)
	}
	flowMu.Lock()
	defer flowMu.Unlock()
	hasCreate := false
	hasAccount := false
	for _, flow := range flows {
		hasCreate = hasCreate || flow == "username_password_create"
		hasAccount = hasAccount || flow == "oauth_create_account"
	}
	if !hasCreate || !hasAccount {
		t.Fatalf("missing sentinel flows: %v", flows)
	}
}

func TestRegisterConfigInterval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "register.json")
	svc := NewRegisterService(nil, nil, nil, path)
	if svc.Snapshot().IntervalSecs != 0 {
		t.Fatalf("expected interval to default to 0, got %d", svc.Snapshot().IntervalSecs)
	}
	if _, err := svc.Update(RegisterConfig{ProviderID: "p", Total: 2, Threads: 1, IntervalSecs: -1}); err == nil {
		t.Fatal("expected negative interval to be rejected")
	}
	if _, err := svc.Update(RegisterConfig{ProviderID: "p", Total: 2, Threads: 1, IntervalSecs: registerMaxInterval + 1}); err == nil {
		t.Fatal("expected oversized interval to be rejected")
	}
	snapshot, err := svc.Update(RegisterConfig{ProviderID: "p", Total: 2, Threads: 1, IntervalSecs: 45})
	if err != nil || snapshot.IntervalSecs != 45 {
		t.Fatalf("unexpected update result: interval=%d err=%v", snapshot.IntervalSecs, err)
	}
	reloaded := NewRegisterService(nil, nil, nil, path)
	if reloaded.Snapshot().IntervalSecs != 45 {
		t.Fatalf("expected interval to persist, got %d", reloaded.Snapshot().IntervalSecs)
	}
}

func TestDispatchRegisterJobsInterval(t *testing.T) {
	const interval = 30 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	jobs := make(chan int)
	go dispatchRegisterJobs(ctx, 3, interval, jobs)
	var times []time.Time
	var indexes []int
	for index := range jobs {
		indexes = append(indexes, index)
		times = append(times, time.Now())
	}
	if len(indexes) != 3 || indexes[0] != 1 || indexes[1] != 2 || indexes[2] != 3 {
		t.Fatalf("unexpected job order: %v", indexes)
	}
	if elapsed := times[2].Sub(times[0]); elapsed < 2*interval-5*time.Millisecond {
		t.Fatalf("jobs dispatched too quickly: first-to-last %v", elapsed)
	}
}

func TestDispatchRegisterJobsWithoutInterval(t *testing.T) {
	ctx := context.Background()
	jobs := make(chan int)
	go dispatchRegisterJobs(ctx, 4, 0, jobs)
	started := time.Now()
	count := 0
	for range jobs {
		count++
	}
	if count != 4 {
		t.Fatalf("expected 4 jobs, got %d", count)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("jobs without interval were delayed: %v", elapsed)
	}
}

func TestDispatchRegisterJobsStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	jobs := make(chan int)
	go dispatchRegisterJobs(ctx, 3, time.Hour, jobs)
	if index := <-jobs; index != 1 {
		t.Fatalf("expected first job, got %d", index)
	}
	cancel()
	done := make(chan struct{})
	go func() {
		for range jobs {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatcher did not stop after cancellation")
	}
}
