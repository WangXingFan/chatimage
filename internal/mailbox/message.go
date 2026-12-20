package mailbox

import (
	"bytes"
	"html"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	_ "github.com/emersion/go-message/charset"
	mailmessage "github.com/emersion/go-message/mail"
)

type Message struct {
	ID         string    `json:"id"`
	Subject    string    `json:"subject"`
	Sender     string    `json:"sender"`
	Text       string    `json:"text"`
	ReceivedAt time.Time `json:"received_at"`
	Code       string    `json:"code"`
}

var htmlTags = regexp.MustCompile(`(?s)<[^>]*>`)
var htmlHidden = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)\s*>`)
var codePattern = regexp.MustCompile(`(?:^|[^0-9])([0-9]{6})(?:[^0-9]|$)`)

func plainHTML(value string) string {
	return strings.TrimSpace(html.UnescapeString(htmlTags.ReplaceAllString(htmlHidden.ReplaceAllString(value, ""), " ")))
}

func ExtractCode(subject, text string) string {
	match := codePattern.FindStringSubmatch(subject + "\n" + text)
	if len(match) > 1 {
		return match[1]
	}
	return ""
}

func messageTime(row object) time.Time {
	value := str(row, "receivedDateTime", "createdAt", "created_at", "createTime", "receivedAt", "date", "timestamp")
	if number, err := strconv.ParseFloat(value, 64); err == nil {
		if number > 1e12 {
			number /= 1000
		}
		return time.Unix(int64(number), 0).UTC()
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC1123Z, time.RFC1123, time.RFC822Z, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func addressValue(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case map[string]any:
		if nested := value["emailAddress"]; nested != nil {
			return addressValue(nested)
		}
		return str(value, "address", "email", "name")
	case []any:
		values := []string{}
		for _, part := range value {
			values = append(values, addressValue(part))
		}
		return strings.Join(values, ", ")
	}
	return ""
}

func normalize(row object) (Message, string) {
	message := Message{ID: str(row, "id", "message_id", "_id", "messageId", "emailId"), Subject: str(row, "subject"), ReceivedAt: messageTime(row)}
	for _, key := range []string{"from", "sender", "from_address", "from_email", "sendEmail", "source"} {
		if message.Sender = addressValue(row[key]); message.Sender != "" {
			break
		}
	}
	recipients := ""
	for _, key := range []string{"to", "toEmail", "mailTo", "toRecipients", "recipient", "recipients"} {
		if value := addressValue(row[key]); value != "" {
			recipients += ", " + value
		}
	}
	if header := obj(row["header"]); header != nil {
		recipients += ", " + addressValue(header["To"])
	}
	message.Text = str(row, "text", "text_body", "text_content", "textContent", "content")
	htmlText := str(row, "html", "html_body", "html_content", "htmlContent")
	if values, ok := row["html"].([]any); ok {
		for _, value := range values {
			htmlText += addressValue(value)
		}
	}
	if body := obj(row["body"]); body != nil {
		if strings.EqualFold(str(body, "contentType"), "html") {
			htmlText = str(body, "content")
		} else {
			message.Text = str(body, "text", "content")
		}
		if value := str(body, "html"); value != "" {
			htmlText = value
		}
	}
	if raw := str(row, "raw"); raw != "" {
		if parsed, to, err := parseRaw([]byte(raw)); err == nil {
			if message.Subject == "" {
				message.Subject = parsed.Subject
			}
			if message.Sender == "" {
				message.Sender = parsed.Sender
			}
			if message.Text == "" {
				message.Text = parsed.Text
			}
			if message.ReceivedAt.IsZero() {
				message.ReceivedAt = parsed.ReceivedAt
			}
			recipients += ", " + to
		}
	}
	if message.Text == "" {
		message.Text = plainHTML(htmlText)
	} else if strings.Contains(message.Text, "<html") || strings.Contains(message.Text, "</") {
		message.Text = plainHTML(message.Text)
	}
	if message.ID == "" {
		message.ID = str(row, "token")
	}
	message.Code = ExtractCode(message.Subject, message.Text)
	return message, strings.Trim(recipients, ", ")
}

func matchesRecipient(recipients, target string, required bool) bool {
	if recipients == "" {
		return !required
	}
	// Compare complete addresses so one alias cannot read another alias's mail.
	parts := strings.FieldsFunc(strings.ToLower(recipients), func(r rune) bool {
		return r == ',' || r == ';' || r == '<' || r == '>' || r == ' ' || r == '\r' || r == '\n' || r == '"'
	})
	for _, part := range parts {
		if part == strings.ToLower(target) {
			return true
		}
	}
	return false
}

func parseRaw(raw []byte) (Message, string, error) {
	reader, err := mailmessage.CreateReader(bytes.NewReader(raw))
	if reader == nil {
		return Message{}, "", err
	}
	defer reader.Close()
	message := Message{ID: reader.Header.Get("Message-Id"), Sender: reader.Header.Get("From")}
	message.Subject, _ = reader.Header.Subject()
	message.ReceivedAt, _ = reader.Header.Date()
	htmlBody := ""
	for {
		part, partErr := reader.NextPart()
		if part == nil {
			if partErr != nil && partErr != io.EOF {
				return message, "", partErr
			}
			break
		}
		if header, ok := part.Header.(*mailmessage.InlineHeader); ok {
			contentType, _, _ := header.ContentType()
			data, err := io.ReadAll(io.LimitReader(part.Body, 1<<20))
			if err != nil {
				return message, "", err
			}
			if contentType == "text/html" {
				htmlBody += string(data)
			} else if contentType == "text/plain" {
				message.Text += string(data)
			}
		}
	}
	if message.Text == "" {
		message.Text = plainHTML(htmlBody)
	}
	message.Code = ExtractCode(message.Subject, message.Text)
	return message, reader.Header.Get("To") + ", " + reader.Header.Get("Delivered-To"), nil
}
