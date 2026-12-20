// Package mailbox adapts the mail services supported by the former Python version.
package mailbox

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
)

type Field struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Required bool   `json:"required"`
	Default  string `json:"default,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

type ProviderType struct {
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Existing bool    `json:"existing"`
	Fields   []Field `json:"fields"`
}

var Types = []ProviderType{
	{"cloudflare_temp_email", "CloudflareTempMail", true, []Field{
		{"api_base", "服务地址", "url", true, "", "Cloudflare 临时邮箱服务地址"},
		{"admin_password", "管理员密码", "secret", true, "", ""},
		{"domain", "域名", "text", true, "", "多个域名以逗号或换行分隔"},
	}},
	{"cloudmail_gen", "CloudMailGen", true, []Field{
		{"api_base", "服务地址", "url", true, "", ""},
		{"admin_email", "管理员邮箱", "email", true, "", ""},
		{"admin_password", "管理员密码", "secret", true, "", ""},
		{"domain", "域名", "text", true, "", "多个域名以逗号或换行分隔"},
		{"subdomain", "子域名", "text", false, "", "选填，多个以逗号分隔"},
		{"email_prefix", "邮箱前缀", "text", false, "", ""},
	}},
	{"moemail", "MoEmail", false, []Field{
		{"api_base", "服务地址", "url", true, "", ""},
		{"api_key", "API Key", "secret", true, "", ""},
		{"domain", "域名", "text", false, "", "留空使用服务默认域名"},
		{"expiry_time", "有效期（毫秒）", "number", false, "0", "0 表示使用服务默认值"},
	}},
	{"inbucket", "Inbucket", true, []Field{
		{"api_base", "服务地址", "url", true, "", ""},
		{"domain", "域名", "text", true, "", "多个域名以逗号或换行分隔"},
		{"random_subdomain", "随机子域名", "bool", false, "true", "域名需要配置泛域名收件"},
	}},
	{"duckmail", "DuckMail", false, []Field{
		{"api_base", "服务地址", "url", true, "https://api.duckmail.sbs", ""},
		{"api_key", "API Key", "secret", true, "", ""},
		{"default_domain", "域名", "text", true, "duckmail.sbs", ""},
	}},
	{"gptmail", "GptMail", true, []Field{
		{"api_base", "服务地址", "url", true, "https://mail.chatgpt.org.uk", ""},
		{"api_key", "API Key", "secret", true, "", ""},
		{"default_domain", "域名", "text", false, "", "留空使用服务默认域名"},
	}},
	{"tempmail_lol", "TempMail.lol", false, []Field{
		{"api_base", "服务地址", "url", true, "https://api.tempmail.lol/v2", ""},
		{"api_key", "API Key", "secret", false, "", ""},
		{"domain", "域名", "text", false, "", "支持 *.example.com；留空使用默认域名"},
	}},
	{"mail_cx", "Mail.cx", false, []Field{
		{"api_base", "服务地址", "url", true, "https://mail.cx", ""},
		{"domain", "域名", "text", false, "ddker.com", "留空使用 ddker.com"},
	}},
	{"yyds_mail", "YYDSMail", false, []Field{
		{"api_base", "服务地址", "url", true, "https://maliapi.215.im/v1", ""},
		{"api_key", "API Key", "secret", true, "", ""},
		{"domain", "域名", "text", false, "", ""},
		{"subdomain", "子域名", "text", false, "", ""},
		{"wildcard", "泛域名邮箱", "bool", false, "false", ""},
	}},
	{"ddg_mail", "DuckDuckGo 转发", false, []Field{
		{"ddg_token", "DuckDuckGo Token", "secret", true, "", "DuckDuckGo Email Protection 凭证"},
		{"api_base", "收件服务地址", "url", true, "", "别名转发目标的 Cloudflare 临时邮箱服务"},
		{"cf_inbox_jwt", "收件箱 JWT", "secret", true, "", "固定转发目标收件箱的 JWT"},
		{"cf_messages_path", "收信路径", "text", false, "/api/mails", ""},
		{"cf_api_key", "收件服务 API Key", "secret", false, "", "选填，使用 X-API-Key 请求头"},
	}},
	{"outlook_token", "Outlook / Hotmail", true, []Field{
		{"mailboxes", "邮箱凭证", "secret-area", true, "", "每行 email----password----client_id----refresh_token；密码可留空"},
		{"protocol", "收信协议", "protocol", false, "auto", "auto 优先 Graph，失败后尝试 IMAP"},
		{"imap_host", "IMAP 主机", "text", false, "outlook.office365.com:993", "IMAP 直连，不经过 HTTP 代理"},
	}},
}

func Type(name string) (ProviderType, bool) {
	for _, item := range Types {
		if item.Type == name {
			return item, true
		}
	}
	return ProviderType{}, false
}

func IsSecret(field Field) bool { return strings.HasPrefix(field.Kind, "secret") }

func Validate(kind string, values map[string]string) error {
	definition, ok := Type(kind)
	if !ok {
		return errors.New("不支持的邮箱服务类型")
	}
	for _, field := range definition.Fields {
		value := strings.TrimSpace(values[field.Key])
		if value == "" {
			value = field.Default
		}
		values[field.Key] = value
		if field.Required && value == "" {
			return fmt.Errorf("请填写%s", field.Label)
		}
		if field.Kind == "url" && value != "" {
			parsed, err := url.Parse(value)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
				return fmt.Errorf("%s应为不含账号、参数的 HTTP / HTTPS 地址", field.Label)
			}
		}
		if field.Kind == "number" && value != "" {
			if number, err := strconv.ParseInt(value, 10, 64); err != nil || number < 0 {
				return fmt.Errorf("%s应为非负整数", field.Label)
			}
		}
		if field.Kind == "bool" && value != "true" && value != "false" {
			return fmt.Errorf("%s应为 true 或 false", field.Label)
		}
	}
	if kind == "outlook_token" {
		if _, err := OutlookCredentials(values["mailboxes"]); err != nil {
			return err
		}
		if p := values["protocol"]; p != "auto" && p != "graph" && p != "imap" {
			return errors.New("收信协议仅支持 auto / graph / imap")
		}
	}
	if kind == "ddg_mail" && !strings.HasPrefix(values["cf_messages_path"], "/") {
		return errors.New("收信路径必须以 / 开头")
	}
	return nil
}

func ValidAddress(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && address.Address == value && !strings.ContainsAny(value, "\r\n\x00\x01")
}
