package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/centrifugal/centrifugo/v6/internal/metrics"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

func TestHTTPServerInstrumentation_MethodLabel(t *testing.T) {
	require.NoError(t, metrics.Init(metrics.Config{Registerer: prometheus.NewRegistry()}))

	const pattern = "/test_method_label"
	mux := http.NewServeMux()
	mux.Handle(pattern, HTTPServerInstrumentation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))
	send := func(method string) {
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, pattern, nil))
	}
	count := func(method string) float64 {
		return testutil.ToFloat64(metrics.HTTPRequestsTotal.WithLabelValues(pattern, method, "204"))
	}

	send(http.MethodGet)
	send(http.MethodPost)
	send(http.MethodConnect) // WebSocket over HTTP/2.
	require.Equal(t, 1.0, count(http.MethodGet))
	require.Equal(t, 1.0, count(http.MethodPost))
	require.Equal(t, 1.0, count(http.MethodConnect))

	// A client may send any token as a method: these must not add a series each.
	before := testutil.CollectAndCount(metrics.HTTPRequestsTotal)
	for _, method := range []string{"M1", "M2", "get", "GETT"} {
		send(method)
	}
	require.Equal(t, before+1, testutil.CollectAndCount(metrics.HTTPRequestsTotal))
	require.Equal(t, 4.0, count("other"))
}
