package security

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRandomToken(t *testing.T) {
	token, err := NewRandomToken(64)
	require.NoError(t, err)

	assert.Len(t, token, 64)
	for _, c := range token {
		assert.True(t, strings.ContainsRune(chars, c), "unexpected character %q", c)
	}
}

func TestNewRandomTokenSkipsBiasedBytes(t *testing.T) {
	// 255 and 248 are >= maxUnbiased and must be skipped instead of wrapping
	// around to chars[7] and chars[0]; 62 and 247 map to chars[0] and chars[61].
	src := bytes.NewReader([]byte{255, 248, 0, 61, 62, 247, 1, 2})

	token, err := newRandomToken(src, 4)
	require.NoError(t, err)
	assert.Equal(t, "0Z0Z", token)
}

func TestNewRandomTokenReadError(t *testing.T) {
	_, err := newRandomToken(bytes.NewReader([]byte{1, 2}), 4)
	assert.Error(t, err)
}
