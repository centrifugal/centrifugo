package tools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParsePostgresDSNHidesPassword(t *testing.T) {
	for dsn, want := range map[string]string{
		"postgres://u:s3/cret%zz@h/db":                     "percent-encoded",
		"postgres://u:s3 cret@h/db":                        "percent-encoded",
		"postgres://u:s3@cret@h/db":                        "percent-encoded",
		"postgres://u:s3@cret@h1,h2/db":                    "percent-encoded",
		"postgres://u:s3/cret@h/db":                        "invalid port",
		"postgres://u:s3`:cret@h:99999/db":                 "invalid port",
		"host=h password=s3 cret dbname=d":                 "quoted",
		"host=h password='s3'cret' dbname=d":               "quoted",
		"u:s3cret@h/db":                                    "quoted",
		"postgres://u:s3cret@h/db?pool_max_conns=abc":      "cannot parse pool_max_conns",
		"postgres://u:s3cret@h/db?sslmode=bad":             "sslmode is invalid",
		"postgres://u:s3cret@h/db?target_session_attrs=xx": "unknown target_session_attrs value",
	} {
		_, err := ParsePostgresDSN(dsn)
		require.ErrorContains(t, err, want, dsn)
		require.NotContains(t, err.Error(), "s3", dsn)
		require.NotContains(t, err.Error(), "cret", dsn)
	}
}

func TestParsePostgresDSN(t *testing.T) {
	for _, dsn := range []string{
		"postgres://u:s3%40cr%2Fet@h1:1,h2:2/db", "host=h1 user=u password='s3@cr/et' dbname=db", "host=@/abstract user=u password=s3@cr/et",
	} {
		conf, err := ParsePostgresDSN(dsn)
		require.NoError(t, err, dsn)
		require.Equal(t, "s3@cr/et", conf.ConnConfig.Password)
	}
}
