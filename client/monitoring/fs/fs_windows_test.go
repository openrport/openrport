//go:build windows

package fs

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

// defineDosDevice creates a DOS device name that points at target until the test
// ends. The name is not a drive letter, so it cannot clash with real drives.
func defineDosDevice(t *testing.T, target string) *uint16 {
	t.Helper()
	name, err := windows.UTF16PtrFromString(fmt.Sprintf("RPORT_TEST_%d_%s", os.Getpid(), strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())))
	require.NoError(t, err)
	targetPath, err := windows.UTF16PtrFromString(target)
	require.NoError(t, err)

	require.NoError(t, windows.DefineDosDevice(windows.DDD_RAW_TARGET_PATH|windows.DDD_NO_BROADCAST_SYSTEM, name, targetPath))
	t.Cleanup(func() {
		// The name is unique to this test, so remove it by name. An exact-match
		// removal fails for long targets.
		_ = windows.DefineDosDevice(windows.DDD_REMOVE_DEFINITION|windows.DDD_NO_BROADCAST_SYSTEM, name, nil)
	})
	return name
}

func TestTryRetrieveRemoteDriveFSType(t *testing.T) {
	// Network share paths can be long. The redirector names below start after the
	// first 128 UTF-16 code units of the target.
	longPath := `\Device\` + strings.Repeat("x", 150)
	testCases := []struct {
		name   string
		target string
		want   string
	}{
		{name: "short SMB target", target: `\Device\LanmanRedirector\;Z:0000000000012345\server\share`, want: "smbfs"},
		{name: "long SMB target", target: longPath + `\LanmanRedirector\;Z:0000000000012345\server\share`, want: "smbfs"},
		{name: "long NFS target", target: longPath + `\MRxNfs\;Y:0000000000012345\server\export`, want: "nfs"},
		{name: "local volume", target: `\Device\HarddiskVolume3`, want: ""},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tryRetrieveRemoteDriveFSType(defineDosDevice(t, tc.target))
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestTryRetrieveRemoteDriveFSTypeTargetTooLong(t *testing.T) {
	// Longer than the buffer, but short enough for DefineDosDevice (about 4000).
	target := `\Device\LanmanRedirector\` + strings.Repeat("x", 2000)
	_, err := tryRetrieveRemoteDriveFSType(defineDosDevice(t, target))
	assert.ErrorIs(t, err, windows.ERROR_INSUFFICIENT_BUFFER)
}
