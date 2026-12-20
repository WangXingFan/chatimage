package mailbox

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func OutlookCredentials(text string) ([]map[string]string, error) {
	result := []map[string]string{}
	seen := map[string]bool{}
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "----", 4)
		if len(parts) != 4 {
			return nil, fmt.Errorf("第 %d 行应为 email----password----client_id----refresh_token", index+1)
		}
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if !ValidAddress(parts[0]) || parts[2] == "" || parts[3] == "" {
			return nil, fmt.Errorf("第 %d 行邮箱地址、client_id 或 refresh_token 无效", index+1)
		}
		if !seen[strings.ToLower(parts[0])] {
			// The historical password column is accepted but never used or retained.
			result = append(result, map[string]string{"email": parts[0], "client_id": parts[2], "refresh_token": parts[3]})
			seen[strings.ToLower(parts[0])] = true
		}
	}
	if len(result) == 0 {
		return nil, errors.New("请导入至少一个 Outlook 邮箱凭证")
	}
	return result, nil
}

func (c *Client) outlookToken(ctx context.Context, inbox *Inbox, scope string) (string, error) {
	data, err := c.requestURL(ctx, "POST", "https://login.microsoftonline.com/common/oauth2/v2.0/token", nil, nil, url.Values{
		"client_id": {inbox.Credentials["client_id"]}, "refresh_token": {inbox.Credentials["refresh_token"]},
		"grant_type": {"refresh_token"}, "scope": {"offline_access " + scope},
	})
	if err != nil {
		return "", err
	}
	values := obj(data)
	if refresh := str(values, "refresh_token"); refresh != "" {
		inbox.Credentials["refresh_token"] = refresh
	}
	token := str(values, "access_token")
	if token == "" {
		return "", errors.New("Outlook 未返回 access_token")
	}
	return token, nil
}

func (c *Client) outlookMessages(ctx context.Context, inbox *Inbox) ([]Message, error) {
	protocol := c.Config["protocol"]
	var graphErr error
	if protocol != "imap" {
		var token string
		token, graphErr = c.outlookToken(ctx, inbox, "https://graph.microsoft.com/Mail.Read")
		if graphErr == nil {
			var data any
			data, graphErr = c.requestURL(ctx, "GET", "https://graph.microsoft.com/v1.0/me/messages", bearer(token), url.Values{
				"$top": {"20"}, "$orderby": {"receivedDateTime desc"}, "$select": {"id,subject,from,toRecipients,body,receivedDateTime"},
			}, nil)
			if graphErr == nil {
				result := []Message{}
				for _, row := range items(data) {
					message, _ := normalize(row)
					result = append(result, message)
				}
				return result, nil
			}
		}
		if protocol == "graph" {
			return nil, graphErr
		}
	}
	token, err := c.outlookToken(ctx, inbox, "https://outlook.office.com/IMAP.AccessAsUser.All")
	if err == nil {
		var result []Message
		result, err = c.imapMessages(ctx, inbox.Address, token)
		if err == nil {
			return result, nil
		}
	}
	if graphErr != nil {
		return nil, fmt.Errorf("Graph: %v；IMAP: %w", graphErr, err)
	}
	return nil, err
}

// XOAUTH2 is Microsoft's IMAP SASL mechanism (distinct from OAUTHBEARER).
type xoauth2 struct{ username, token string }

func (x xoauth2) Start() (string, []byte, error) {
	return "XOAUTH2", []byte("user=" + x.username + "\x01auth=Bearer " + x.token + "\x01\x01"), nil
}
func (x xoauth2) Next([]byte) ([]byte, error) { return []byte{}, nil }

func (c *Client) imapMessages(ctx context.Context, address, token string) ([]Message, error) {
	host := c.Config["imap_host"]
	if host == "" {
		host = "outlook.office365.com:993"
	}
	if !strings.Contains(host, ":") {
		host = net.JoinHostPort(host, "993")
	}
	conn, err := (&tls.Dialer{NetDialer: &net.Dialer{Timeout: 15 * time.Second}}).DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("IMAP 连接失败: %w", err)
	}
	defer conn.Close()
	deadline := time.Now().Add(25 * time.Second)
	if value, ok := ctx.Deadline(); ok && value.Before(deadline) {
		deadline = value
	}
	conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	return readIMAP(conn, address, token)
}

func readIMAP(conn net.Conn, address, token string) ([]Message, error) {
	client := imapclient.New(conn, nil)
	defer client.Close()
	if err := client.Authenticate(xoauth2{address, token}); err != nil {
		return nil, fmt.Errorf("IMAP 认证失败: %w", err)
	}
	selected, err := client.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return nil, err
	}
	result := []Message{}
	if selected.NumMessages == 0 {
		return result, nil
	}
	start := uint32(1)
	if selected.NumMessages > 20 {
		start = selected.NumMessages - 19
	}
	var sequence imap.SeqSet
	sequence.AddRange(start, selected.NumMessages)
	section := &imap.FetchItemBodySection{Peek: true, Partial: &imap.SectionPartial{Offset: 0, Size: 1 << 20}}
	rows, err := client.Fetch(sequence, &imap.FetchOptions{UID: true, InternalDate: true, BodySection: []*imap.FetchItemBodySection{section}}).Collect()
	if err != nil {
		return nil, err
	}
	for index := len(rows) - 1; index >= 0; index-- {
		row := rows[index]
		message, _, err := parseRaw(row.FindBodySection(section))
		if err != nil {
			return nil, fmt.Errorf("IMAP 邮件 %d 解析失败: %w", row.UID, err)
		}
		message.ID = strconv.FormatUint(uint64(row.UID), 10)
		if message.ReceivedAt.IsZero() {
			message.ReceivedAt = row.InternalDate
		}
		result = append(result, message)
	}
	return result, nil
}
