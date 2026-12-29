package tools

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestSetPostgresTLS(t *testing.T) {
	for _, sslmode := range []string{"", "disable", "allow", "prefer", "require"} {
		t.Run("sslmode_"+sslmode, func(t *testing.T) {
			dsn := "postgres://u:p@one:5432,two:5433/db"
			if sslmode != "" {
				dsn += "?sslmode=" + sslmode
			}
			conf, err := ParsePostgresDSN(dsn)
			require.NoError(t, err)
			SetPostgresTLS(conf, &tls.Config{MinVersion: tls.VersionTLS12})

			// Every host stays, once, with its own server name.
			c := conf.ConnConfig
			require.Equal(t, "one", c.Host)
			require.Equal(t, "one", c.TLSConfig.ServerName)
			require.Len(t, c.Fallbacks, 1)
			require.Equal(t, "two", c.Fallbacks[0].Host)
			require.Equal(t, uint16(5433), c.Fallbacks[0].Port)
			require.Equal(t, "two", c.Fallbacks[0].TLSConfig.ServerName)
		})
	}

	t.Run("server_name_of_config", func(t *testing.T) {
		conf, err := ParsePostgresDSN("postgres://u:p@one:5432/db")
		require.NoError(t, err)
		SetPostgresTLS(conf, &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "pg"})
		require.Equal(t, "pg", conf.ConnConfig.TLSConfig.ServerName)
		require.Empty(t, conf.ConnConfig.Fallbacks)
	})
}

// A server which refuses TLS must not get a startup message (user, database) in
// plain text.
func TestSetPostgresTLS_NoPlaintext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	messages := make(chan []byte, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				msg := make([]byte, 8) // SSLRequest is 8 bytes.
				if _, err := io.ReadFull(conn, msg); err != nil {
					return
				}
				messages <- msg
				_, _ = conn.Write([]byte("N"))
			}()
		}
	}()

	conf, err := ParsePostgresDSN("postgres://u:p@" + ln.Addr().String() + "/db")
	require.NoError(t, err)
	SetPostgresTLS(conf, &tls.Config{MinVersion: tls.VersionTLS12})
	pool, err := pgxpool.NewWithConfig(context.Background(), conf)
	require.NoError(t, err)
	defer pool.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.ErrorContains(t, pool.Ping(ctx), "refused TLS")

	sslRequest := []byte{0, 0, 0, 8, 4, 210, 22, 47}
	require.NotEmpty(t, messages)
	for len(messages) > 0 {
		require.Equal(t, sslRequest, <-messages)
	}
}
