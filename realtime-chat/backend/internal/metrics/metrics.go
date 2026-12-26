// Package metrics records live WebSocket open connections, end-to-end message
// delivery latency distributions, HTTP request classes, and categorized error counters,
// exposing both Prometheus text format and structured JSON snapshots.
package metrics

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const sampleRingSize = 4096

// Error categories tracked by Recorder.
const (
	ErrHTTP5xx    = "http_5xx"
	ErrWSUpgrade  = "ws_upgrade"
	ErrWSAuth     = "ws_auth"
	ErrWSFrame    = "ws_frame"
	ErrWSWrite    = "ws_write"
	ErrWSEviction = "ws_eviction"
	ErrPubSub     = "pubsub"
	ErrPresence   = "presence"
	ErrDB         = "db"
)

var histogramBoundsMs = [10]float64{1, 2.5, 5, 10, 25, 50, 100, 250, 500, 1000}

// LatencySummary holds summary statistics (in milliseconds) for message delivery times.
type LatencySummary struct {
	Count uint64  `json:"count"`
	AvgMs float64 `json:"avg_ms"`
	MinMs float64 `json:"min_ms"`
	P50Ms float64 `json:"p50_ms"`
	P95Ms float64 `json:"p95_ms"`
	P99Ms float64 `json:"p99_ms"`
	MaxMs float64 `json:"max_ms"`
}

// Snapshot represents an atomic point-in-time view of server metrics.
type Snapshot struct {
	InstanceID             string            `json:"instance_id,omitempty"`
	UptimeSeconds          float64           `json:"uptime_seconds"`
	OpenConnections        int64             `json:"open_connections"`
	PeakOpenConnections    int64             `json:"peak_open_connections"`
	ConnectionsOpenedTotal uint64            `json:"connections_opened_total"`
	MessagesPublishedTotal uint64            `json:"messages_published_total"`
	MessagesDeliveredTotal uint64            `json:"messages_delivered_total"`
	DeliveryTime           LatencySummary    `json:"delivery_time_ms"`
	ErrorsTotal            uint64            `json:"errors_total"`
	ErrorsByKind           map[string]uint64 `json:"errors_by_kind"`
	HTTPRequests           map[string]uint64 `json:"http_requests"`
}

// Recorder collects real-time operational metrics safely across concurrent goroutines.
type Recorder struct {
	startedAt time.Time

	openConns          atomic.Int64
	peakOpenConns      atomic.Int64
	connsOpenedTotal   atomic.Uint64
	msgsPublishedTotal atomic.Uint64
	msgsDeliveredTotal atomic.Uint64

	http2xx atomic.Uint64
	http4xx atomic.Uint64
	http5xx atomic.Uint64

	errHTTP5xx    atomic.Uint64
	errWSUpgrade  atomic.Uint64
	errWSAuth     atomic.Uint64
	errWSFrame    atomic.Uint64
	errWSWrite    atomic.Uint64
	errWSEviction atomic.Uint64
	errPubSub     atomic.Uint64
	errPresence   atomic.Uint64
	errDB         atomic.Uint64
	errOther      atomic.Uint64

	buckets [11]atomic.Uint64 // 10 finite bounds + +Inf

	latMu     sync.Mutex
	latCount  uint64
	latSumMs  float64
	latMinMs  float64
	latMaxMs  float64
	latRing   []float64
	latCursor int
}

// NewRecorder allocates a fresh metrics Recorder initialized at the current time.
func NewRecorder() *Recorder {
	return &Recorder{
		startedAt: time.Now(),
		latRing:   make([]float64, 0, sampleRingSize),
	}
}

// ConnectionOpened increments active open connections, updates peak concurrency,
// and increments total opened WebSocket connections.
func (r *Recorder) ConnectionOpened() {
	if r == nil {
		return
	}
	r.connsOpenedTotal.Add(1)
	cur := r.openConns.Add(1)
	for {
		peak := r.peakOpenConns.Load()
		if cur <= peak || r.peakOpenConns.CompareAndSwap(peak, cur) {
			break
		}
	}
}

// ConnectionClosed decrements active open connections, clamped at 0.
func (r *Recorder) ConnectionClosed() {
	if r == nil {
		return
	}
	for {
		cur := r.openConns.Load()
		if cur <= 0 {
			return
		}
		if r.openConns.CompareAndSwap(cur, cur-1) {
			return
		}
	}
}

// OpenConnections returns the current number of active WebSocket connections.
func (r *Recorder) OpenConnections() int64 {
	if r == nil {
		return 0
	}
	return r.openConns.Load()
}

// IncMessagesPublished increments the count of newly committed messages published for fan-out.
func (r *Recorder) IncMessagesPublished() {
	if r == nil {
		return
	}
	r.msgsPublishedTotal.Add(1)
}

// RecordDelivery records one completed end-to-end message delivery to a connected recipient socket.
func (r *Recorder) RecordDelivery(d time.Duration) {
	if r == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	ms := float64(d.Microseconds()) / 1000.0
	r.msgsDeliveredTotal.Add(1)

	placed := false
	for i, bound := range histogramBoundsMs {
		if ms <= bound {
			r.buckets[i].Add(1)
			placed = true
			break
		}
	}
	if !placed {
		r.buckets[len(histogramBoundsMs)].Add(1)
	}

	r.latMu.Lock()
	r.latCount++
	r.latSumMs += ms
	if r.latCount == 1 || ms < r.latMinMs {
		r.latMinMs = ms
	}
	if ms > r.latMaxMs {
		r.latMaxMs = ms
	}
	if len(r.latRing) < sampleRingSize {
		r.latRing = append(r.latRing, ms)
	} else {
		r.latRing[r.latCursor] = ms
		r.latCursor = (r.latCursor + 1) % sampleRingSize
	}
	r.latMu.Unlock()
}

// RecordHTTPStatus records a completed HTTP response by status code class.
// Status codes >= 500 also increment the http_5xx error counter automatically.
func (r *Recorder) RecordHTTPStatus(status int) {
	if r == nil {
		return
	}
	switch {
	case status >= 500:
		r.http5xx.Add(1)
		r.errHTTP5xx.Add(1)
	case status >= 400:
		r.http4xx.Add(1)
	default:
		r.http2xx.Add(1)
	}
}

// IncError increments the counter for the specified error kind.
func (r *Recorder) IncError(kind string) {
	if r == nil {
		return
	}
	switch kind {
	case ErrHTTP5xx:
		r.errHTTP5xx.Add(1)
	case ErrWSUpgrade:
		r.errWSUpgrade.Add(1)
	case ErrWSAuth:
		r.errWSAuth.Add(1)
	case ErrWSFrame:
		r.errWSFrame.Add(1)
	case ErrWSWrite:
		r.errWSWrite.Add(1)
	case ErrWSEviction:
		r.errWSEviction.Add(1)
	case ErrPubSub:
		r.errPubSub.Add(1)
	case ErrPresence:
		r.errPresence.Add(1)
	case ErrDB:
		r.errDB.Add(1)
	default:
		r.errOther.Add(1)
	}
}

func roundMs(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func percentileSorted(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// Snapshot returns a consistent point-in-time Snapshot of all recorded metrics.
func (r *Recorder) Snapshot(instanceID string) Snapshot {
	if r == nil {
		return Snapshot{InstanceID: instanceID}
	}

	r.latMu.Lock()
	count := r.latCount
	sumMs := r.latSumMs
	minMs := r.latMinMs
	maxMs := r.latMaxMs
	samples := slices.Clone(r.latRing)
	r.latMu.Unlock()

	var summary LatencySummary
	if count > 0 {
		slices.Sort(samples)
		summary = LatencySummary{
			Count: count,
			AvgMs: roundMs(sumMs / float64(count)),
			MinMs: roundMs(minMs),
			P50Ms: roundMs(percentileSorted(samples, 0.50)),
			P95Ms: roundMs(percentileSorted(samples, 0.95)),
			P99Ms: roundMs(percentileSorted(samples, 0.99)),
			MaxMs: roundMs(maxMs),
		}
	}

	byKind := map[string]uint64{
		ErrDB:         r.errDB.Load(),
		ErrHTTP5xx:    r.errHTTP5xx.Load(),
		ErrPresence:   r.errPresence.Load(),
		ErrPubSub:     r.errPubSub.Load(),
		ErrWSAuth:     r.errWSAuth.Load(),
		ErrWSEviction: r.errWSEviction.Load(),
		ErrWSFrame:    r.errWSFrame.Load(),
		ErrWSUpgrade:  r.errWSUpgrade.Load(),
		ErrWSWrite:    r.errWSWrite.Load(),
	}
	if other := r.errOther.Load(); other > 0 {
		byKind["other"] = other
	}

	var errTotal uint64
	for _, n := range byKind {
		errTotal += n
	}

	return Snapshot{
		InstanceID:             instanceID,
		UptimeSeconds:          roundMs(time.Since(r.startedAt).Seconds()),
		OpenConnections:        r.openConns.Load(),
		PeakOpenConnections:    r.peakOpenConns.Load(),
		ConnectionsOpenedTotal: r.connsOpenedTotal.Load(),
		MessagesPublishedTotal: r.msgsPublishedTotal.Load(),
		MessagesDeliveredTotal: r.msgsDeliveredTotal.Load(),
		DeliveryTime:           summary,
		ErrorsTotal:            errTotal,
		ErrorsByKind:           byKind,
		HTTPRequests: map[string]uint64{
			"2xx": r.http2xx.Load(),
			"4xx": r.http4xx.Load(),
			"5xx": r.http5xx.Load(),
		},
	}
}

// Prometheus formats all recorded gauges, counters, and delivery-time histogram buckets
// in Prometheus 0.0.4 text exposition format.
func (r *Recorder) Prometheus(instanceID string) string {
	snap := r.Snapshot(instanceID)
	r.latMu.Lock()
	sumMs := r.latSumMs
	count := r.latCount
	r.latMu.Unlock()

	var b strings.Builder
	b.Grow(2048)

	b.WriteString("# HELP chat_open_connections Current number of open authenticated WebSocket connections.\n")
	b.WriteString("# TYPE chat_open_connections gauge\n")
	fmt.Fprintf(&b, "chat_open_connections %d\n", snap.OpenConnections)

	b.WriteString("# HELP chat_peak_open_connections Peak concurrent authenticated WebSocket connections observed.\n")
	b.WriteString("# TYPE chat_peak_open_connections gauge\n")
	fmt.Fprintf(&b, "chat_peak_open_connections %d\n", snap.PeakOpenConnections)

	b.WriteString("# HELP chat_connections_opened_total Total authenticated WebSocket connections opened.\n")
	b.WriteString("# TYPE chat_connections_opened_total counter\n")
	fmt.Fprintf(&b, "chat_connections_opened_total %d\n", snap.ConnectionsOpenedTotal)

	b.WriteString("# HELP chat_messages_published_total Total committed messages published for real-time delivery.\n")
	b.WriteString("# TYPE chat_messages_published_total counter\n")
	fmt.Fprintf(&b, "chat_messages_published_total %d\n", snap.MessagesPublishedTotal)

	b.WriteString("# HELP chat_messages_delivered_total Total message frames delivered to connected WebSocket recipients.\n")
	b.WriteString("# TYPE chat_messages_delivered_total counter\n")
	fmt.Fprintf(&b, "chat_messages_delivered_total %d\n", snap.MessagesDeliveredTotal)

	b.WriteString("# HELP chat_message_delivery_duration_ms End-to-end server message delivery time in milliseconds.\n")
	b.WriteString("# TYPE chat_message_delivery_duration_ms histogram\n")
	var cumulative uint64
	for i, bound := range histogramBoundsMs {
		cumulative += r.buckets[i].Load()
		fmt.Fprintf(&b, "chat_message_delivery_duration_ms_bucket{le=\"%g\"} %d\n", bound, cumulative)
	}
	cumulative += r.buckets[len(histogramBoundsMs)].Load()
	fmt.Fprintf(&b, "chat_message_delivery_duration_ms_bucket{le=\"+Inf\"} %d\n", cumulative)
	fmt.Fprintf(&b, "chat_message_delivery_duration_ms_sum %.3f\n", sumMs)
	fmt.Fprintf(&b, "chat_message_delivery_duration_ms_count %d\n", count)

	b.WriteString("# HELP chat_errors_total Total server, transport, and protocol errors by category.\n")
	b.WriteString("# TYPE chat_errors_total counter\n")
	kinds := make([]string, 0, len(snap.ErrorsByKind))
	for k := range snap.ErrorsByKind {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	for _, k := range kinds {
		fmt.Fprintf(&b, "chat_errors_total{kind=%q} %d\n", k, snap.ErrorsByKind[k])
	}

	b.WriteString("# HELP chat_http_requests_total Total HTTP responses by status class.\n")
	b.WriteString("# TYPE chat_http_requests_total counter\n")
	for _, cls := range []string{"2xx", "4xx", "5xx"} {
		fmt.Fprintf(&b, "chat_http_requests_total{status_class=%q} %d\n", cls, snap.HTTPRequests[cls])
	}

	return b.String()
}
