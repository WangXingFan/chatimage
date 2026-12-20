package mailbox

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type rewriteTransport struct{ target *url.URL }

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(clone)
}

func TestProviderCreateAndReceive(t *testing.T) {
	for _, kind := range []string{"cloudflare_temp_email", "cloudmail_gen", "moemail", "inbucket", "duckmail", "gptmail", "tempmail_lol", "mail_cx", "yyds_mail", "ddg_mail"} {
		t.Run(kind, func(t *testing.T) {
			calls := map[string]int{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls[r.URL.Path]++
				w.Header().Set("Content-Type", "application/json")
				row := object{"id": "m1", "subject": "验证码 123456", "from": "sender@example.org", "text": "message body", "date": "2026-12-20T10:00:00Z", "to": "demo@example.org"}
				var response any
				switch r.URL.Path {
				case "/admin/new_address":
					if r.Header.Get("x-admin-auth") != "admin-secret" {
						t.Error("missing Cloudflare admin credential")
					}
					response = object{"address": "demo@example.org", "jwt": "mail-token"}
				case "/api/public/genToken":
					response = object{"code": 200, "data": object{"token": "cloud-token"}}
				case "/api/public/addUser":
					if r.Header.Get("Authorization") != "cloud-token" {
						t.Error("wrong CloudMailGen authorization")
					}
					response = object{"code": 200}
				case "/api/public/emailList":
					response = object{"code": 200, "data": []object{row}}
				case "/api/emails/generate":
					if r.Header.Get("X-API-Key") != "api-secret" {
						t.Error("missing MoEmail key")
					}
					response = object{"email": "demo@example.org", "id": "box1"}
				case "/api/emails/box1":
					response = object{"messages": []object{{"id": "m1"}}}
				case "/api/emails/box1/m1":
					response = object{"message": row}
				case "/accounts":
					if kind == "duckmail" {
						if r.Header.Get("Authorization") != "Bearer api-secret" {
							t.Error("wrong DuckMail creation key")
						}
						response = object{"id": "box1"}
					} else {
						response = object{"success": true, "data": object{"address": "demo@example.org", "tempToken": "mail-token"}}
					}
				case "/token":
					response = object{"token": "mail-token"}
				case "/messages":
					if r.Header.Get("Authorization") != "Bearer mail-token" {
						t.Error("wrong inbox token")
					}
					response = object{"hydra:member": []object{{"id": "m1"}}}
				case "/messages/m1":
					response = row
				case "/api/generate-email":
					response = object{"data": object{"email": "demo@example.org"}}
				case "/api/emails":
					if r.URL.Query().Get("email") != "demo@example.org" {
						t.Error("missing GptMail address")
					}
					response = object{"data": []object{{"id": "m1"}}}
				case "/api/email/m1":
					response = object{"data": row}
				case "/api/v1/mailbox/demo":
					response = []object{{"id": "m1"}}
				case "/api/v1/mailbox/demo/m1":
					row["body"] = object{"text": "message body"}
					row["header"] = object{"To": []string{"demo@example.org"}}
					response = row
				case "/inbox/create":
					response = object{"address": "demo@example.org", "token": "mail-token"}
				case "/inbox":
					if r.URL.Query().Get("token") != "mail-token" {
						t.Error("missing TempMail token")
					}
					response = object{"emails": []object{row}}
				case "/v1/inbox/demo@example.org":
					if r.Header.Get("X-Client-ID") == "" {
						t.Error("missing Mail.cx client id")
					}
					response = object{"emails": []object{{"id": "m1", "to": "demo@example.org", "subject": "验证码 123456", "from_email": "sender@example.org", "created_at": "2026-12-20T10:00:00Z"}}}
				case "/v1/email/m1":
					response = object{"id": "m1", "to": "demo@example.org", "subject": "验证码 123456", "from": "sender@example.org", "text_body": "message body", "html_body": "<p>message body</p>", "created_at": "2026-12-20T10:00:00Z"}
				case "/api/email/addresses":
					if r.Header.Get("Authorization") != "Bearer ddg-secret" {
						t.Error("missing DDG token")
					}
					response = object{"address": "demo"}
				case "/api/mails":
					if kind == "ddg_mail" {
						row["to"] = "demo@duck.com"
					}
					response = object{"results": []object{{"id": "unrelated", "to": "other@example.org", "subject": "654321"}, row}}
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()
			target, _ := url.Parse(server.URL)
			client := &Client{Kind: kind, Config: map[string]string{
				"api_base": server.URL, "api_key": "api-secret", "admin_password": "admin-secret", "admin_email": "admin@example.org", "domain": "example.org", "default_domain": "example.org", "ddg_token": "ddg-secret", "cf_inbox_jwt": "mail-token", "cf_messages_path": "/api/mails", "random_subdomain": "false",
			}, HTTP: &http.Client{Transport: rewriteTransport{target}}}
			inbox, err := client.Create(context.Background(), "demo", "")
			if err != nil {
				t.Fatal(err)
			}
			messages, err := client.Messages(context.Background(), &inbox)
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 || messages[0].Code != "123456" || messages[0].Text != "message body" {
				t.Fatalf("unexpected messages: %+v", messages)
			}
			if len(calls) == 0 {
				t.Fatal("no provider request sent")
			}
		})
	}
}

func TestOutlookRefreshAndGraph(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/common/oauth2/v2.0/token":
			r.ParseForm()
			if r.Form.Get("refresh_token") != "old-refresh" || r.Form.Get("client_id") != "client" {
				t.Error("wrong refresh credentials")
			}
			io.WriteString(w, `{"access_token":"access","refresh_token":"rotated-refresh"}`)
		case "/v1.0/me/messages":
			if r.Header.Get("Authorization") != "Bearer access" {
				t.Error("wrong Graph token")
			}
			io.WriteString(w, `{"value":[{"id":"m1","subject":"验证","body":{"contentType":"html","content":"<p>验证码 123456</p>"}}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	target, _ := url.Parse(server.URL)
	client := &Client{Kind: "outlook_token", Config: map[string]string{"protocol": "graph"}, HTTP: &http.Client{Transport: rewriteTransport{target}}}
	inbox := Inbox{Address: "demo@outlook.com", Credentials: map[string]string{"client_id": "client", "refresh_token": "old-refresh"}}
	messages, err := client.Messages(context.Background(), &inbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Code != "123456" || inbox.Credentials["refresh_token"] != "rotated-refresh" {
		t.Fatalf("messages=%+v credentials=%v", messages, inbox.Credentials)
	}
}

func TestRecipientMIMEAndCodeBoundaries(t *testing.T) {
	raw := "From: sender@example.org\r\nTo: Demo <demo@duck.com>\r\nSubject: =?UTF-8?B?6aqM6K+B56CB?=\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n<p>Code: 123456</p>"
	message, recipients := normalize(object{"raw": raw})
	if message.Subject != "验证码" || message.Code != "123456" || !matchesRecipient(recipients, "demo@duck.com", true) {
		t.Fatalf("MIME decode failed: %+v %s", message, recipients)
	}
	if matchesRecipient(recipients, "emo@duck.com", true) || matchesRecipient("", "demo@duck.com", true) {
		t.Fatal("recipient boundary not enforced")
	}
	if ExtractCode("1234567", "") != "" {
		t.Fatal("matched part of longer number")
	}
	if plainHTML(`<script>123456</script><p>Code &amp; text</p>`) != "Code & text" {
		t.Fatal("HTML content not stripped")
	}
}

func TestProviderErrorRedactsSecrets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		io.WriteString(w, `invalid token private-token admin-secret`)
	}))
	defer server.Close()
	client := &Client{Kind: "tempmail_lol", Config: map[string]string{"api_base": server.URL, "admin_password": "admin-secret"}, HTTP: server.Client()}
	inbox := Inbox{Address: "demo@example.org", Credentials: map[string]string{"token": "private-token"}}
	_, err := client.Messages(context.Background(), &inbox)
	if err == nil || strings.Contains(err.Error(), "private-token") || strings.Contains(err.Error(), "admin-secret") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("unexpected error: %v", err)
	}
}
