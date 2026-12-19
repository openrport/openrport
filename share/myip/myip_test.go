package myip

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startServer starts the test API on a free port and returns its base URL.
// The listener is open before startServer returns, so the requests made by
// the tests cannot race the server start-up, and every test gets its own
// server instead of relying on one started by a previous test.
func startServer(t *testing.T) string {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/good", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, userAgent, r.UserAgent())
		if strings.HasPrefix(r.RemoteAddr, "127.0.0.1") {
			// Handle the ipv4 request
			fmt.Fprintf(w, `{"ip":"127.0.0.1"}`)
			return
		}
		// Handle the ipv6 request
		fmt.Fprintf(w, `{"ip":"::1"}`)
	})
	mux.HandleFunc("/bad", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, "something went wrong")
	})

	// one port for both 127.0.0.1 and ::1, as GetMyIPs dials tcp4 and tcp6
	ln, err := net.Listen("tcp", ":0") //nolint:gosec // G102: test-only server
	require.NoError(t, err)

	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
	}
	go func() {
		_ = server.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = server.Close()
	})

	return fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
}

// skipIfLocalhostHasNoIPv6 skips tests that dial "localhost" over tcp6 on
// hosts (e.g. some containers and WSL) whose resolver has no ::1 entry for it.
func skipIfLocalhostHasNoIPv6(ctx context.Context, t *testing.T) {
	t.Helper()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, "localhost")
	require.NoError(t, err)
	for _, a := range addrs {
		if a.IP.To4() == nil {
			return
		}
	}
	t.Skip("localhost does not resolve to an IPv6 address on this host")
}

func TestGetMyIps(t *testing.T) {
	ctx := context.Background()
	skipIfLocalhostHasNoIPv6(ctx, t)
	baseURL := startServer(t)
	ips, err := GetMyIPs(ctx, baseURL+"/good")

	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", ips.IPv4)
	assert.Equal(t, "::1", ips.IPv6)
}

func TestGetMyIpsFailing(t *testing.T) {
	baseURL := startServer(t)
	ctx := context.Background()
	_, err := GetMyIPs(ctx, baseURL+"/bad")

	assert.ErrorContains(t, err, "400: something went wrong")
}
