package chserver

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

// pipeChannel is an in-memory ssh.Channel for the sftp server: it reads what
// the client writes and writes what the client reads.
type pipeChannel struct {
	ssh.Channel // the sftp server only uses Read, Write and Close

	r      *io.PipeReader
	w      *io.PipeWriter
	once   sync.Once
	closed chan struct{}
}

func (c *pipeChannel) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *pipeChannel) Write(p []byte) (int, error) { return c.w.Write(p) }
func (c *pipeChannel) Close() error {
	c.once.Do(func() { close(c.closed) })
	_ = c.r.Close()
	return c.w.Close()
}

// The client (file uploads) waits for the channel to close when it ends its
// sftp session, so the server must close it however Serve returns.
func TestSFTPSessionChannelClosedWhenClientEndsSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upload.txt")
	require.NoError(t, os.WriteFile(path, []byte("content"), 0600))

	toServerR, toServerW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	channel := &pipeChannel{r: toServerR, w: toClientW, closed: make(chan struct{})}
	go (&ClientListener{}).handleSessionChannel(channel, testLog)

	client, err := sftp.NewClientPipe(toClientR, toServerW)
	require.NoError(t, err)
	f, err := client.Open(path)
	require.NoError(t, err)
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Equal(t, "content", string(content))
	require.NoError(t, f.Close())

	clientClosed := make(chan error, 1)
	go func() { clientClosed <- client.Close() }()

	select {
	case <-channel.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not close the sftp channel after the client ended the session")
	}
	select {
	case err := <-clientClosed:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("closing the sftp client still waits for the server")
	}
}
