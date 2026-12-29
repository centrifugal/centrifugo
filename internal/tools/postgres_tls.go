package tools

import (
	"crypto/tls"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SetPostgresTLS makes all connections of the pool config use tlsConfig, whatever
// sslmode of the DSN is. Setting only ConnConfig.TLSConfig is not enough: for the
// default sslmode (prefer) pgx keeps a fallback without TLS for each host, used
// when the TLS connection fails.
//
// Without a server name in tlsConfig the certificate is checked for the host
// connected to.
func SetPostgresTLS(conf *pgxpool.Config, tlsConfig *tls.Config) {
	c := &conf.ConnConfig.Config
	forHost := func(host string) *tls.Config {
		t := tlsConfig.Clone()
		if t.ServerName == "" && !t.InsecureSkipVerify && !strings.HasPrefix(host, "/") {
			t.ServerName = host
		}
		return t
	}
	type address struct {
		host string
		port uint16
	}
	c.TLSConfig = forHost(c.Host)
	seen := map[address]struct{}{{c.Host, c.Port}: {}}
	var fallbacks []*pgconn.FallbackConfig
	for _, f := range c.Fallbacks {
		addr := address{f.Host, f.Port}
		if _, ok := seen[addr]; ok {
			continue // The same host with another TLS mode.
		}
		seen[addr] = struct{}{}
		fallback := *f
		fallback.TLSConfig = forHost(f.Host)
		fallbacks = append(fallbacks, &fallback)
	}
	c.Fallbacks = fallbacks
}
