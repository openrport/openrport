package chclient

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jpillora/backoff"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/openrport/openrport/share/clientconfig"
	"github.com/openrport/openrport/share/comm"
)

// unansweredConn is an ssh.Conn whose requests get no answer until release is closed.
type unansweredConn struct {
	ssh.Conn
	release chan struct{}
}

func (c unansweredConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	<-c.release
	return false, nil, nil
}

func TestHandleConnectionErrorAfterServerTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	_, _, timeoutErr := comm.SendRequestWithTimeout(context.Background(), unansweredConn{release: release}, "test", true, nil, time.Millisecond, testLog)
	require.ErrorAs(t, timeoutErr, &comm.TimeoutError{})

	c := Client{
		Logger: testLog,
		configHolder: &ClientConfigHolder{
			Config: &clientconfig.Config{
				Connection: clientconfig.ConnectionConfig{MaxRetryCount: -1},
			},
		},
	}
	b := &backoff.Backoff{Min: time.Millisecond, Max: time.Millisecond}
	b.Duration() // one failed attempt so far

	// The timeout branch resets the backoff and picks a short random delay.
	// It used to call rand.Intn(0) there, which panics.
	require.NotPanics(t, func() {
		assert.False(t, c.handleConnectionError(b, timeoutErr))
	})
}

func TestServerTimeoutRetryDelay(t *testing.T) {
	for i := 0; i < 1000; i++ {
		d := serverTimeoutRetryDelay()
		require.GreaterOrEqual(t, d, time.Duration(0))
		require.Less(t, d, BackoffOnServerTimeoutMaxDuration)
	}
}

func TestHandleConnectionErrorStopsAtMaxRetryCount(t *testing.T) {
	c := Client{
		Logger: testLog,
		configHolder: &ClientConfigHolder{
			Config: &clientconfig.Config{
				Connection: clientconfig.ConnectionConfig{MaxRetryCount: 1},
			},
		},
	}
	b := &backoff.Backoff{Min: time.Millisecond, Max: time.Millisecond}
	b.Duration()

	assert.True(t, c.handleConnectionError(b, errors.New("connection refused")))
}

func TestConnectionBackoffStopsAtMaxRetryInterval(t *testing.T) {
	b := newConnectionBackoff(20 * time.Second)
	var longest time.Duration
	for i := 0; i < 200; i++ {
		longest = max(longest, b.Duration())
	}
	assert.LessOrEqual(t, longest, 20*time.Second)
	assert.Greater(t, longest, 10*time.Second, "the wait must still grow")
}
