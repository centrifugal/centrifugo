package consuming

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/centrifugal/centrifugo/v6/internal/configtypes"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/stretchr/testify/require"
)

// fakePostgres answers pings. Without cert it refuses TLS. It returns the DSN and
// a channel with an item for each connection which started: whether it uses TLS.
func fakePostgres(t *testing.T, cert *tls.Certificate) (string, <-chan bool) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	started := make(chan bool, 16)
	serve := func(conn net.Conn) {
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		isTLS := false
		backend := pgproto3.NewBackend(conn, conn)
		msg, err := backend.ReceiveStartupMessage()
		if err != nil {
			return
		}
		if _, ok := msg.(*pgproto3.SSLRequest); ok {
			if cert == nil {
				_, _ = conn.Write([]byte("N"))
			} else {
				_, _ = conn.Write([]byte("S"))
				conn = tls.Server(conn, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*cert}})
				isTLS = true
			}
			backend = pgproto3.NewBackend(conn, conn)
			if _, err = backend.ReceiveStartupMessage(); err != nil {
				return
			}
		}
		started <- isTLS
		backend.Send(&pgproto3.AuthenticationOk{})
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		for backend.Flush() == nil {
			m, err := backend.Receive()
			if err != nil {
				return
			}
			if _, ok := m.(*pgproto3.Query); ok {
				backend.Send(&pgproto3.EmptyQueryResponse{})
				backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn)
		}
	}()
	return "postgres://u:p@" + ln.Addr().String() + "/db", started
}

// The connection for partition notifications uses the TLS options too.
func TestPostgresConsumer_NotificationDSNUsesTLS(t *testing.T) {
	https := httptest.NewUnstartedServer(nil)
	https.StartTLS()
	defer https.Close()
	cert := https.TLS.Certificates[0]
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: https.Certificate().Raw})

	newConsumer := func(notificationDSN string) *PostgresConsumer {
		dsn, _ := fakePostgres(t, &cert)
		c, err := NewPostgresConsumer(PostgresConfig{
			DSN:                          dsn,
			OutboxTableName:              "outbox",
			PartitionNotificationChannel: "ch",
			PartitionNotificationDSN:     notificationDSN,
			TLS:                          configtypes.TLSConfig{Enabled: true, ServerCAPem: configtypes.PEMData(ca)},
		}, nil, &consumerCommon{name: "test"})
		require.NoError(t, err)
		t.Cleanup(func() {
			c.pool.Close()
			c.notifyPool.Close()
		})
		return c
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dsn, started := fakePostgres(t, &cert)
	require.NoError(t, newConsumer(dsn).notifyPool.Ping(ctx))
	require.True(t, <-started)

	dsn, started = fakePostgres(t, nil)
	require.ErrorContains(t, newConsumer(dsn).notifyPool.Ping(ctx), "refused TLS")
	require.Empty(t, started)
}
