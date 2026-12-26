package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestRecorderConnectionsDeliveryAndErrors(t *testing.T) {
	rec := NewRecorder()

	rec.ConnectionOpened()
	rec.ConnectionOpened()
	rec.ConnectionOpened()
	rec.ConnectionClosed()

	if got := rec.OpenConnections(); got != 2 {
		t.Fatalf("expected 2 open connections, got %d", got)
	}

	rec.IncMessagesPublished()
	for _, ms := range []time.Duration{
		1 * time.Millisecond,
		2 * time.Millisecond,
		4 * time.Millisecond,
		8 * time.Millisecond,
		20 * time.Millisecond,
	} {
		rec.RecordDelivery(ms)
	}

	rec.RecordHTTPStatus(200)
	rec.RecordHTTPStatus(400)
	rec.RecordHTTPStatus(503) // also increments http_5xx error counter
	rec.IncError(ErrWSAuth)

	snap := rec.Snapshot("server-1")
	if snap.OpenConnections != 2 || snap.PeakOpenConnections != 3 || snap.ConnectionsOpenedTotal != 3 {
		t.Fatalf("unexpected connection metrics: %+v", snap)
	}
	if snap.MessagesPublishedTotal != 1 || snap.MessagesDeliveredTotal != 5 {
		t.Fatalf("unexpected message metrics: %+v", snap)
	}
	if snap.DeliveryTime.Count != 5 || snap.DeliveryTime.MinMs != 1 || snap.DeliveryTime.P50Ms != 4 || snap.DeliveryTime.MaxMs != 20 {
		t.Fatalf("unexpected delivery latency summary: %+v", snap.DeliveryTime)
	}
	if snap.ErrorsTotal != 2 || snap.ErrorsByKind[ErrHTTP5xx] != 1 || snap.ErrorsByKind[ErrWSAuth] != 1 {
		t.Fatalf("unexpected error metrics: total=%d byKind=%v", snap.ErrorsTotal, snap.ErrorsByKind)
	}

	prom := rec.Prometheus("server-1")
	for _, want := range []string{
		"chat_open_connections 2",
		"chat_peak_open_connections 3",
		"chat_messages_delivered_total 5",
		"chat_message_delivery_duration_ms_count 5",
		`chat_errors_total{kind="http_5xx"} 1`,
		`chat_errors_total{kind="ws_auth"} 1`,
	} {
		if !strings.Contains(prom, want) {
			t.Fatalf("expected Prometheus exposition to contain %q, got:\n%s", want, prom)
		}
	}
}
