package cli

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/config"
	"github.com/centrifugal/centrifugo/v6/internal/jwtverify"

	"github.com/stretchr/testify/require"
)

// Tokens made by gentoken and gensubtoken must pass the checks of the
// configuration they were made for.
func TestGenerateTokenPassesVerification(t *testing.T) {
	tests := []struct {
		name           string
		issuer         string
		audience       string
		expectedClaims []string
	}{
		{name: "no issuer and audience"},
		{name: "issuer", issuer: "my-app", expectedClaims: []string{"iss"}},
		{name: "audience", audience: "centrifugo", expectedClaims: []string{"aud"}},
		{name: "issuer and audience", issuer: "my-app", audience: "centrifugo", expectedClaims: []string{"iss", "aud"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verifierConfig := jwtverify.VerifierConfig{
				HMACSecretKey: "test",
				Issuer:        tt.issuer,
				Audience:      tt.audience,
			}
			cfg := config.DefaultConfig()

			token, err := generateToken(verifierConfig, "42", 60)
			require.NoError(t, err)
			user, claims, err := parseAndVerifyToken(verifierConfig, cfg, token)
			require.NoError(t, err)
			require.Equal(t, "42", user)
			requireTokenClaims(t, claims, tt.expectedClaims)

			subToken, err := generateSubToken(verifierConfig, "42", "chat", 60)
			require.NoError(t, err)
			user, channel, claims, err := parseAndVerifySubToken(verifierConfig, cfg, subToken)
			require.NoError(t, err)
			require.Equal(t, "42", user)
			require.Equal(t, "chat", channel)
			requireTokenClaims(t, claims, tt.expectedClaims)
		})
	}
}

// requireTokenClaims checks that iss and aud are only there when expected.
func requireTokenClaims(t *testing.T, claims []byte, expected []string) {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(claims, &m))
	for _, name := range []string{"iss", "aud"} {
		if slices.Contains(expected, name) {
			require.Contains(t, m, name)
		} else {
			require.NotContains(t, m, name)
		}
	}
}
