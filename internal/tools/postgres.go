package tools

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrInvalidDSN is returned by ParsePostgresDSN. The usual reason is a password
// put into a DSN as it is.
var ErrInvalidDSN = errors.New("not a valid DSN: special characters in user name and password must be percent-encoded in a URL, and quoted in a keyword/value string")

// ParsePostgresDSN is pgxpool.ParseConfig whose errors don't have the DSN or
// parts of its password.
func ParsePostgresDSN(dsn string) (*pgxpool.Config, error) {
	conf, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, hideDSN(err)
	}
	// With "@" in a password which is not encoded the rest of the password
	// becomes a part of the host, and errors about connecting show it.
	hosts := []string{conf.ConnConfig.Host}
	for _, fallback := range conf.ConnConfig.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		// "@" at the start is an abstract Unix socket.
		if strings.LastIndex(host, "@") > 0 {
			return nil, ErrInvalidDSN
		}
	}
	return conf, nil
}

// hideDSN removes the DSN from an error of pgx: it hides only passwords it can
// recognize, and a malformed DSN is where it can't.
func hideDSN(err error) error {
	if parseErr := (*pgconn.ParseConfigError)(nil); !errors.As(err, &parseErr) {
		return err
	}
	// The format is "cannot parse `<DSN>`: <reason>".
	msg := err.Error()
	i := strings.LastIndex(msg, "`: ")
	if i < 0 {
		return ErrInvalidDSN
	}
	reason := msg[i+len("`: "):]
	if strings.HasPrefix(reason, "failed to parse as ") { // Has parts of the DSN.
		return ErrInvalidDSN
	}
	return fmt.Errorf("not a valid DSN: %s", reason)
}
