package mailbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Client struct {
	Kind   string
	Config map[string]string
	HTTP   *http.Client
}

type Inbox struct {
	Address     string
	Credentials map[string]string
}

type object = map[string]any

func obj(value any) object {
	result, _ := value.(map[string]any)
	return result
}

func str(values object, keys ...string) string {
	for _, key := range keys {
		switch value := values[key].(type) {
		case string:
			if value != "" {
				return value
			}
		case json.Number:
			return value.String()
		case float64:
			return strconv.FormatFloat(value, 'f', -1, 64)
		}
	}
	return ""
}

func items(value any) []object {
	switch data := value.(type) {
	case []any:
		result := []object{}
		for _, item := range data {
			if item := obj(item); item != nil {
				result = append(result, item)
			}
		}
		return result
	case map[string]any:
		for _, key := range []string{"results", "hydra:member", "member", "messages", "emails", "items", "value", "data"} {
			if data[key] != nil {
				return items(data[key])
			}
		}
	}
	return []object{}
}

func unwrap(value any) any {
	if data := obj(value); data != nil && data["data"] != nil {
		return data["data"]
	}
	return value
}

func (c *Client) request(ctx context.Context, method, path string, headers map[string]string, query url.Values, payload any) (any, error) {
	return c.requestURL(ctx, method, strings.TrimRight(c.Config["api_base"], "/")+path, headers, query, payload)
}

func (c *Client) requestURL(ctx context.Context, method, target string, headers map[string]string, query url.Values, payload any) (any, error) {
	var body io.Reader
	contentType := "application/json"
	if form, ok := payload.(url.Values); ok {
		body = strings.NewReader(form.Encode())
		contentType = "application/x-www-form-urlencoded"
	} else if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("%s 请求地址无效", c.Kind)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		if value != "" {
			req.Header.Set(key, value)
		}
	}
	response, err := c.HTTP.Do(req)
	if err != nil {
		// url.Error includes query tokens. Report the underlying cause only.
		var urlError *url.Error
		if errors.As(err, &urlError) {
			err = urlError.Err
		}
		return nil, fmt.Errorf("%s %s %s: %w", c.Kind, method, req.URL.Path, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 8<<20+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 8<<20 {
		return nil, errors.New("邮箱服务响应超过 8 MB")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, c.responseError(method, req.URL.Path, response.StatusCode, data, headers, payload, query)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return object{}, nil
	}
	var result any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("%s %s 返回的不是 JSON", c.Kind, req.URL.Path)
	}
	if values := obj(result); values != nil {
		code := str(values, "code")
		if values["success"] == false || (code != "" && code != "200" && code != "0") || values["error"] != nil && values["error"] != false && values["error"] != "" {
			return nil, c.responseError(method, req.URL.Path, response.StatusCode, data, headers, payload, query)
		}
	}
	return result, nil
}

func (c *Client) responseError(method, path string, status int, data []byte, headers map[string]string, payload any, query url.Values) error {
	detail := string(data)
	secrets := []string{}
	for key, value := range c.Config {
		if strings.Contains(key, "password") || strings.Contains(key, "token") || strings.Contains(key, "key") || key == "cf_inbox_jwt" || key == "mailboxes" {
			secrets = append(secrets, value)
		}
	}
	for _, value := range headers {
		secrets = append(secrets, value, strings.TrimPrefix(value, "Bearer "))
	}
	if form, ok := payload.(url.Values); ok {
		secrets = append(secrets, form.Get("refresh_token"))
	}
	for _, value := range query["token"] {
		secrets = append(secrets, value)
	}
	for _, value := range secrets {
		if value != "" {
			detail = strings.ReplaceAll(detail, value, "[已隐藏]")
		}
	}
	if len(detail) > 400 {
		detail = detail[:400]
	}
	return fmt.Errorf("%s %s %s HTTP %d: %s", c.Kind, method, path, status, detail)
}

func bearer(token string) map[string]string {
	if token == "" {
		return map[string]string{}
	}
	return map[string]string{"Authorization": "Bearer " + token}
}

func (c *Client) apiKey() map[string]string {
	return map[string]string{"X-API-Key": c.Config["api_key"]}
}

func choice(value string) string {
	values := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' || r == '，' })
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(values[time.Now().UnixNano()%int64(len(values))])
}

func randomName() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }

func (c *Client) Create(ctx context.Context, username, existing string) (Inbox, error) {
	inbox := Inbox{Credentials: map[string]string{}}
	if existing != "" && !ValidAddress(existing) {
		return inbox, errors.New("邮箱地址格式无效")
	}
	definition, ok := Type(c.Kind)
	if !ok {
		return inbox, errors.New("不支持的邮箱服务类型")
	}
	if existing != "" && !definition.Existing {
		return inbox, errors.New("此服务需要创建邮箱以获取收件凭证")
	}
	if username == "" {
		username = randomName()
	}
	if strings.ContainsAny(username, "@/\\\r\n\x00") {
		return inbox, errors.New("邮箱前缀不能包含 @、斜杠或换行")
	}
	domain := choice(c.Config["domain"])
	var data any
	var err error
	switch c.Kind {
	case "cloudflare_temp_email":
		path := "/admin/new_address"
		payload := object{"enablePrefix": true, "name": username, "domain": domain}
		if existing != "" {
			path, payload = "/admin/get_address", object{"address": existing}
		}
		data, err = c.request(ctx, "POST", path, map[string]string{"x-admin-auth": c.Config["admin_password"]}, nil, payload)
		inbox.Address = str(obj(data), "address")
		inbox.Credentials["token"] = str(obj(data), "jwt")
	case "cloudmail_gen":
		inbox.Address = existing
		if existing == "" {
			if sub := choice(c.Config["subdomain"]); sub != "" {
				domain = sub + "." + domain
			}
			inbox.Address = username + "@" + domain
			if prefix := c.Config["email_prefix"]; prefix != "" {
				inbox.Address = prefix + "_" + inbox.Address
			}
		}
		var token string
		token, err = c.cloudToken(ctx)
		inbox.Credentials["token"] = token
		if err == nil && existing == "" {
			_, err = c.request(ctx, "POST", "/api/public/addUser", map[string]string{"Authorization": token}, nil, object{"list": []object{{"email": inbox.Address}}})
		}
	case "moemail":
		expiry, _ := strconv.ParseInt(c.Config["expiry_time"], 10, 64)
		data, err = c.request(ctx, "POST", "/api/emails/generate", c.apiKey(), nil, object{"name": username, "domain": domain, "expiryTime": expiry})
		inbox.Address = str(obj(data), "email")
		inbox.Credentials["email_id"] = str(obj(data), "id", "email_id")
	case "inbucket":
		inbox.Address = existing
		if existing == "" {
			if c.Config["random_subdomain"] == "true" {
				domain = randomName()[:6] + "." + domain
			}
			inbox.Address = username + "@" + domain
		}
		inbox.Credentials["mailbox_name"] = strings.SplitN(inbox.Address, "@", 2)[0]
	case "duckmail":
		inbox.Address = username + "@" + c.Config["default_domain"]
		payload := object{"address": inbox.Address, "password": uuid.NewString()}
		_, err = c.request(ctx, "POST", "/accounts", bearer(c.Config["api_key"]), nil, payload)
		if err == nil {
			data, err = c.request(ctx, "POST", "/token", bearer(c.Config["api_key"]), nil, payload)
		}
		inbox.Credentials["token"] = str(obj(data), "token")
	case "gptmail":
		inbox.Address = existing
		if existing == "" {
			data, err = c.request(ctx, "POST", "/api/generate-email", c.apiKey(), nil, object{"prefix": username, "domain": c.Config["default_domain"]})
			inbox.Address = str(obj(unwrap(data)), "email")
		}
	case "tempmail_lol":
		payload := object{"prefix": username}
		if domain != "" {
			payload["domain"] = strings.Replace(domain, "*.", randomName()[:6]+".", 1)
		}
		data, err = c.request(ctx, "POST", "/inbox/create", bearer(c.Config["api_key"]), nil, payload)
		inbox.Address = str(obj(data), "address")
		inbox.Credentials["token"] = str(obj(data), "token")
	case "yyds_mail":
		payload := object{"localPart": username}
		for key, value := range map[string]string{"domain": domain, "subdomain": c.Config["subdomain"]} {
			if value != "" {
				payload[key] = value
			}
		}
		path := "/accounts"
		if c.Config["wildcard"] == "true" {
			path += "/wildcard"
		}
		data, err = c.request(ctx, "POST", path, c.apiKey(), nil, payload)
		inbox.Address = str(obj(unwrap(data)), "address", "email")
		inbox.Credentials["token"] = str(obj(unwrap(data)), "token", "temp_token", "tempToken", "access_token")
	case "ddg_mail":
		data, err = c.requestURL(ctx, "POST", "https://quack.duckduckgo.com/api/email/addresses", bearer(c.Config["ddg_token"]), nil, object{})
		inbox.Address = str(obj(data), "address")
		if inbox.Address != "" && !strings.Contains(inbox.Address, "@") {
			inbox.Address += "@duck.com"
		}
	case "mail_cx":
		if domain == "" {
			domain = "ddker.com"
		}
		inbox.Address = username + "@" + domain
		inbox.Credentials["token"] = "chatgpt2api-" + randomName()
	case "outlook_token":
		credentials, parseErr := OutlookCredentials(c.Config["mailboxes"])
		if parseErr != nil {
			return inbox, parseErr
		}
		for _, credential := range credentials {
			if existing == "" || strings.EqualFold(existing, credential["email"]) {
				inbox.Address, inbox.Credentials = credential["email"], credential
				break
			}
		}
		if inbox.Address == "" {
			return inbox, errors.New("该地址不在此服务的 Outlook 邮箱凭证中")
		}
	}
	if err != nil {
		return inbox, err
	}
	if !ValidAddress(inbox.Address) {
		return inbox, fmt.Errorf("%s 未返回有效邮箱地址", c.Kind)
	}
	if (c.Kind == "cloudflare_temp_email" || c.Kind == "duckmail" || c.Kind == "tempmail_lol" || c.Kind == "yyds_mail" || c.Kind == "mail_cx") && inbox.Credentials["token"] == "" || c.Kind == "moemail" && inbox.Credentials["email_id"] == "" {
		return inbox, fmt.Errorf("%s 未返回收件凭证", c.Kind)
	}
	return inbox, nil
}

func (c *Client) cloudToken(ctx context.Context) (string, error) {
	data, err := c.request(ctx, "POST", "/api/public/genToken", nil, nil, object{"email": c.Config["admin_email"], "password": c.Config["admin_password"]})
	if err != nil {
		return "", err
	}
	token := str(obj(unwrap(data)), "token")
	if token == "" {
		return "", errors.New("CloudMailGen 未返回 token")
	}
	return token, nil
}

func (c *Client) Messages(ctx context.Context, inbox *Inbox) ([]Message, error) {
	if c.Kind == "outlook_token" {
		return c.outlookMessages(ctx, inbox)
	}
	var data any
	var err error
	headers := c.apiKey()
	switch c.Kind {
	case "cloudflare_temp_email", "ddg_mail":
		path, token := "/api/mails", inbox.Credentials["token"]
		if c.Kind == "ddg_mail" {
			path, token = c.Config["cf_messages_path"], c.Config["cf_inbox_jwt"]
		}
		headers = bearer(token)
		headers["X-API-Key"] = c.Config["cf_api_key"]
		data, err = c.request(ctx, "GET", path, headers, url.Values{"limit": {"20"}, "offset": {"0"}}, nil)
	case "cloudmail_gen":
		token := inbox.Credentials["token"]
		if token == "" {
			token, err = c.cloudToken(ctx)
		}
		if err == nil {
			data, err = c.request(ctx, "POST", "/api/public/emailList", map[string]string{"Authorization": token}, nil, object{"toEmail": inbox.Address, "size": 20, "timeSort": "desc"})
			if err != nil && ctx.Err() == nil {
				// Refresh an expired service token once, as the former adapter did.
				token, err = c.cloudToken(ctx)
				if err == nil {
					data, err = c.request(ctx, "POST", "/api/public/emailList", map[string]string{"Authorization": token}, nil, object{"toEmail": inbox.Address, "size": 20, "timeSort": "desc"})
				}
			}
		}
		inbox.Credentials["token"] = token
	case "moemail":
		data, err = c.request(ctx, "GET", "/api/emails/"+url.PathEscape(inbox.Credentials["email_id"]), headers, nil, nil)
	case "inbucket":
		data, err = c.request(ctx, "GET", "/api/v1/mailbox/"+url.PathEscape(inbox.Credentials["mailbox_name"]), nil, nil, nil)
	case "duckmail", "yyds_mail":
		headers = bearer(inbox.Credentials["token"])
		data, err = c.request(ctx, "GET", "/messages", headers, url.Values{"address": {inbox.Address}, "page": {"1"}}, nil)
	case "gptmail":
		data, err = c.request(ctx, "GET", "/api/emails", headers, url.Values{"email": {inbox.Address}}, nil)
	case "tempmail_lol":
		data, err = c.request(ctx, "GET", "/inbox", bearer(c.Config["api_key"]), url.Values{"token": {inbox.Credentials["token"]}}, nil)
	case "mail_cx":
		headers = map[string]string{"X-Client-ID": inbox.Credentials["token"], "Origin": "https://mail.cx", "Referer": "https://mail.cx/"}
		data, err = c.request(ctx, "GET", "/v1/inbox/"+url.PathEscape(inbox.Address), headers, nil, nil)
	default:
		return nil, errors.New("不支持的邮箱服务类型")
	}
	if err != nil {
		return nil, err
	}
	rows := items(data)
	sort.SliceStable(rows, func(i, j int) bool { return messageTime(rows[i]).After(messageTime(rows[j])) })
	if len(rows) > 20 {
		rows = rows[:20]
	}
	result := []Message{}
	for _, row := range rows {
		id := strings.TrimPrefix(str(row, "id", "message_id", "_id", "@id"), "/messages/")
		path := ""
		if id != "" {
			switch c.Kind {
			case "moemail":
				path = "/api/emails/" + url.PathEscape(inbox.Credentials["email_id"]) + "/" + url.PathEscape(id)
			case "inbucket":
				path = "/api/v1/mailbox/" + url.PathEscape(inbox.Credentials["mailbox_name"]) + "/" + url.PathEscape(id)
			case "duckmail", "yyds_mail":
				path = "/messages/" + url.PathEscape(id)
			case "gptmail":
				path = "/api/email/" + url.PathEscape(id)
			case "mail_cx":
				path = "/v1/email/" + url.PathEscape(id)
			}
		}
		if path != "" {
			detail, detailErr := c.request(ctx, "GET", path, headers, nil, nil)
			if detailErr != nil {
				return nil, detailErr
			}
			values := obj(unwrap(detail))
			if nested := obj(values["message"]); nested != nil {
				values = nested
			}
			for key, value := range values {
				row[key] = value
			}
		}
		message, recipients := normalize(row)
		if !matchesRecipient(recipients, inbox.Address, c.Kind == "ddg_mail") {
			continue
		}
		result = append(result, message)
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].ReceivedAt.After(result[j].ReceivedAt) })
	return result, nil
}
