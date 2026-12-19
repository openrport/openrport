package rmailer_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openrport/openrport/server/chconfig"
	"github.com/openrport/openrport/server/notifications/channels/rmailer"
)

// fakeSMTPServer is a minimal SMTP server that offers AUTH PLAIN (and no
// STARTTLS), accepts every message and records the commands it receives.
type fakeSMTPServer struct {
	port int

	mu       sync.Mutex
	commands []string
}

func startFakeSMTPServer(t *testing.T) *fakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	s := &fakeSMTPServer{port: listenerPort(t, ln)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *fakeSMTPServer) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(conn)
	reply := func(lines ...string) {
		for _, l := range lines {
			_, _ = fmt.Fprintf(conn, "%s\r\n", l)
		}
	}

	reply("220 localhost ESMTP fake")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimRight(line, "\r\n")
		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		s.mu.Unlock()

		verb, _, _ := strings.Cut(strings.ToUpper(cmd), " ")
		switch verb {
		case "EHLO", "HELO":
			reply("250-localhost", "250-AUTH PLAIN", "250 8BITMIME")
		case "AUTH":
			reply("235 2.7.0 Authentication successful")
		case "MAIL", "RCPT", "RSET", "NOOP":
			reply("250 2.0.0 OK")
		case "DATA":
			reply("354 End data with <CR><LF>.<CR><LF>")
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
			}
			reply("250 2.0.0 OK: queued")
		case "QUIT":
			reply("221 2.0.0 Bye")
			return
		default:
			reply("502 5.5.1 Command not implemented")
		}
	}
}

func (s *fakeSMTPServer) authCommands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var auth []string
	for _, c := range s.commands {
		if strings.HasPrefix(strings.ToUpper(c), "AUTH ") {
			auth = append(auth, c)
		}
	}
	return auth
}

func listenerPort(t *testing.T, ln net.Listener) int {
	t.Helper()
	_, p, err := net.SplitHostPort(ln.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(p)
	require.NoError(t, err)
	return port
}

func sendTestMail(t *testing.T, config rmailer.Config) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return rmailer.NewRMailer(config, testLog).Send(ctx, []string{"tina.recipient@example.com"}, "test subject", rmailer.ContentTypeTextPlain, "test content")
}

func TestSendAuthenticatesWithConfiguredCredentials(t *testing.T) {
	server := startFakeSMTPServer(t)

	err := sendTestMail(t, rmailer.Config{
		Host:         "localhost",
		Port:         server.port,
		Domain:       "example.com",
		From:         "test@example.com",
		AuthType:     rmailer.AuthTypeUserPass,
		AuthUserPass: rmailer.AuthUserPass{User: "alert-user", Pass: "alert-pass"},
		NoNoop:       true,
	})
	require.NoError(t, err)

	auth := server.authCommands()
	require.Len(t, auth, 1)
	mechanism, payload, _ := strings.Cut(auth[0][len("AUTH "):], " ")
	assert.Equal(t, "PLAIN", mechanism)
	decoded, err := base64.StdEncoding.DecodeString(payload)
	require.NoError(t, err)
	assert.Equal(t, "\x00alert-user\x00alert-pass", string(decoded))
}

func TestSendWithoutCredentialsDoesNotAuthenticate(t *testing.T) {
	server := startFakeSMTPServer(t)

	err := sendTestMail(t, rmailer.Config{
		Host:     "localhost",
		Port:     server.port,
		Domain:   "example.com",
		From:     "test@example.com",
		AuthType: rmailer.AuthTypeNone,
		NoNoop:   true,
	})
	require.NoError(t, err)
	assert.Empty(t, server.authCommands())
}

func TestSecureUsesImplicitTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	firstByte := make(chan byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 1)
		if _, err := io.ReadFull(conn, b); err == nil {
			firstByte <- b[0]
		}
	}()

	// The handshake fails because the server closes the connection; only what
	// the client sends first matters here.
	_ = sendTestMail(t, rmailer.Config{
		Host:     "localhost",
		Port:     listenerPort(t, ln),
		Domain:   "example.com",
		From:     "test@example.com",
		TLS:      true,
		AuthType: rmailer.AuthTypeNone,
		NoNoop:   true,
	})

	select {
	case b := <-firstByte:
		assert.Equal(t, byte(0x16), b, "expected the client to start with a TLS handshake record")
	default:
		t.Fatal("the client sent nothing: it waited for an SMTP greeting instead of starting TLS")
	}
}

func TestConfigFromSMTPConfigAuthType(t *testing.T) {
	withoutAuth, err := rmailer.ConfigFromSMTPConfig(chconfig.SMTPConfig{
		Server:      "smtp.example.com:25",
		SenderEmail: "rport@example.com",
	})
	require.NoError(t, err)
	assert.Equal(t, rmailer.AuthTypeNone, withoutAuth.AuthType)

	withAuth, err := rmailer.ConfigFromSMTPConfig(chconfig.SMTPConfig{
		Server:       "smtp.example.com:587",
		SenderEmail:  "rport@example.com",
		AuthUsername: "john.doe",
		AuthPassword: "secret",
	})
	require.NoError(t, err)
	assert.Equal(t, rmailer.AuthTypeUserPass, withAuth.AuthType)
	assert.Equal(t, rmailer.AuthUserPass{User: "john.doe", Pass: "secret"}, withAuth.AuthUserPass)
}

func TestConfigStringHidesPassword(t *testing.T) {
	config := rmailer.Config{
		Host:         "smtp.example.com",
		AuthType:     rmailer.AuthTypeUserPass,
		AuthUserPass: rmailer.AuthUserPass{User: "john.doe", Pass: "s3cr3t-pass"},
	}

	for _, format := range []string{"%v", "%+v", "%s"} {
		out := fmt.Sprintf(format, config)
		assert.NotContains(t, out, "s3cr3t-pass", format)
		assert.Contains(t, out, "john.doe", format)
	}
}
