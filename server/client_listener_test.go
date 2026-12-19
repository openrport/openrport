package chserver

import (
	"encoding/json"
	"io"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openrport/openrport/share/logger"
	"github.com/openrport/openrport/share/models"
	"github.com/openrport/openrport/share/ptr"
	"github.com/openrport/openrport/share/ws"
)

func TestHandleOutputChannel(t *testing.T) {
	log := logger.NewLogger("client-listener-test", logger.LogOutput{File: os.Stdout}, logger.LogLevelDebug)
	cl := &ClientListener{server: &Server{uiJobWebSockets: ws.NewWebSocketCache()}}
	mockConn := &connMock{}
	ws := ws.NewConcurrentWebSocket(mockConn, log)
	cl.server.uiJobWebSockets.Set("test-jid", ws)

	testCases := []struct {
		Name     string
		Job      models.Job
		Type     string
		Expected interface{}
	}{
		{
			Name: "no ws",
			Job: models.Job{
				JID: "other-jid",
			},
			Type:     models.ChannelStdout,
			Expected: nil,
		},
		{
			Name: "jid",
			Job: models.Job{
				JID: "test-jid",
			},
			Type: models.ChannelStdout,
			Expected: outputChannelData{
				JID: "test-jid",
				Result: &models.JobResult{
					StdOut: "test-output",
				},
			},
		},
		{
			Name: "multi job jid",
			Job: models.Job{
				MultiJobID: ptr.String("test-jid"),
				JID:        "job-jid",
			},
			Type: models.ChannelStdout,
			Expected: outputChannelData{
				JID: "job-jid",
				Result: &models.JobResult{
					StdOut: "test-output",
				},
			},
		},
		{
			Name: "stderr",
			Job: models.Job{
				JID: "test-jid",
			},
			Type: models.ChannelStderr,
			Expected: outputChannelData{
				JID: "test-jid",
				Result: &models.JobResult{
					StdErr: "test-output",
				},
			},
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			// t.Parallel()

			jobData, err := json.Marshal(tc.Job)
			require.NoError(t, err)

			reader, writer := io.Pipe()

			wg := sync.WaitGroup{}
			wg.Add(1)

			go func() {
				defer wg.Done()
				err := cl.handleOutputChannel(tc.Type, jobData, log, reader)
				require.NoError(t, err)
			}()

			_, err = writer.Write([]byte("test-output"))
			require.NoError(t, err)

			writer.Close()

			wg.Wait()
			assert.Equal(t, tc.Expected, mockConn.LastWrite)
		})
	}
}

func TestHandleOutputChannelKeepsCharactersWhole(t *testing.T) {
	log := logger.NewLogger("client-listener-test", logger.LogOutput{File: os.Stdout}, logger.LogLevelDebug)
	cl := &ClientListener{server: &Server{uiJobWebSockets: ws.NewWebSocketCache()}}
	mockConn := &connMock{}
	cl.server.uiJobWebSockets.Set("test-jid", ws.NewConcurrentWebSocket(mockConn, log))
	jobData, err := json.Marshal(models.Job{JID: "test-jid"})
	require.NoError(t, err)

	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- cl.handleOutputChannel(models.ChannelStdout, jobData, log, reader)
	}()

	// "測試" is e6 b8 ac e8 a9 a6 in UTF-8; the reads cut both characters
	for _, part := range []string{"a\xe6", "\xb8\xac\xe8\xa9", "\xa6b"} {
		_, err := writer.Write([]byte(part))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, <-done)

	var got []string
	for _, w := range mockConn.Writes {
		got = append(got, w.(outputChannelData).Result.StdOut)
	}
	assert.Equal(t, []string{"a", "測", "試b"}, got)
}

type connMock struct {
	ws.Conn

	LastWrite interface{}
	Writes    []interface{}
}

func (c *connMock) WriteJSON(data interface{}) error {
	c.LastWrite = data
	c.Writes = append(c.Writes, data)
	return nil
}
