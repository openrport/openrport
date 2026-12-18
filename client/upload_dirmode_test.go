package chclient

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/openrport/openrport/share/files"
)

func TestDirModeFor(t *testing.T) {
	cases := map[os.FileMode]os.FileMode{
		0:    0755,
		0400: 0500,
		0600: 0700,
		0640: 0750,
		0644: 0755,
		0664: 0775,
		0700: 0700,
		0744: 0755,
		0755: 0755,
	}
	for fileMode, wantDirMode := range cases {
		assert.Equal(t, wantDirMode, dirModeFor(fileMode), "file mode %#o", fileMode)
	}
}

func TestRepairTempDirMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directories have no permission bits on Windows")
	}
	um := &UploadManager{Logger: testLog, FilesAPI: files.NewFileSystem()}

	for mode, want := range map[os.FileMode]os.FileMode{
		0640: 0700, // left behind by 0.9.14
		0644: 0700,
		0700: 0700,
		0755: 0755,
	} {
		dir := filepath.Join(t.TempDir(), "filepush")
		require.NoError(t, os.Mkdir(dir, 0700))
		require.NoError(t, os.Chmod(dir, mode))

		um.repairTempDirMode(dir)

		info, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode().Perm(), "directory mode %#o", mode)
	}
}
