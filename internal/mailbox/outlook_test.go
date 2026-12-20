package mailbox

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestIMAPReadOnlyXOAUTH2AndMIME(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprint(conn, "* OK [CAPABILITY IMAP4rev1 AUTH=XOAUTH2 SASL-IR] ready\r\n")
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				done <- err
				return
			}
			parts := strings.Fields(line)
			if len(parts) < 2 {
				done <- fmt.Errorf("invalid IMAP command %q", line)
				return
			}
			tag, command := parts[0], parts[1]
			switch command {
			case "CAPABILITY":
				fmt.Fprintf(conn, "* CAPABILITY IMAP4rev1 AUTH=XOAUTH2 SASL-IR\r\n%s OK done\r\n", tag)
			case "AUTHENTICATE":
				if len(parts) != 4 || parts[2] != "XOAUTH2" {
					done <- fmt.Errorf("wrong auth mechanism: %q", line)
					return
				}
				decoded, _ := base64.StdEncoding.DecodeString(parts[3])
				if string(decoded) != "user=demo@outlook.com\x01auth=Bearer access-token\x01\x01" {
					done <- fmt.Errorf("wrong XOAUTH2 payload")
					return
				}
				fmt.Fprintf(conn, "%s OK authenticated\r\n", tag)
			case "EXAMINE":
				fmt.Fprintf(conn, "* FLAGS (\\Seen)\r\n* 1 EXISTS\r\n* OK [UIDVALIDITY 1] valid\r\n%s OK [READ-ONLY] selected\r\n", tag)
			case "FETCH":
				if !strings.Contains(line, "BODY.PEEK[]") {
					done <- fmt.Errorf("fetch marks messages read: %q", line)
					return
				}
				raw := "From: noreply@example.org\r\nTo: demo@outlook.com\r\nSubject: Code 123456\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nYour verification code is 123456.\r\n"
				fmt.Fprintf(conn, "* 1 FETCH (UID 42 INTERNALDATE \"20-Dec-2026 10:00:00 +0000\" BODY[]<0> {%d}\r\n%s)\r\n%s OK fetched\r\n", len(raw), raw, tag)
				done <- nil
				return
			default:
				done <- fmt.Errorf("unexpected IMAP command: %q", line)
				return
			}
		}
	}()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	messages, err := readIMAP(conn, "demo@outlook.com", "access-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].ID != "42" || messages[0].Code != "123456" || messages[0].ReceivedAt.IsZero() {
		t.Fatalf("IMAP result: %+v", messages)
	}
}
