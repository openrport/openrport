package clientconfig

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Clients and servers built with Go < 1.21 (rport 0.9.14 and earlier) encode a
// regexp.Regexp as {}, Go >= 1.21 as its pattern. Both must decode, and the
// compiled regexps must not be encoded at all.
func TestCommandsConfigJSONAcrossGoVersions(t *testing.T) {
	payloads := map[string]string{
		"go < 1.21":  `{"remote_commands":{"allow":["^/usr/bin/.*"],"deny":["(;)"],"allow_regexp":[{}],"deny_regexp":[{}]}}`,
		"go >= 1.21": `{"remote_commands":{"allow":["^/usr/bin/.*"],"deny":["(;)"],"allow_regexp":["^/usr/bin/.*"],"deny_regexp":["(;)"]}}`,
		"without":    `{"remote_commands":{"allow":["^/usr/bin/.*"],"deny":["(;)"]}}`,
	}
	for name, payload := range payloads {
		t.Run(name, func(t *testing.T) {
			var c Config
			require.NoError(t, json.Unmarshal([]byte(payload), &c))
			assert.Equal(t, []string{"^/usr/bin/.*"}, c.RemoteCommands.Allow)
			assert.Equal(t, []string{"(;)"}, c.RemoteCommands.Deny)
		})
	}

	c := Config{RemoteCommands: CommandsConfig{
		Allow:       []string{"^/usr/bin/.*"},
		AllowRegexp: []*regexp.Regexp{regexp.MustCompile("^/usr/bin/.*")},
		DenyRegexp:  []*regexp.Regexp{regexp.MustCompile("(;)")},
	}}
	b, err := json.Marshal(c)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "_regexp")
	assert.Contains(t, string(b), `"allow":["^/usr/bin/.*"]`)
}
