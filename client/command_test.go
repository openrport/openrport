package chclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"

	"github.com/openrport/openrport/client/system"
	"github.com/openrport/openrport/share/clientconfig"
	"github.com/openrport/openrport/share/comm"
	"github.com/openrport/openrport/share/logger"
	"github.com/openrport/openrport/share/models"
	"github.com/openrport/openrport/share/test"
)

type CmdExecutorMock struct {
	DoneChannel    chan bool
	ReturnPID      int
	ReturnStartErr error
	ReturnWaitErr  error
	ReturnStdOut   []string
	ReturnStdErr   []string

	wg sync.WaitGroup
}

func NewCmdExecutorMock() *CmdExecutorMock {
	return &CmdExecutorMock{}
}

func (e *CmdExecutorMock) New(ctx context.Context, execCtx *system.CmdExecutorContext) *exec.Cmd {
	var args []string
	if execCtx.IsSudo {
		args = append(args, "sudo -n")
	}

	args = append(args, execCtx.Command)

	cmd := exec.CommandContext(ctx, execCtx.Interpreter.InterpreterNameFromInput, args...) //nolint:gosec
	cmd.Dir = execCtx.WorkingDir
	return cmd
}

func (e *CmdExecutorMock) Start(cmd *exec.Cmd) error {
	if e.ReturnStartErr != nil {
		return e.ReturnStartErr
	}

	if e.ReturnPID != 0 {
		cmd.Process = &os.Process{Pid: e.ReturnPID}
	}

	// mock output to stdout and stderr
	e.wg.Add(1)
	go e.writeToStdOut(cmd)
	e.wg.Add(1)
	go e.writeToStdErr(cmd)

	return nil
}

func (e *CmdExecutorMock) writeToStdOut(cmd *exec.Cmd) {
	defer e.wg.Done()

	for _, s := range e.ReturnStdOut {
		_, err := cmd.Stdout.Write([]byte(s))
		if err != nil {
			log.Printf("Failed to write data into stdout: %s", err)
			return
		}
	}
}

func (e *CmdExecutorMock) writeToStdErr(cmd *exec.Cmd) {
	defer e.wg.Done()

	for _, s := range e.ReturnStdErr {
		_, err := cmd.Stderr.Write([]byte(s))
		if err != nil {
			log.Printf("Failed to write data into stderr: %s", err)
			return
		}
	}
}

func (e *CmdExecutorMock) Wait(cmd *exec.Cmd) error {
	if e.ReturnWaitErr != nil {
		return e.ReturnWaitErr
	}
	e.wg.Wait()
	// wait if needed
	if e.DoneChannel != nil {
		e.DoneChannel <- true
	}
	return nil
}

// nowMock is used to override time now.
var nowMockF = func() time.Time {
	n, _ := time.Parse(time.RFC3339, "2020-08-19T12:00:00+03:00")
	return n
}

var nowMock = nowMockF()

var testLog = logger.NewLogger("client", logger.LogOutput{File: os.Stdout}, logger.LogLevelDebug)

const jobToRunJSON = `
{
	"jid": "5f02b216-3f8a-42be-b66c-f4c1d0ea3809",
	"client_id": "d81e6b93e75aef59a7701b90555f43808458b34e30370c3b808c1816a32252b3",
	"command": "/bin/date;foo;whoami",
	"created_by": "admin",
	"timeout_sec": 60,
	"is_sudo": true,
	"cwd": "/root",
	"stream_result": true
}
`
const scriptToRunJSON = `
{
	"jid": "5f02b216-3f8a-42be-b66c-f4c1d0ea3810",
	"client_id": "d81e6b93e75aef59a7701b90555f43808458b34e30370c3b808c1816a32252b5",
	"command": "pwd",
	"is_script": true
}
`

func TestHandleRunCmdRequestPositiveCase(t *testing.T) {
	now = nowMockF

	wantPID := 123
	execMock := NewCmdExecutorMock()
	execMock.ReturnPID = wantPID
	execMock.ReturnStdOut = []string{"output1", "output2", "output3", "<summary>test</summary>"}
	execMock.ReturnStdErr = []string{"error1", "error2"}
	connMock := test.NewConnMock()
	// mimic real behavior and wait until background task sends the request
	done := make(chan bool)
	connMock.DoneChannel = done
	configCopy := getDefaultValidMinConfig()
	c := Client{
		cmdExec:       execMock,
		sshConnection: connMock,
		Logger:        testLog,
		configHolder:  &configCopy,
	}

	configCopy.Client.DataDir = filepath.Join(configCopy.Client.DataDir, "TestHandleRunCmdRequestPositiveCase")
	defer func() {
		os.RemoveAll(configCopy.Client.DataDir)
	}()
	err := PrepareDirs(&configCopy)
	require.NoError(t, err)

	wantJSONPart1 := `
{
	"jid": "5f02b216-3f8a-42be-b66c-f4c1d0ea3809",
	"status": "successful",
	"is_sudo": true,
	"is_script": false,
	"finished_at": "2020-08-19T12:00:00+03:00",
	"client_id": "d81e6b93e75aef59a7701b90555f43808458b34e30370c3b808c1816a32252b3",
	"client_name": "",
	"command": "/bin/date;foo;whoami",
	"interpreter": "",
	"pid": 123,
	"started_at": "2020-08-19T12:00:00+03:00",
	"created_by": "admin",
	"cwd": "/root",
	"timeout_sec": 60,
	"multi_job_id":null,
	"schedule_id":null,
	"stream_result":true,
	"error":"%s",
`
	wantJSONPart2 := `
	  "result": {
			"stdout": "output1output2output3<summary>test</summary>",
			"stderr": "error1error2",
			"summary": "test"
		}
	}
	`
	stdOutSize := len(strings.Join(execMock.ReturnStdOut, ""))
	stdErrSize := len(strings.Join(execMock.ReturnStdErr, ""))

	testCases := []struct {
		name             string
		sendBackLimit    int
		denyRegexp       *regexp.Regexp
		wantJSON         string
		wantErrContains  string
		wantStdoutWrites []string
		wantStderrWrites []string
	}{
		{
			name:             "limit is larger than stdout and stderr",
			sendBackLimit:    stdOutSize + 1,
			wantJSON:         fmt.Sprintf(wantJSONPart1, "") + wantJSONPart2,
			wantStdoutWrites: []string{"output1", "output2", "output3", "<summary>test</summary>"},
			wantStderrWrites: []string{"error1", "error2"},
		},
		{
			name:             "limit is equal to the larger output",
			sendBackLimit:    stdOutSize,
			wantJSON:         fmt.Sprintf(wantJSONPart1, "") + wantJSONPart2,
			wantStdoutWrites: []string{"output1", "output2", "output3", "<summary>test</summary>"},
			wantStderrWrites: []string{"error1", "error2"},
		},
		{
			name:          "limit is equal to the smaller output",
			sendBackLimit: stdErrSize,
			wantJSON: fmt.Sprintf(wantJSONPart1, "overflow of stdOut buffer: maximum send_back_limit of 12 bytes exceeded") + `
       "result": {
       "stdout": "output1outpu",
       "stderr": "error1error2",
	   "summary": "test"
   }
}`,
			wantStdoutWrites: []string{"output1", "outpu"},
			wantStderrWrites: []string{"error1", "error2"},
		},
		{
			name:          "limit is less than smaller output",
			sendBackLimit: stdErrSize - 1,
			wantJSON: fmt.Sprintf(wantJSONPart1, "overflow of stdOut buffer: maximum send_back_limit of 11 bytes exceeded, overflow of stdErr buffer: maximum send_back_limit of 11 bytes exceeded") + `
		"result": {
		"stdout": "output1outp",
		"stderr": "error1error",
		"summary": "test"
	}
}`,
			wantStdoutWrites: []string{"output1", "outp"},
			wantStderrWrites: []string{"error1", "error"},
		},
		{
			name:          "limit is zero",
			sendBackLimit: 0,
			wantJSON: fmt.Sprintf(wantJSONPart1, "overflow of stdOut buffer: maximum send_back_limit of 0 bytes exceeded, overflow of stdErr buffer: maximum send_back_limit of 0 bytes exceeded") + `
				"result": {
				"stdout": "",
				"stderr": "",
				"summary": "test"
			}
		}`,
		},
		{
			name:            "command is not allowed",
			denyRegexp:      regexp.MustCompile(".*"),
			wantErrContains: "command is not allowed",
		},
	}
	for i := range testCases {
		tc := testCases[i]
		t.Run(tc.name, func(t *testing.T) {
			// given
			c.configHolder.RemoteCommands.SendBackLimit = tc.sendBackLimit
			if tc.denyRegexp != nil {
				c.configHolder.RemoteCommands.DenyRegexp = []*regexp.Regexp{tc.denyRegexp}
			}

			// when
			res, err := c.HandleRunCmdRequest(context.Background(), []byte(jobToRunJSON))

			// then
			if tc.wantErrContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErrContains)
				return
			}
			require.NoError(t, err)
			<-done

			// check returned result
			assert.Equal(t, &comm.RunCmdResponse{Pid: wantPID, StartedAt: nowMock}, res)

			// check job result that was sent to server
			inputRequestName, inputWantReply, inputPayload := connMock.InputSendRequest()
			assert.Equal(t, comm.RequestTypeCmdResult, inputRequestName)
			assert.Equal(t, false, inputWantReply)
			assert.JSONEq(t, tc.wantJSON, string(inputPayload))
			assert.Equal(t, tc.wantStdoutWrites, connMock.ChannelMocks[models.ChannelStdout].Writes)
			assert.Equal(t, tc.wantStderrWrites, connMock.ChannelMocks[models.ChannelStderr].Writes)
		})
	}
}

func TestNoStreamResult(t *testing.T) {
	now = nowMockF

	wantPID := 123
	execMock := NewCmdExecutorMock()
	execMock.ReturnPID = wantPID
	execMock.ReturnStdOut = []string{"output1", "output2", "output3", "<summary>test</summary>"}
	execMock.ReturnStdErr = []string{"error1", "error2"}
	connMock := test.NewConnMock()
	// mimic real behavior and wait until background task sends the request
	done := make(chan bool)
	connMock.DoneChannel = done
	configCopy := getDefaultValidMinConfig()
	c := Client{
		cmdExec:       execMock,
		sshConnection: connMock,
		Logger:        testLog,
		configHolder:  &configCopy,
	}

	configCopy.Client.DataDir = filepath.Join(configCopy.Client.DataDir, "TestHandleRunCmdRequestPositiveCase")
	defer func() {
		os.RemoveAll(configCopy.Client.DataDir)
	}()
	err := PrepareDirs(&configCopy)
	require.NoError(t, err)

	jobToRunJSON := `
{
	"jid": "5f02b216-3f8a-42be-b66c-f4c1d0ea3809",
	"client_id": "d81e6b93e75aef59a7701b90555f43808458b34e30370c3b808c1816a32252b3",
	"command": "/bin/date;foo;whoami",
	"created_by": "admin",
	"timeout_sec": 60,
	"is_sudo": true,
	"cwd": "/root"
}`
	wantJSON := `
{
	"jid": "5f02b216-3f8a-42be-b66c-f4c1d0ea3809",
	"status": "successful",
	"is_sudo": true,
	"is_script": false,
	"finished_at": "2020-08-19T12:00:00+03:00",
	"client_id": "d81e6b93e75aef59a7701b90555f43808458b34e30370c3b808c1816a32252b3",
	"client_name": "",
	"command": "/bin/date;foo;whoami",
	"interpreter": "",
	"pid": 123,
	"started_at": "2020-08-19T12:00:00+03:00",
	"created_by": "admin",
	"cwd": "/root",
	"timeout_sec": 60,
	"multi_job_id":null,
	"schedule_id":null,
	"stream_result":false,
	"error":"",
	"result": {
		"stdout": "output1output2output3<summary>test</summary>",
		"stderr": "error1error2",
		"summary": "test"
	}
}
	`

	// given
	c.configHolder.RemoteCommands.SendBackLimit = 1024

	// when
	res, err := c.HandleRunCmdRequest(context.Background(), []byte(jobToRunJSON))

	// then
	require.NoError(t, err)
	<-done

	// check returned result
	assert.Equal(t, &comm.RunCmdResponse{Pid: wantPID, StartedAt: nowMock}, res)

	// check job result that was sent to server
	inputRequestName, inputWantReply, inputPayload := connMock.InputSendRequest()
	assert.Equal(t, comm.RequestTypeCmdResult, inputRequestName)
	assert.Equal(t, false, inputWantReply)
	assert.JSONEq(t, wantJSON, string(inputPayload))
	assert.Len(t, connMock.ChannelMocks, 0)
}

func TestRemoteCommandsDisabled(t *testing.T) {
	// given
	c := Client{
		Logger: testLog,
		configHolder: &ClientConfigHolder{
			Config: &clientconfig.Config{
				RemoteCommands: clientconfig.CommandsConfig{
					Enabled: false,
				},
				RemoteScripts: clientconfig.ScriptsConfig{
					Enabled: true,
				},
			},
		},
	}

	// when
	gotRes, gotErr := c.HandleRunCmdRequest(context.Background(), []byte(jobToRunJSON))

	// then
	require.Error(t, gotErr)
	assert.Equal(t, "remote commands execution is disabled", gotErr.Error())
	assert.Nil(t, gotRes)
}

func TestRemoteScriptsDisabled(t *testing.T) {
	c := Client{
		Logger: testLog,
		configHolder: &ClientConfigHolder{
			Config: &clientconfig.Config{
				RemoteCommands: clientconfig.CommandsConfig{
					Enabled: true,
				},
				RemoteScripts: clientconfig.ScriptsConfig{
					Enabled: false,
				},
			},
		},
	}

	_, gotErr := c.HandleRunCmdRequest(context.Background(), []byte(scriptToRunJSON))

	require.EqualError(t, gotErr, "remote scripts are disabled")
}

func TestIsCommandAllowed(t *testing.T) {
	defaultTestAllow := []string{"^/usr/bin.*", "^/usr/local/bin/.*", `^C:\\Windows\\System32.*`}
	testCases := []struct {
		name string

		cmd   string
		order [2]string
		allow []string
		deny  []string

		wantRes bool
	}{
		{
			name:    "allow-deny: does not match allow regexp",
			cmd:     "/some/cmd",
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			wantRes: false,
		},
		{
			name:    "allow-deny: matches both allow and deny regexp",
			cmd:     "/usr/bin/zip",
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			deny:    []string{"^/usr/bin/z.*"},
			wantRes: false,
		},
		{
			name:    "allow-deny: matches allow, empty deny",
			cmd:     "/usr/bin/zip",
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			deny:    []string{},
			wantRes: true,
		},
		{
			name:    "windows: allow-deny: matches allow, empty deny",
			cmd:     `C:\Windows\System32\some`,
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			deny:    []string{},
			wantRes: true,
		},
		{
			name:    "allow-deny: empty allow, does not match deny regexp",
			cmd:     "/bin/some/cmd",
			order:   allowDenyOrder,
			allow:   []string{},
			deny:    []string{"^/usr/bin/zip.*"},
			wantRes: false,
		},
		{
			name:    "allow-deny: matches allow regexp but not deny",
			cmd:     "/usr/bin/zip",
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			deny:    []string{"^/usr/bin/zip2.*", "zip3.*"},
			wantRes: true,
		},
		{
			name:    "allow-deny: does not match any regexp",
			cmd:     "/bin/some/cmd",
			order:   allowDenyOrder,
			allow:   defaultTestAllow,
			deny:    []string{"^/usr/bin/zip2.*"},
			wantRes: false,
		},
		{
			name:    "deny-allow: matches both deny and allow regexp",
			cmd:     "/usr/bin/zip",
			order:   denyAllowOrder,
			deny:    []string{"^/usr/bin/z.*"},
			allow:   defaultTestAllow,
			wantRes: true,
		},
		{
			name:    "deny-allow: matches deny regexp but not allow",
			cmd:     "/usr/test/test-cmd",
			order:   denyAllowOrder,
			deny:    []string{".*test.*"},
			allow:   []string{"^/usr/bin.*", "^/usr/local/bin/.*"},
			wantRes: false,
		},
		{
			name:    "deny-allow: matches allow regexp but not deny",
			cmd:     "/usr/bin/zip",
			order:   denyAllowOrder,
			deny:    []string{"^/usr/bin/zip2.*", ".*zip3.*"},
			allow:   defaultTestAllow,
			wantRes: true,
		},
		{
			name:    "allow-deny: does not match any regexp",
			cmd:     "/bin/some/cmd",
			order:   denyAllowOrder,
			allow:   defaultTestAllow,
			deny:    []string{"^/usr/bin/zip2.*"},
			wantRes: true,
		},
		{
			name:    "unknown order",
			cmd:     "/bin/some/cmd",
			order:   [2]string{"one", "two"},
			allow:   defaultTestAllow,
			deny:    []string{"^/usr/bin/zip.*"},
			wantRes: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// given
			config := getDefaultValidMinConfig()
			config.RemoteCommands.Deny = tc.deny
			c := Client{
				Logger:       testLog,
				configHolder: &config,
			}
			c.configHolder.RemoteCommands.Order = tc.order
			c.configHolder.RemoteCommands.AllowRegexp = getRegexpList(tc.allow)
			c.configHolder.RemoteCommands.DenyRegexp = getRegexpList(tc.deny)

			// when
			gotRes := c.isAllowed(tc.cmd)

			// then
			assert.Equal(t, tc.wantRes, gotRes)
		})
	}
}

func getRegexpList(list []string) []*regexp.Regexp {
	var res []*regexp.Regexp
	for _, v := range list {
		res = append(res, regexp.MustCompile(v))
	}
	return res
}

func TestSummaryBuffer(t *testing.T) {
	testCases := []struct {
		Name     string
		Inputs   []string
		Expected string
	}{
		{
			Name:     "no input",
			Inputs:   []string{},
			Expected: "",
		},
		{
			Name:     "no summary",
			Inputs:   []string{"abc", "def\ngh"},
			Expected: "",
		},
		{
			Name:     "summary only",
			Inputs:   []string{"<summary>abc</summary>"},
			Expected: "abc",
		},
		{
			Name:     "case insensitive",
			Inputs:   []string{"<SUMMARY>abc</SuMMaRy>"},
			Expected: "abc",
		},
		{
			Name:     "inline",
			Inputs:   []string{"start<summary>abc</summary>end"},
			Expected: "abc",
		},
		{
			Name:     "multiple per-line",
			Inputs:   []string{"start<summary>abc</summary>middle<summary>def</summary>end"},
			Expected: "abcdef",
		},
		{
			Name:     "multi-line",
			Inputs:   []string{"start<summary>abc\ndef</summary>end"},
			Expected: "abc\ndef",
		},
		{
			Name:     "split input",
			Inputs:   []string{"start<su", "mma", "ry>", "\n", "abc", "de</su", "mmary>\n"},
			Expected: "\nabcde",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			b := NewSummaryBuffer()
			for _, i := range tc.Inputs {
				_, err := b.Write([]byte(i))
				require.NoError(t, err)
			}

			b.Stop()

			assert.Equal(t, tc.Expected, string(b.GetSummary()))
		})
	}
}

func TestLimitedWriter(t *testing.T) {
	enc, err := ianaindex.IANA.Encoding("windows-1252")
	require.NoError(t, err)
	win1250Input, err := enc.NewEncoder().Bytes([]byte("ßä"))
	require.NoError(t, err)

	testCases := []struct {
		Name     string
		Inputs   [][]byte
		Decoder  *encoding.Decoder
		Expected string
	}{
		{
			Name:     "no input",
			Inputs:   [][]byte{},
			Expected: "",
		},
		{
			Name:     "short input",
			Inputs:   [][]byte{[]byte("abc")},
			Expected: "abc",
		},
		{
			Name:     "long input",
			Inputs:   [][]byte{[]byte("abcdefghi")},
			Expected: "abcde",
		},
		{
			Name:     "multiple inputs",
			Inputs:   [][]byte{[]byte("abc"), []byte("def"), []byte("ghi")},
			Expected: "abcde",
		},
		{
			Name:     "with encoding",
			Decoder:  enc.NewDecoder(),
			Inputs:   [][]byte{win1250Input},
			Expected: "ßä",
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			result := &bytes.Buffer{}

			w := &LimitedWriter{Writer: result, Decoder: tc.Decoder, Limit: 5}
			for _, i := range tc.Inputs {
				n, err := w.Write(i)
				require.NoError(t, err)

				assert.Equal(t, len(i), n)
			}

			assert.Equal(t, tc.Expected, result.String())
		})
	}
}

type writesRecorder struct {
	writes []string
}

func (r *writesRecorder) Write(p []byte) (int, error) {
	r.writes = append(r.writes, string(p))
	return len(p), nil
}

func TestLimitedWriterKeepsCharactersWhole(t *testing.T) {
	big5, err := ianaindex.IANA.Encoding("big5")
	require.NoError(t, err)
	result := &writesRecorder{}
	w := &LimitedWriter{Writer: result, Decoder: big5.NewDecoder(), Limit: 100}

	// "a測試b" is 61 b4 fa b8 d5 62 in Big5; the writes cut both characters in two
	for _, part := range [][]byte{{0x61, 0xb4}, {0xfa, 0xb8}, {0xd5, 0x62}} {
		n, err := w.Write(part)
		require.NoError(t, err)
		assert.Equal(t, len(part), n)
	}

	assert.Equal(t, []string{"a", "測", "試b"}, result.writes)
}

func TestSummaryBufferReadsOnAfterLongLine(t *testing.T) {
	b := NewSummaryBuffer()

	written := make(chan struct{})
	go func() {
		defer close(written)
		for _, i := range []string{strings.Repeat("a", 200_000), "\n", "<summary>ok</summary>\n"} {
			_, err := b.Write([]byte(i))
			assert.NoError(t, err)
		}
	}()

	select {
	case <-written:
	case <-time.After(5 * time.Second):
		t.Fatal("writing blocks: nothing reads the output any more")
	}
	b.Stop()
	assert.Equal(t, "ok", string(b.GetSummary()))
}

type brokenWriter struct {
	writes int
}

func (w *brokenWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, io.EOF
}

// An error from the live output would end the command.
func TestLimitedWriterIgnoresLostConnection(t *testing.T) {
	broken := &brokenWriter{}
	w := &LimitedWriter{Writer: broken, Limit: 100}

	for i := 0; i < 3; i++ {
		n, err := w.Write([]byte("output"))
		require.NoError(t, err)
		assert.Equal(t, len("output"), n)
	}
	assert.Equal(t, 1, broken.writes)
}

func TestEncodeCmdResult(t *testing.T) {
	const limit = 10_000
	testCases := []struct {
		name       string
		result     models.JobResult
		jobError   string
		shortened  bool
		wholeErr   bool
		wholeSum   bool
		wantJobErr string
	}{
		{
			name:     "fits",
			result:   models.JobResult{StdOut: "out", StdErr: "err", Summary: "sum"},
			wholeErr: true,
			wholeSum: true,
		},
		{
			name:       "long stdout keeps stderr and summary",
			result:     models.JobResult{StdOut: strings.Repeat("0123456789\n", 5000), StdErr: "exit status 3", Summary: "sum"},
			shortened:  true,
			wholeErr:   true,
			wholeSum:   true,
			wantJobErr: "output shortened: a job result is limited to 9 KB",
		},
		{
			name:       "long stderr, short stdout",
			result:     models.JobResult{StdOut: "out", StdErr: strings.Repeat("error ", 5000)},
			jobError:   "exit status 1",
			shortened:  true,
			wholeSum:   true,
			wantJobErr: "exit status 1, output shortened: a job result is limited to 9 KB",
		},
		{
			name:       "both long",
			result:     models.JobResult{StdOut: strings.Repeat("out ", 5000), StdErr: strings.Repeat("err ", 5000), Summary: strings.Repeat("sum ", 5000)},
			shortened:  true,
			wantJobErr: "output shortened: a job result is limited to 9 KB",
		},
		{
			name:       "characters that JSON escapes",
			result:     models.JobResult{StdOut: strings.Repeat("<a href=\"x\">\\&\x00\x1b[0m\t\r\n\u2028", 2000)},
			shortened:  true,
			wholeErr:   true,
			wholeSum:   true,
			wantJobErr: "output shortened: a job result is limited to 9 KB",
		},
		{
			name:       "multi-byte characters",
			result:     models.JobResult{StdOut: strings.Repeat("第一行測試輸出\n", 2000)},
			shortened:  true,
			wholeErr:   true,
			wholeSum:   true,
			wantJobErr: "output shortened: a job result is limited to 9 KB",
		},
		{
			name:       "invalid UTF-8",
			result:     models.JobResult{StdOut: strings.Repeat("\xb4\xfaab", 5000)},
			shortened:  true,
			wholeErr:   true,
			wholeSum:   true,
			wantJobErr: "output shortened: a job result is limited to 9 KB",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.result
			job := models.Job{JID: "1", Command: "/usr/bin/cmd", Status: models.JobStatusSuccessful, Error: tc.jobError, Result: &in}

			b, err := encodeCmdResult(job, limit)

			require.NoError(t, err)
			assert.LessOrEqual(t, len(b), limit)
			var got models.Job
			require.NoError(t, json.Unmarshal(b, &got))
			assert.Equal(t, "1", got.JID)
			assert.Equal(t, models.JobStatusSuccessful, got.Status)
			assert.Equal(t, tc.wantJobErr, got.Error)
			if tc.shortened {
				assert.Greater(t, len(b), limit/2, "more of the output would have fitted")
			} else {
				assert.Equal(t, tc.result, *got.Result)
			}
			valid := strings.ToValidUTF8(tc.result.StdOut, "\ufffd\ufffd")
			assert.True(t, strings.HasPrefix(valid, strings.ToValidUTF8(got.Result.StdOut, "\ufffd")), "not the start of stdout")
			assert.True(t, strings.HasPrefix(tc.result.StdErr, got.Result.StdErr), "not the start of stderr")
			if tc.wholeErr {
				assert.Equal(t, tc.result.StdErr, got.Result.StdErr)
			}
			if tc.wholeSum {
				assert.Equal(t, tc.result.Summary, got.Result.Summary)
			}
			assert.Equal(t, tc.result, in, "the job of the caller must not change")
		})
	}
}

// The largest result must pass through a real SSH connection.
func TestLargestCmdResultFitsIntoSSHPacket(t *testing.T) {
	job := models.Job{JID: "1", Result: &models.JobResult{StdOut: strings.Repeat("0123456789", 100_000)}}
	b, err := encodeCmdResult(job, maxCmdResultBytes)
	require.NoError(t, err)
	assert.Greater(t, len(b), maxCmdResultBytes-100)

	clientConn, requests := newSSHPair(t)
	_, _, err = clientConn.SendRequest(comm.RequestTypeCmdResult, false, b)
	require.NoError(t, err)
	// the connection still works after it
	_, _, err = clientConn.SendRequest(comm.RequestTypePing, false, nil)
	require.NoError(t, err)

	for _, want := range []int{len(b), 0} {
		select {
		case r := <-requests:
			require.NotNil(t, r, "connection closed")
			assert.Len(t, r.Payload, want)
		case <-time.After(5 * time.Second):
			t.Fatal("request not received")
		}
	}
}

// newSSHPair connects an SSH client and server in memory and returns the client side
// and the global requests that the server receives.
func newSSHPair(t *testing.T) (ssh.Conn, <-chan *ssh.Request) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	require.NoError(t, err)
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { listener.Close() })
	serverRequests := make(chan (<-chan *ssh.Request), 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_, _, requests, err := ssh.NewServerConn(conn, serverConfig)
		if err == nil {
			serverRequests <- requests
		}
	}()

	conn, err := net.Dial("tcp", listener.Addr().String())
	require.NoError(t, err)
	clientConn, _, _, err := ssh.NewClientConn(conn, "", &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())})
	require.NoError(t, err)
	t.Cleanup(func() { clientConn.Close() })
	return clientConn, <-serverRequests
}

func TestSendCmdResultWaitsForConnection(t *testing.T) {
	c := Client{Logger: testLog}
	sent := make(chan error, 1)
	go func() { sent <- c.sendCmdResult(context.Background(), []byte("result")) }()

	// not connected yet, then on a connection that is lost while sending
	time.Sleep(50 * time.Millisecond)
	lost := test.NewConnMock()
	lost.ReturnErr = io.EOF
	c.setConn(lost)
	assert.Eventually(t, func() bool {
		name, _, _ := lost.InputSendRequest()
		return name == comm.RequestTypeCmdResult
	}, 5*time.Second, 10*time.Millisecond)
	c.setConn(nil)

	connected := test.NewConnMock()
	c.setConn(connected)
	select {
	case err := <-sent:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("result not sent")
	}
	_, _, payload := connected.InputSendRequest()
	assert.Equal(t, "result", string(payload))
}

func TestSendCmdResultStopsWithClient(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := Client{Logger: testLog}
	assert.Equal(t, context.Canceled, c.sendCmdResult(ctx, []byte("result")))
}

func TestStreamResultWithoutConnection(t *testing.T) {
	configCopy := getDefaultValidMinConfig()
	configCopy.Client.DataDir = t.TempDir()
	require.NoError(t, PrepareDirs(&configCopy))
	c := Client{cmdExec: NewCmdExecutorMock(), Logger: testLog, configHolder: &configCopy}

	_, err := c.HandleRunCmdRequest(context.Background(), []byte(`{"jid":"1","command":"/bin/date;foo;whoami","timeout_sec":60,"stream_result":true}`))

	assert.EqualError(t, err, "not connected to the server")
	scripts, err := os.ReadDir(configCopy.GetScriptsDir())
	require.NoError(t, err)
	assert.Empty(t, scripts, "script file left behind")
}
