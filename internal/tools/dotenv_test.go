package tools

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadDotEnvMalformed(t *testing.T) {
	for _, tt := range []struct {
		name, content, line string
	}{
		{"first line", "A=\"x\" \"topsecret\"\nB=1\n", "line 1,"},
		{"after comments and blank lines", "# c\n\nA=1\n\n# c\nB=\"x\" \"topsecret\"\nC=1\n", "line 6,"},
		{"after multiline value", "A=\"1\n2\n3\"\nB-B=topsecret\nC=1\n", "line 4,"},
		{"no equals sign", "A=1\ntopsecret\nC=1\n", "line 2,"},
		{"never closed quote", "A=1\nB=\"topsecret\nC=1\n", "line 2,"},
		{"quote closed by the next value", "A=1\nB=\"topsecret\nC=\"x\"\nD=1\n", "line 2,"},
		{"last line without newline", "A=1\nB=\"topsecret", "line 2,"},
		{"windows newlines", "A=1\r\nB=\"x\" \"topsecret\"\r\n", "line 2,"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			require.NoError(t, os.WriteFile(".env", []byte(tt.content), 0o600))
			loaded, err := LoadDotEnv()
			require.False(t, loaded)
			require.ErrorContains(t, err, tt.line)
			require.NotContains(t, err.Error(), "topsecret")
		})
	}
}

func TestLoadDotEnvDoesNotOverride(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("DOTENV_TEST_SET", "from_env")
	t.Setenv("DOTENV_TEST_EMPTY", "")
	t.Setenv("DOTENV_TEST_NEW", "") // Registers the cleanup.
	require.NoError(t, os.Unsetenv("DOTENV_TEST_NEW"))
	require.NoError(t, os.WriteFile(".env", []byte("DOTENV_TEST_SET=a\nDOTENV_TEST_EMPTY=b\nDOTENV_TEST_NEW=c\n"), 0o600))
	loaded, err := LoadDotEnv()
	require.NoError(t, err)
	require.True(t, loaded)
	require.Equal(t, "from_env", os.Getenv("DOTENV_TEST_SET"))
	require.Empty(t, os.Getenv("DOTENV_TEST_EMPTY"))
	require.Equal(t, "c", os.Getenv("DOTENV_TEST_NEW"))
}

func TestLoadDotEnvReadError(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir(".env", 0o700))
	_, err := LoadDotEnv()
	require.ErrorContains(t, err, ".env")
}
