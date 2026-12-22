package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An error about a JSON value has the name of the variable and the reason, not
// the whole value.
func TestEnvParseError(t *testing.T) {
	for name, value := range map[string]string{
		"wrong type": `[{"name":"kafka","enabled":"yes","kafka":{"topics":["some_topic"]}}]`,
		"not closed": `[{"name":"kafka","kafka":{"topics":["some_topic"]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CENTRIFUGO_CONSUMERS", value)
			_, _, err := GetConfig(nil, "")
			require.ErrorContains(t, err, "CENTRIFUGO_CONSUMERS")
			require.NotContains(t, err.Error(), "some_topic")
		})
	}
}
