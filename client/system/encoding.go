package system

import (
	"fmt"
	"regexp"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"

	chshare "github.com/openrport/openrport/share"
	"github.com/openrport/openrport/share/clientconfig"
)

var (
	codePageRegexp = regexp.MustCompile(`(\d+)`)
	// mapping for code pages that do not match IANA names. Numbers like 437 or 850
	// are IANA aliases already. The Windows entries are the ANSI and OEM code pages
	// that Windows uses by default for some language, e.g. 950 for Traditional
	// Chinese, and that golang.org/x/text supports.
	codePageToIANAMapping = map[string]string{
		"65000": "utf-7",
		"65001": "utf-8",
		"874":   "windows-874",
		"932":   "shift_jis",
		"936":   "gbk",
		"949":   "euc-kr",
		"950":   "big5",
		"1250":  "windows-1250",
		"1251":  "windows-1251",
		"1252":  "windows-1252",
		"1253":  "windows-1253",
		"1254":  "windows-1254",
		"1255":  "windows-1255",
		"1256":  "windows-1256",
		"1257":  "windows-1257",
		"1258":  "windows-1258",
	}

	detectEncodingCmd              = []string{"/c", "chcp"}
	detectEncodingPowershellInput  = []string{"-Command", "[System.Text.Encoding]::Default.CodePage"}
	detectEncodingPowershellOutput = []string{"-Command", "[Console]::OutputEncoding.CodePage"}
)

func detectEncodingByCHCPOutput(chcpOut string) (encoding.Encoding, error) {
	m := codePageRegexp.FindStringSubmatch(chcpOut)
	if len(m) < 2 {
		return nil, fmt.Errorf("could not parse 'chcp' command output: could not find Code Page number in: %q", chcpOut)
	}

	codePage := m[1]
	iana := getIANAByCodePage(codePage)

	// utf-8 is used by default, no need to return encoding
	if iana == "utf-8" {
		return nil, nil
	}

	enc, err := ianaindex.IANA.Encoding(iana)
	if err != nil {
		return nil, fmt.Errorf("could not get Encoding by IANA name using detected Code Page %s: %v", codePage, err)
	}

	if enc == nil {
		return nil, fmt.Errorf("encoding with Code Page %s is not supported", codePage)
	}

	return enc, nil
}

func getIANAByCodePage(codePage string) string {
	if v, ok := codePageToIANAMapping[codePage]; ok {
		return v
	}

	return codePage
}

func detectEncodingCommand(interpreter Interpreter) ([]string, []string) {
	switch {
	case interpreter.Matches(chshare.CmdShell, false):
		return detectEncodingCmd, nil // nil output encoding implies it's the same as input
	case interpreter.Matches(chshare.PowerShell, false):
		return detectEncodingPowershellInput, detectEncodingPowershellOutput
	default:
		return nil, nil
	}
}

type ShellEncoding struct {
	InputEncoding  encoding.Encoding
	OutputEncoding encoding.Encoding
}

func EncodingFromConfig(config clientconfig.InterpreterAliasEncoding) (*ShellEncoding, error) {
	inputEncoding, err := ianaindex.IANA.Encoding(config.InputEncoding)
	if err != nil {
		return nil, fmt.Errorf("invalid input encoding %q: %w", config.InputEncoding, err)
	}
	outputEncoding, err := ianaindex.IANA.Encoding(config.OutputEncoding)
	if err != nil {
		return nil, fmt.Errorf("invalid output encoding %q: %w", config.OutputEncoding, err)
	}
	return &ShellEncoding{
		InputEncoding:  inputEncoding,
		OutputEncoding: outputEncoding,
	}, nil
}

func (e *ShellEncoding) GetInputEncoder() *encoding.Encoder {
	if e == nil {
		return nil
	}
	if e.InputEncoding == nil {
		return nil
	}
	return e.InputEncoding.NewEncoder()
}

func (e *ShellEncoding) GetOutputDecoder() *encoding.Decoder {
	if e == nil {
		return nil
	}
	if e.OutputEncoding == nil {
		return nil
	}
	return e.OutputEncoding.NewDecoder()
}

func (e *ShellEncoding) String() string {
	if e == nil {
		return "utf-8"
	}
	inputEncodingString := "utf-8"
	if e.InputEncoding != nil {
		inputEncodingString = fmt.Sprint(e.InputEncoding)
	}
	outputEncodingString := "utf-8"
	if e.OutputEncoding != nil {
		outputEncodingString = fmt.Sprint(e.OutputEncoding)
	}
	if inputEncodingString == outputEncodingString {
		return inputEncodingString
	}
	return fmt.Sprintf("input: %s, output: %s", inputEncodingString, outputEncodingString)
}
