package rawdevice

import "github.com/centrifugal/centrifugo/v6/internal/metrics"

// The helpers below are nil safe: raw device unit tests may run without
// metrics.Init, in which case the exported metrics variables are nil.

func metricsSetConnections(total, unauthenticated int) {
	if metrics.RawDeviceConnections != nil {
		metrics.RawDeviceConnections.Set(float64(total))
	}
	if metrics.RawDeviceUnauthenticatedConnections != nil {
		metrics.RawDeviceUnauthenticatedConnections.Set(float64(unauthenticated))
	}
}

func metricsConnectionAccepted() {
	if metrics.RawDeviceConnectionsTotal != nil {
		metrics.RawDeviceConnectionsTotal.Inc()
	}
}

func metricsAuthResult(result string) {
	if metrics.RawDeviceAuthTotal != nil {
		metrics.RawDeviceAuthTotal.WithLabelValues(result).Inc()
	}
}

func metricsMessage(direction string) {
	if metrics.RawDeviceMessagesTotal != nil {
		metrics.RawDeviceMessagesTotal.WithLabelValues(direction).Inc()
	}
}

func metricsDropped(reason string) {
	if metrics.RawDeviceDroppedTotal != nil {
		metrics.RawDeviceDroppedTotal.WithLabelValues(reason).Inc()
	}
}

func metricsSlowConsumerClosed() {
	if metrics.RawDeviceSlowConsumerClosedTotal != nil {
		metrics.RawDeviceSlowConsumerClosedTotal.Inc()
	}
}

func metricsCommandSubscriptionOpened() {
	if metrics.RawDeviceCommandSubscriptions != nil {
		metrics.RawDeviceCommandSubscriptions.Inc()
	}
}

func metricsCommandSubscriptionClosed() {
	if metrics.RawDeviceCommandSubscriptions != nil {
		metrics.RawDeviceCommandSubscriptions.Dec()
	}
}

func metricsAggregatePublish(result string) {
	if metrics.RawDeviceAggregatePublishTotal != nil {
		metrics.RawDeviceAggregatePublishTotal.WithLabelValues(result).Inc()
	}
}
