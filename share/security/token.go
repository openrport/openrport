package security

import (
	"crypto/rand"
	"io"
)

const chars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// maxUnbiased is the largest multiple of len(chars) that fits in a byte. Random
// bytes at or above it are discarded, otherwise b%len(chars) would make the
// first 256%len(chars) characters more likely than the others.
const maxUnbiased = 256 - 256%len(chars)

// NewRandomToken returns a random string of the given length whose characters
// are drawn uniformly from chars using crypto/rand.
func NewRandomToken(length int) (string, error) {
	return newRandomToken(rand.Reader, length)
}

func newRandomToken(r io.Reader, length int) (string, error) {
	token := make([]byte, 0, length)
	buf := make([]byte, length)
	for len(token) < length {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) < maxUnbiased && len(token) < length {
				token = append(token, chars[int(b)%len(chars)])
			}
		}
	}

	return string(token), nil
}
