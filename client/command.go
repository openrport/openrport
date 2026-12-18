package chclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"

	"github.com/openrport/openrport/client/system"
	"github.com/openrport/openrport/share/comm"
	"github.com/openrport/openrport/share/models"
)

var (
	summaryStart = []byte("<summary>")
	summaryEnd   = []byte("</summary>")
)

// maxCmdResultBytes limits how large a finished job may be when it is encoded for the
// server. It goes out as one SSH request, and golang.org/x/crypto/ssh closes the
// connection for a packet above 256 KB. The difference is room for the other fields of
// the packet.
const maxCmdResultBytes = 250 * 1024

// cmdResultRetryInterval is how often a finished job checks for a new connection, and
// maxCmdResultSendErrors is after how many lost connections it gives up.
const (
	cmdResultRetryInterval = time.Second
	maxCmdResultSendErrors = 5
)

// now is used to stub time.Now in tests
var now = time.Now

func (c *Client) HandleRunCmdRequest(ctx context.Context, reqPayload []byte) (*comm.RunCmdResponse, error) {
	if !c.configHolder.RemoteCommands.Enabled {
		return nil, errors.New("remote commands execution is disabled")
	}

	job := models.Job{}
	err := json.Unmarshal(reqPayload, &job)
	if err != nil {
		return nil, fmt.Errorf("failed to decode requested job: %s", err)
	}

	if job.IsScript && !c.configHolder.RemoteScripts.Enabled {
		return nil, errors.New("remote scripts are disabled")
	}

	if !job.IsScript && !c.isAllowed(job.Command) {
		return nil, fmt.Errorf("command is not allowed: %v", job.Command)
	}

	interpreter := system.Interpreter{
		InterpreterNameFromInput: job.Interpreter,
		InterpreterAliases:       c.configHolder.InterpreterAliases,
	}

	encodingConfig, ok := c.configHolder.InterpreterAliasesEncodings[job.Interpreter]
	var encoding *system.ShellEncoding
	if ok {
		encoding, err = system.EncodingFromConfig(encodingConfig)
		if err != nil {
			c.Errorf("could not get console encoding, using UTF-8...: %v", err)
		}
	} else {
		encoding, err = system.DetectConsoleEncoding(ctx, interpreter)
		if err != nil {
			c.Errorf("could not detect console encoding, using UTF-8...: %v", err)
		}
	}
	c.Infof("Console encoding: %s", encoding)

	decoder := encoding.GetOutputDecoder()

	scriptPath, err := system.CreateScriptFile(c.configHolder.GetScriptsDir(), job.Command, interpreter, encoding.GetInputEncoder())
	if err != nil {
		return nil, err
	}

	limitedStdOutCh := ioutil.Discard
	limitedStdErrCh := ioutil.Discard
	closeStreamChannels := func() {}
	if job.StreamResult {
		conn := c.getConn()
		if conn == nil {
			c.rmScript(scriptPath)
			return nil, errors.New("not connected to the server")
		}

		stdOutCh, reqs, err := conn.OpenChannel(models.ChannelStdout, reqPayload)
		go ssh.DiscardRequests(reqs)
		if err != nil {
			c.rmScript(scriptPath)
			return nil, err
		}
		limitedStdOutCh = &LimitedWriter{
			Writer:  stdOutCh,
			Decoder: encoding.GetOutputDecoder(),
			Limit:   c.configHolder.RemoteCommands.SendBackLimit,
		}

		stdErrCh, reqs, err := conn.OpenChannel(models.ChannelStderr, reqPayload)
		go ssh.DiscardRequests(reqs)
		if err != nil {
			stdOutCh.Close()
			c.rmScript(scriptPath)
			return nil, err
		}
		limitedStdErrCh = &LimitedWriter{
			Writer:  stdErrCh,
			Decoder: encoding.GetOutputDecoder(),
			Limit:   c.configHolder.RemoteCommands.SendBackLimit,
		}

		closeStreamChannels = func() {
			stdOutCh.Close()
			stdErrCh.Close()
		}
	}

	execCtx := &system.CmdExecutorContext{
		Interpreter: interpreter,
		Command:     scriptPath,
		WorkingDir:  job.Cwd,
		IsSudo:      job.IsSudo,
		HasShebang:  system.HasShebangLine(job.Command),
	}
	cmd := c.cmdExec.New(ctx, execCtx)
	summary := NewSummaryBuffer()
	stdOut := &CapacityBuffer{capacity: c.configHolder.RemoteCommands.SendBackLimit}
	stdErr := &CapacityBuffer{capacity: c.configHolder.RemoteCommands.SendBackLimit}
	cmd.Stdout = io.MultiWriter(summary, stdOut, limitedStdOutCh)
	cmd.Stderr = io.MultiWriter(stdErr, limitedStdErrCh)

	c.Debugf("Input command: %s, sysProcAttributes: %+v, executable command: %s", job.Command, cmd.SysProcAttr, cmd.String())

	startedAt := now()
	err = c.cmdExec.Start(cmd)
	if err != nil {
		c.rmScript(scriptPath)
		return nil, fmt.Errorf("failed to start a command: %s", err)
	}

	// observe the cmd execution in background
	go func() {
		defer c.rmScript(scriptPath)
		defer closeStreamChannels()

		c.Debugf("started to observe cmd [jid=%q,pid=%d]", job.JID, cmd.Process.Pid)

		// after timeout stop observing but leave the cmd running
		done := make(chan error)
		go func() { done <- c.cmdExec.Wait(cmd) }()

		var status string
		var execErr error

		// use an explicit timer, so that we can cancel it immediately if a job (or jobs) fail
		jobTimeoutTimer := time.NewTimer(time.Duration(job.TimeoutSec) * time.Second)

		select {
		case execErr = <-done:
			jobTimeoutTimer.Stop()
			if execErr != nil {
				status = models.JobStatusFailed
				c.Errorf("failed to run command[jid=%q,pid=%d]:\ncmd:\n%s\nerr: %s", job.JID, cmd.Process.Pid, job.Command, execErr)
			} else {
				status = models.JobStatusSuccessful
			}
		case <-jobTimeoutTimer.C:
			status = models.JobStatusUnknown
			c.Debugf("timeout (%d seconds) reached, stop observing command[jid=%q,pid=%d]:\n%s", job.TimeoutSec, job.JID, cmd.Process.Pid, job.Command)
		}

		// fill all unset fields
		now := now()
		job.FinishedAt = &now
		job.Status = status
		job.PID = &cmd.Process.Pid
		job.StartedAt = startedAt

		job.Error = c.buildErrText(execErr, stdOut, stdErr)
		if job.Error != "" {
			c.Errorf(job.Error)
		}

		summary.Stop()

		job.Result = &models.JobResult{
			StdOut:  c.ToUTF8(stdOut.Bytes(), decoder),
			StdErr:  c.ToUTF8(stdErr.Bytes(), decoder),
			Summary: c.ToUTF8(summary.GetSummary(), decoder),
		}

		// send the filled job to the server
		jobBytes, err := encodeCmdResult(job, maxCmdResultBytes)
		if err != nil {
			c.Errorf("failed to send command result for [jid=%q,pid=%d]: failed to encode job result: %s", job.JID, cmd.Process.Pid, err)
			return
		}
		c.Debugf("sending job to server: %v", job)
		err = c.sendCmdResult(ctx, jobBytes)
		if err != nil {
			c.Errorf("failed to send command result to server[jid=%q,pid=%d]: %s", job.JID, cmd.Process.Pid, err)
		}

		c.Debugf("finished to observe cmd [jid=%q,pid=%d]", job.JID, cmd.Process.Pid)
	}()

	return &comm.RunCmdResponse{
		Pid:       cmd.Process.Pid,
		StartedAt: startedAt,
	}, nil
}

// sendCmdResult sends a finished job to the server. A command can outlast the connection
// it was started through, for example when the server restarts, so this waits until the
// client is connected again.
func (c *Client) sendCmdResult(ctx context.Context, jobBytes []byte) error {
	var lostConn ssh.Conn
	sendErrors := 0
	for {
		if conn := c.getConn(); conn != nil && conn != lostConn {
			_, _, err := conn.SendRequest(comm.RequestTypeCmdResult, false, jobBytes)
			if err == nil {
				return nil
			}
			sendErrors++
			if sendErrors == maxCmdResultSendErrors {
				return err
			}
			c.Infof("connection lost, will send the command result when connected again: %s", err)
			lostConn = conn
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(cmdResultRetryInterval):
		}
	}
}

// encodeCmdResult encodes a finished job in at most limit bytes. If the output does not
// fit, it is shortened at the end and the job's error says so, like for an output above
// send_back_limit. The live output is not affected.
func encodeCmdResult(job models.Job, limit int) ([]byte, error) {
	jobBytes, err := json.Marshal(job)
	if err != nil || len(jobBytes) <= limit || job.Result == nil {
		return jobBytes, err
	}

	result := *job.Result
	if job.Error != "" {
		job.Error += ", "
	}
	job.Error += fmt.Sprintf("output shortened: a job result is limited to %d KB", limit/1024)
	job.Result = &models.JobResult{}
	withoutOutput, err := json.Marshal(job)
	if err != nil {
		return nil, err
	}
	room := limit - len(withoutOutput)
	if room < 0 {
		return nil, fmt.Errorf("job needs %d bytes without its output, limit is %d", len(withoutOutput), limit)
	}

	// a long stdout must not push out the summary and the error messages
	var used, stdOutSize int
	job.Result.Summary, used = jsonPrefix(result.Summary, room/4)
	room -= used
	_, stdOutSize = jsonPrefix(result.StdOut, room)
	job.Result.StdErr, used = jsonPrefix(result.StdErr, max(room/2, room-stdOutSize))
	room -= used
	job.Result.StdOut, _ = jsonPrefix(result.StdOut, room)

	return json.Marshal(job)
}

// jsonPrefix returns the longest start of s that takes at most limit bytes in a JSON
// string, and how many bytes that is.
func jsonPrefix(s string, limit int) (string, int) {
	size := 0
	for i, r := range s {
		n := utf8.RuneLen(r)
		switch {
		case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
			n = 2
		case r < ' ' || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029' || r == utf8.RuneError:
			n = 6 // \u003c; for an invalid byte, only some Go versions write \ufffd
		}
		if size+n > limit {
			return s[:i], size
		}
		size += n
	}
	return s, size
}

func (c *Client) buildErrText(execErr error, stdOut, stdErr *CapacityBuffer) string {
	errs := make([]string, 0, 3)

	if execErr != nil {
		errs = append(errs, execErr.Error())
	}
	if stdOut.HasOverflow() {
		errs = append(errs, fmt.Sprintf("overflow of stdOut buffer: %s", stdOut.GetOverflowMessage()))
	}
	if stdErr.HasOverflow() {
		errs = append(errs, fmt.Sprintf("overflow of stdErr buffer: %s", stdErr.GetOverflowMessage()))
	}

	return strings.Join(errs, ", ")
}

func (c *Client) rmScript(scriptPath string) {
	err := os.Remove(scriptPath)
	if err != nil {
		c.Errorf("failed to delete script %s: %v", scriptPath, err)
	} else {
		c.Debugf("deleted script %s after execution", scriptPath)
	}
}

// isAllowed returns true if a given command passes configured restrictions.
func (c *Client) isAllowed(cmd string) bool {
	allowMatch := matchRegexp(cmd, c.configHolder.RemoteCommands.AllowRegexp)
	denyMatch := matchRegexp(cmd, c.configHolder.RemoteCommands.DenyRegexp)
	switch c.configHolder.RemoteCommands.Order {
	case allowDenyOrder:
		if !allowMatch {
			return false
		}
		return !denyMatch
	case denyAllowOrder:
		if allowMatch {
			return true
		}
		return !denyMatch
	}
	return false
}

func (c *Client) ToUTF8(b []byte, decoder *encoding.Decoder) string {
	if decoder == nil {
		return string(b)
	}

	decoded, err := decoder.Bytes(b)
	if err != nil {
		// just log and return original
		c.Infof("could not convert cmd output to UTF-8: %v", err)
		return string(b)
	}

	return string(decoded)
}

// matchRegexp returns true if a given command matches at least one of given regular expressions.
func matchRegexp(cmd string, regexpList []*regexp.Regexp) bool {
	for _, regx := range regexpList {
		if regx.MatchString(cmd) {
			return true
		}
	}
	return false
}

type CapacityBuffer struct {
	data        []byte
	capacity    int
	hasOverflow bool
}

func (b *CapacityBuffer) HasOverflow() bool {
	return b.hasOverflow
}

func (b *CapacityBuffer) GetOverflowMessage() string {
	return fmt.Sprintf("maximum send_back_limit of %d bytes exceeded", b.capacity)
}

func (b *CapacityBuffer) Write(p []byte) (n int, err error) {
	freeCapacity := b.capacity - len(b.data)

	// do not write to buffer if no space left
	if len(p) > freeCapacity {
		b.data = append(b.data, p[:freeCapacity]...)
		b.hasOverflow = true
		return len(p), nil
	}

	b.data = append(b.data, p...)

	return len(p), nil
}

func (b *CapacityBuffer) String() string {
	return string(b.data)
}

func (b *CapacityBuffer) Bytes() []byte {
	return b.data
}

// SummaryBuffer extracts everything between <summary> and </summary> from io.Writer stream
type SummaryBuffer struct {
	io.Writer

	closer io.Closer
	done   chan struct{}

	mtx     sync.Mutex
	summary bytes.Buffer
}

func NewSummaryBuffer() *SummaryBuffer {
	r, w := io.Pipe()

	s := &SummaryBuffer{
		Writer: w,

		done:   make(chan struct{}),
		closer: w,
	}

	go s.process(r)

	return s
}

func (s *SummaryBuffer) GetSummary() []byte {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	return s.summary.Bytes()
}

func (s *SummaryBuffer) process(r io.Reader) {
	defer close(s.done)

	// Not a bufio.Scanner: that gives up on a line above 64 KB. Nothing would read the
	// pipe any more, and the command would block while it writes its output.
	reader := bufio.NewReaderSize(r, 64*1024)
	insideSummary := false
	for {
		line, isPrefix, err := reader.ReadLine()
		if err != nil {
			return
		}
		for len(line) > 0 {
			if insideSummary {
				idx := bytes.Index(bytes.ToLower(line), summaryEnd)
				if idx != -1 {
					s.write(line[:idx])
					line = line[idx+len(summaryEnd):]
					insideSummary = false
				} else {
					s.write(line)
					break
				}
			} else {
				idx := bytes.Index(bytes.ToLower(line), summaryStart)
				if idx != -1 {
					line = line[idx+len(summaryStart):]
					insideSummary = true
				} else {
					break
				}
			}
		}
		if insideSummary && !isPrefix {
			s.write([]byte("\n"))
		}
	}
}

// Stop closes and waits for writing to finish
func (s *SummaryBuffer) Stop() {
	s.closer.Close()

	<-s.done
}

func (s *SummaryBuffer) write(data []byte) {
	s.mtx.Lock()
	defer s.mtx.Unlock()

	s.summary.Write(data)
}

// LimitedWriter writes to Writer, decoded to UTF-8 if Decoder is set, until Limit bytes
// are written or Writer fails. It never returns an error: it carries the live output of a
// command, and an error would end the command when the connection is lost. The output is
// still in the job result.
type LimitedWriter struct {
	io.Writer
	Decoder *encoding.Decoder
	Limit   int

	// undecoded is the start of a character that the last Write ended in, such as the
	// first byte of a two-byte Big5 character. It is decoded with the rest of the
	// character in the next Write.
	undecoded []byte
}

func (w *LimitedWriter) Write(p []byte) (int, error) {
	originalLen := len(p)
	if w.Decoder != nil {
		src := p
		if len(w.undecoded) > 0 {
			src = append(w.undecoded, p...)
		}
		decoded, n, err := decodeWholeCharacters(w.Decoder, src)
		if err != nil {
			w.Limit = 0
			return originalLen, nil
		}
		w.undecoded = append([]byte(nil), src[n:]...)
		p = decoded
	}
	toWrite := len(p)
	if w.Limit < toWrite {
		toWrite = w.Limit
	}
	if toWrite == 0 {
		return originalLen, nil
	}
	n, err := w.Writer.Write(p[:toWrite])
	w.Limit -= n
	if err != nil {
		w.Limit = 0
	}
	return originalLen, nil
}

// decodeWholeCharacters decodes src up to a character that src ends in the middle of,
// and returns the result and how many bytes of src it used.
func decodeWholeCharacters(d *encoding.Decoder, src []byte) ([]byte, int, error) {
	// a byte decodes to at most 3 bytes of UTF-8 (U+FFFD for an invalid byte)
	dst := make([]byte, 3*len(src)+utf8.UTFMax)
	var decoded []byte
	used := 0
	for {
		nDst, nSrc, err := d.Transform(dst, src[used:], false)
		decoded = append(decoded, dst[:nDst]...)
		used += nSrc
		switch err {
		case transform.ErrShortDst:
			if nDst == 0 && nSrc == 0 {
				dst = make([]byte, 2*len(dst))
			}
		case transform.ErrShortSrc:
			// the rest is the start of a character
			return decoded, used, nil
		default:
			return decoded, used, err
		}
	}
}
