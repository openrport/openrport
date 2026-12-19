package random

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestString(t *testing.T) {
	assert.Regexp(t, `^[0-9a-f]{64}$`, Hex(64))
	assert.Regexp(t, `^[a-z0-9]{12}$`, AlphaNum(12))
	assert.Regexp(t, `^[0-9]{6}$`, Code(6))
	assert.Equal(t, "", String(0, num))
}

func TestStringUsesWholeCharset(t *testing.T) {
	// With 1000 draws, missing any of the 10 digits has a probability of ~1e-45.
	s := Code(1000)
	for _, c := range num {
		assert.True(t, strings.ContainsRune(s, c), "digit %q never generated", c)
	}
}
