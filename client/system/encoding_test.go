package system

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"

	chshare "github.com/openrport/openrport/share"
)

func TestDetectCmdOutputEncoding(t *testing.T) {
	testCases := []struct {
		Name         string
		CmdOutput    string
		WantEncoding encoding.Encoding
		WantErr      error
	}{
		{
			Name:         "Code page 850",
			CmdOutput:    "Aktive Codepage: 850.",
			WantEncoding: charmap.CodePage850,
		},
		{
			Name:      "utf-7",
			CmdOutput: "Active code page: 65000.",
			WantErr:   fmt.Errorf("encoding with Code Page %s is not supported", "65000"),
		},
		{
			Name:      "not supported",
			CmdOutput: "Active code page: 869.",
			WantErr:   fmt.Errorf("encoding with Code Page %s is not supported", "869"),
		},
		{
			Name:         "utf-8",
			CmdOutput:    "Active code page: 65001.",
			WantEncoding: nil,
		},
		{
			Name:         "Code page 437",
			CmdOutput:    "Active code page: 437.",
			WantEncoding: charmap.CodePage437,
		},
		{
			Name:         "Code page 1252",
			CmdOutput:    "Active Codepage: 1252.",
			WantEncoding: charmap.Windows1252,
		},
		{
			Name:         "Code page 1251",
			CmdOutput:    "Active code page: 1251.",
			WantEncoding: charmap.Windows1251,
		},
		{
			Name:         "Code page 874",
			CmdOutput:    "Active code page: 874.",
			WantEncoding: charmap.Windows874,
		},
		{
			Name:         "Code page 932",
			CmdOutput:    "Active code page: 932.",
			WantEncoding: japanese.ShiftJIS,
		},
		{
			Name:         "Code page 936",
			CmdOutput:    "Active code page: 936.",
			WantEncoding: simplifiedchinese.GBK,
		},
		{
			Name:         "Code page 949",
			CmdOutput:    "Active code page: 949.",
			WantEncoding: korean.EUCKR,
		},
		{
			// what chcp prints on Traditional Chinese Windows, in code page 950
			Name:         "Code page 950",
			CmdOutput:    "\xa8\xcf\xa5\xce\xa4\xa4\xaa\xba\xa6r\xbdX\xad\xb6: 950",
			WantEncoding: traditionalchinese.Big5,
		},
		{
			Name:      "unknown",
			CmdOutput: "Active code page: 720.",
			WantErr:   fmt.Errorf("could not get Encoding by IANA name using detected Code Page %s: %v", "720", errors.New("ianaindex: invalid encoding name")),
		},
		{
			Name:      "invalid",
			CmdOutput: "some unknown output",
			WantErr:   fmt.Errorf("could not parse 'chcp' command output: could not find Code Page number in: %q", "some unknown output"),
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			gotEnc, gotErr := detectEncodingByCHCPOutput(tc.CmdOutput)
			assert.Equal(t, tc.WantErr, gotErr)
			assert.Equal(t, tc.WantEncoding, gotEnc)
		})
	}
}

func TestCodePage950ScriptAndOutput(t *testing.T) {
	enc, err := detectEncodingByCHCPOutput("Active code page: 950.")
	require.NoError(t, err)
	shellEncoding := &ShellEncoding{InputEncoding: enc, OutputEncoding: enc}

	script, err := shellEncoding.GetInputEncoder().Bytes([]byte("echo 測試"))
	require.NoError(t, err)
	assert.Equal(t, []byte("echo \xb4\xfa\xb8\xd5"), script)

	output, err := shellEncoding.GetOutputDecoder().Bytes([]byte("Microsoft Windows [\xaa\xa9\xa5\xbb 10.0.26200.10251]"))
	require.NoError(t, err)
	assert.Equal(t, "Microsoft Windows [版本 10.0.26200.10251]", string(output))
}

func TestDetectEncodingCommand(t *testing.T) {
	testCases := []struct {
		Interpreter string
		WantInput   []string
		WantOutput  []string
	}{
		{
			Interpreter: chshare.CmdShell,
			WantInput:   detectEncodingCmd,
			WantOutput:  nil,
		},
		{
			Interpreter: chshare.PowerShell,
			WantInput:   detectEncodingPowershellInput,
			WantOutput:  detectEncodingPowershellOutput,
		},
		{
			Interpreter: chshare.UnixShell,
			WantInput:   nil,
			WantOutput:  nil,
		},
		{
			Interpreter: chshare.Tacoscript,
			WantInput:   nil,
			WantOutput:  nil,
		},
		{
			Interpreter: `C:\Program Files\PowerShell\7\pwsh.exe`,
			WantInput:   detectEncodingPowershellInput,
			WantOutput:  detectEncodingPowershellOutput,
		},
		{
			Interpreter: `C:\Program Files\Git\bin\bash.exe`,
			WantInput:   nil,
			WantOutput:  nil,
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.Interpreter, func(t *testing.T) {
			t.Parallel()

			interpreter := Interpreter{
				InterpreterNameFromInput: tc.Interpreter,
			}

			gotInput, gotOutput := detectEncodingCommand(interpreter)
			assert.Equal(t, tc.WantInput, gotInput)
			assert.Equal(t, tc.WantOutput, gotOutput)
		})
	}
}
