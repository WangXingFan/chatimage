package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdatePreservesDefaultsAndRejectsInvalidSettings(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Update(map[string]any{"global_system_prompt": "hello"}); err != nil {
		t.Fatal(err)
	}
	if cfg.Image.RetentionDays != 30 || cfg.Account.RefreshIntervalMinute != 5 || cfg.Image.PollTimeoutSeconds != 300 {
		t.Fatal("保存无关设置后默认值发生变化")
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, update := range []map[string]any{
		{"image_retention_days": -1},
		{"refresh_account_interval_minute": -1},
		{"image_storage": map[string]any{"mode": "webdav", "enabled": false}},
	} {
		if _, err := cfg.Update(update); err == nil {
			t.Fatal("接受了无效设置")
		}
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Fatal("校验失败时修改了配置文件")
	}
	if _, err := cfg.Update(map[string]any{"refresh_account_interval_minute": 0, "image_retention_days": 0}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.Account.RefreshIntervalMinute != 0 || reloaded.Image.RetentionDays != 0 {
		t.Fatalf("关闭刷新和清理后重载配置失败: %v", err)
	}
}

func TestValidateBind(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "0.0.0.0", "::1", "::", "fe80::1%eth0", "localhost"} {
		if err := validateBind(value); err != nil {
			t.Errorf("validateBind(%q) = %v", value, err)
		}
	}
	for _, value := range []string{"127.0.0.1:8080", "localhost:3000", "[::1]", "1.2.3.4/24", "127.0.0.1 192.168.1.1"} {
		if err := validateBind(value); err == nil {
			t.Errorf("validateBind(%q) = nil, want error", value)
		}
	}
}

func TestLoadBind(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	t.Setenv("PORT", "3999")
	path := filepath.Join(t.TempDir(), "config.yaml")

	t.Setenv("BIND_ADDR", " 127.0.0.1 ")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "127.0.0.1" || cfg.Port != "3999" {
		t.Fatalf("Bind = %q, Port = %q", cfg.Bind, cfg.Port)
	}

	t.Setenv("BIND_ADDR", "127.0.0.1:8080")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "PORT") {
		t.Fatalf("Load error = %v, want hint about PORT", err)
	}
}
