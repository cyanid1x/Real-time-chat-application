package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/pubsub"
)

type targetedBroadcast struct {
	userIDs       []int64
	payload       []byte
	trackDelivery bool
	startedAtNano int64
}

type directMessage struct {
	client  *Client
	payload []byte
}

type presenceNotification struct {
	userID int64
	online bool
}

// PresenceChangeFunc is invoked asynchronously whenever a user transitions online or offline.
type PresenceChangeFunc func(userID int64, online bool)

// HubOptions configures buffer capacities, server identity, cross-server Pub/Sub,
// expiring-key online presence tracking, and operational metrics for a Hub.
type HubOptions struct {
	ClientSendBufferSize int
	InstanceID           string
	Broker               pubsub.Broker
	Presence             pubsub.PresenceTracker
	Metrics              *metrics.Recorder
	OnPresenceChange     PresenceChangeFunc
}

// Hub tracks active authenticated WebSocket connections per user on this server
// instance and coordinates cross-server fan-out through a pubsub.Broker.
type Hub struct {
	logger           *slog.Logger
	sendBufSize      int
	instanceID       string
	broker           pubsub.Broker
	presence         pubsub.PresenceTracker
	metrics          *metrics.Recorder
	onPresenceMu     sync.RWMutex
	onPresenceChange PresenceChangeFunc

	brokerCtx    context.Context
	cancelBroker context.CancelFunc

	register         chan *Client
	unregister       chan *Client
	broadcast        chan targetedBroadcast
	direct           chan directMessage
	presenceQueue    chan presenceNotification
	presenceStopCh   chan struct{}
	presenceStopOnce sync.Once

	stopCh chan struct{}
	doneCh chan struct{}

	lifecycleMu sync.Mutex
	closed      bool
	wg          sync.WaitGroup
	presenceWg  sync.WaitGroup

	activeConnsMu sync.Mutex
	activeConns   map[*websocket.Conn]struct{}
}

// NewHub creates and starts a Hub event loop with in-memory Pub/Sub, presence, and metrics defaults.
func NewHub(logger *slog.Logger) *Hub {
	return NewHubWithOptions(logger, HubOptions{})
}

// NewHubWithOptions creates and starts a Hub event loop with custom options.
func NewHubWithOptions(logger *slog.Logger, opts HubOptions) *Hub {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	bufSize := opts.ClientSendBufferSize
	if bufSize <= 0 {
		bufSize = DefaultSendBufferSize
	}

	broker := opts.Broker
	if broker == nil {
		broker = pubsub.NewMemoryBroker()
	}

	presence := opts.Presence
	if presence == nil {
		presence = pubsub.NewMemoryPresence(pubsub.DefaultPresenceTTL)
	}

	rec := opts.Metrics
	if rec == nil {
		rec = metrics.NewRecorder()
	}

	brokerCtx, cancelBroker := context.WithCancel(context.Background())

	h := &Hub{
		logger:           logger,
		sendBufSize:      bufSize,
		instanceID:       opts.InstanceID,
		broker:           broker,
		presence:         presence,
		metrics:          rec,
		onPresenceChange: opts.OnPresenceChange,
		brokerCtx:        brokerCtx,
		cancelBroker:     cancelBroker,
		register:         make(chan *Client),
		unregister:       make(chan *Client),
		broadcast:        make(chan targetedBroadcast, 512),
		direct:           make(chan directMessage, 512),
		presenceQueue:    make(chan presenceNotification, 256),
		presenceStopCh:   make(chan struct{}),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
		activeConns:      make(map[*websocket.Conn]struct{}),
	}

	h.presenceWg.Add(1)
	go h.runPresenceWorker()
	go h.run()

	var subErr error
	if tb, ok := h.broker.(pubsub.TimedBroker); ok {
		subErr = tb.SubscribeTimed(brokerCtx, h.deliverLocalTimed)
	} else {
		subErr = h.broker.Subscribe(brokerCtx, h.deliverLocal)
	}
	if subErr != nil {
		rec.IncError(metrics.ErrPubSub)
		logger.Error("failed subscribing hub to pubsub broker", "err", subErr)
	}

	return h
}

// Presence returns the PresenceTracker configured on this Hub.
func (h *Hub) Presence() pubsub.PresenceTracker {
	return h.presence
}

// Metrics returns the operational metrics Recorder tracked by this Hub.
func (h *Hub) Metrics() *metrics.Recorder {
	return h.metrics
}

// InstanceID returns the server instance identifier configured on this Hub.
func (h *Hub) InstanceID() string {
	return h.instanceID
}

// SetOnPresenceChange registers or updates the callback fired when a user comes online or goes offline.
func (h *Hub) SetOnPresenceChange(fn PresenceChangeFunc) {
	h.onPresenceMu.Lock()
	h.onPresenceChange = fn
	h.onPresenceMu.Unlock()
}

func (h *Hub) runPresenceWorker() {
	defer h.presenceWg.Done()
	for {
		select {
		case ev := <-h.presenceQueue:
			h.invokePresenceCallback(ev)
		case <-h.presenceStopCh:
			for {
				select {
				case ev := <-h.presenceQueue:
					h.invokePresenceCallback(ev)
				default:
					return
				}
			}
		}
	}
}

func (h *Hub) invokePresenceCallback(ev presenceNotification) {
	h.onPresenceMu.RLock()
	fn := h.onPresenceChange
	h.onPresenceMu.RUnlock()
	if fn != nil {
		fn(ev.userID, ev.online)
	}
}

func (h *Hub) notifyPresenceChange(userID int64, online bool) {
	select {
	case h.presenceQueue <- presenceNotification{userID: userID, online: online}:
	case <-h.presenceStopCh:
	}
}

func (h *Hub) presenceRenewInterval() time.Duration {
	ttl := pubsub.DefaultPresenceTTL
	if h.presence != nil && h.presence.TTL() > 0 {
		ttl = h.presence.TTL()
	}
	interval := ttl / 3
	if interval < minPresenceRenewPeriod {
		interval = minPresenceRenewPeriod
	}
	return interval
}

func (h *Hub) touchClientPresence(c *Client) {
	if h.presence == nil || c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), presenceOpTimeout)
	defer cancel()

	cameOnline, err := h.presence.Touch(ctx, c.userID, c.connID)
	if err != nil {
		h.metrics.IncError(metrics.ErrPresence)
		h.logger.Warn("failed touching presence lease", "user_id", c.userID, "err", err)
		return
	}
	if cameOnline {
		h.notifyPresenceChange(c.userID, true)
	}
}

func (h *Hub) untouchClientPresence(c *Client) {
	if h.presence == nil || c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), presenceOpTimeout)
	defer cancel()

	wentOffline, err := h.presence.Untouch(ctx, c.userID, c.connID)
	if err != nil {
		h.metrics.IncError(metrics.ErrPresence)
		h.logger.Warn("failed untouching presence lease", "user_id", c.userID, "err", err)
		return
	}
	if wentOffline {
		h.notifyPresenceChange(c.userID, false)
	}
}

func (h *Hub) deliverLocal(userIDs []int64, payload []byte) {
	h.deliverLocalTimed(userIDs, payload, 0)
}

func (h *Hub) deliverLocalTimed(userIDs []int64, payload []byte, startedAtNano int64) {
	if len(userIDs) == 0 || len(payload) == 0 {
		return
	}
	select {
	case h.broadcast <- targetedBroadcast{
		userIDs:       userIDs,
		payload:       payload,
		trackDelivery: startedAtNano > 0,
		startedAtNano: startedAtNano,
	}:
	case <-h.stopCh:
	}
}

func (h *Hub) run() {
	defer close(h.doneCh)

	clientsByUser := make(map[int64]map[*Client]struct{})

	removeClient := func(c *Client) {
		if set, ok := clientsByUser[c.userID]; ok {
			if _, existed := set[c]; existed {
				delete(set, c)
				h.metrics.ConnectionClosed()
			}
			if len(set) == 0 {
				delete(clientsByUser, c.userID)
			}
		}
		h.untrackConn(c.conn)
		c.closeSend()
	}

	evictSlowClient := func(c *Client) {
		h.metrics.IncError(metrics.ErrWSEviction)
		h.logger.Warn("evicting slow websocket client", "user_id", c.userID)
		removeClient(c)
		c.cancelRead()
		_ = c.conn.CloseNow()
	}

	for {
		select {
		case c := <-h.register:
			set := clientsByUser[c.userID]
			if set == nil {
				set = make(map[*Client]struct{})
				clientsByUser[c.userID] = set
			}
			if _, dup := set[c]; !dup {
				set[c] = struct{}{}
				h.metrics.ConnectionOpened()
			}

		case c := <-h.unregister:
			removeClient(c)

		case dm := <-h.direct:
			set := clientsByUser[dm.client.userID]
			if _, active := set[dm.client]; !active {
				continue
			}
			select {
			case dm.client.send <- outboundFrame{payload: dm.payload}:
			default:
				evictSlowClient(dm.client)
			}

		case msg := <-h.broadcast:
			frame := outboundFrame{
				payload:       msg.payload,
				trackDelivery: msg.trackDelivery,
				startedAtNano: msg.startedAtNano,
			}
			seen := make(map[int64]struct{}, len(msg.userIDs))
			for _, uid := range msg.userIDs {
				if _, dup := seen[uid]; dup {
					continue
				}
				seen[uid] = struct{}{}

				set := clientsByUser[uid]
				for c := range set {
					select {
					case c.send <- frame:
					default:
						evictSlowClient(c)
					}
				}
			}

		case <-h.stopCh:
			for _, set := range clientsByUser {
				for c := range set {
					h.metrics.ConnectionClosed()
					c.closeSend()
				}
			}
			clear(clientsByUser)
			return
		}
	}
}

func (h *Hub) trackConn(conn *websocket.Conn) {
	h.activeConnsMu.Lock()
	h.activeConns[conn] = struct{}{}
	h.activeConnsMu.Unlock()
}

func (h *Hub) untrackConn(conn *websocket.Conn) {
	h.activeConnsMu.Lock()
	delete(h.activeConns, conn)
	h.activeConnsMu.Unlock()
}

func (h *Hub) forceCloseRemainingConns() {
	h.activeConnsMu.Lock()
	conns := make([]*websocket.Conn, 0, len(h.activeConns))
	for conn := range h.activeConns {
		conns = append(conns, conn)
	}
	h.activeConns = make(map[*websocket.Conn]struct{})
	h.activeConnsMu.Unlock()

	for _, conn := range conns {
		_ = conn.CloseNow()
	}
}

func (h *Hub) unregisterClient(c *Client) {
	h.untrackConn(c.conn)
	select {
	case h.unregister <- c:
	case <-h.stopCh:
	case <-h.doneCh:
	}
}

// AttachAuthenticated registers an authenticated WebSocket connection with the Hub,
// records its expiring online presence lease, and launches reader and writer goroutines.
func (h *Hub) AttachAuthenticated(conn *websocket.Conn, userID int64, onMessage ...InboundHandler) error {
	var handler InboundHandler
	if len(onMessage) > 0 {
		handler = onMessage[0]
	}

	authAck, err := json.Marshal(AuthOKEvent{
		Type:       TypeAuthOK,
		UserID:     userID,
		InstanceID: h.instanceID,
	})
	if err != nil {
		_ = conn.Close(websocket.StatusInternalError, "internal error")
		return err
	}

	h.lifecycleMu.Lock()
	if h.closed {
		h.lifecycleMu.Unlock()
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return nil
	}
	h.wg.Add(2)
	h.lifecycleMu.Unlock()

	client := newClient(h, userID, conn, h.sendBufSize, authAck, handler)
	h.trackConn(conn)

	select {
	case h.register <- client:
	case <-h.stopCh:
		h.untrackConn(conn)
		client.cancelRead()
		h.wg.Done()
		h.wg.Done()
		_ = conn.Close(websocket.StatusGoingAway, "server shutting down")
		return nil
	}

	h.touchClientPresence(client)

	go client.writePump()
	go client.readPump()
	return nil
}

// SendJSON serializes event and delivers it to a single specific Client connection.
func (h *Hub) SendJSON(client *Client, event any) {
	if client == nil {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		h.logger.Error("failed to marshal direct client event", "err", err)
		return
	}

	select {
	case h.direct <- directMessage{client: client, payload: payload}:
	case <-h.stopCh:
	}
}

// BroadcastJSON serializes event once and publishes it through the Pub/Sub broker
// so every server instance delivers it to any locally connected sockets in userIDs.
func (h *Hub) BroadcastJSON(userIDs []int64, event any) {
	h.broadcastInternal(userIDs, event, 0)
}

// BroadcastTimedJSON broadcasts event while recording end-to-end recipient delivery
// time measured from startedAt through socket write completion.
func (h *Hub) BroadcastTimedJSON(userIDs []int64, event any, startedAt time.Time) {
	var nano int64
	if !startedAt.IsZero() {
		nano = startedAt.UnixNano()
	}
	h.metrics.IncMessagesPublished()
	h.broadcastInternal(userIDs, event, nano)
}

func (h *Hub) broadcastInternal(userIDs []int64, event any, startedAtNano int64) {
	if len(userIDs) == 0 {
		return
	}
	payload, err := json.Marshal(event)
	if err != nil {
		h.logger.Error("failed to marshal realtime event", "err", err)
		return
	}

	pubCtx, cancel := context.WithTimeout(context.Background(), presenceOpTimeout)
	if tb, ok := h.broker.(pubsub.TimedBroker); ok {
		err = tb.PublishTimed(pubCtx, userIDs, payload, startedAtNano)
	} else {
		err = h.broker.Publish(pubCtx, userIDs, payload)
	}
	cancel()
	if err != nil {
		if !errors.Is(err, pubsub.ErrBrokerClosed) {
			h.metrics.IncError(metrics.ErrPubSub)
			h.logger.Warn("pubsub publish failed; falling back to local hub delivery", "err", err)
		}
		h.deliverLocalTimed(userIDs, payload, startedAtNano)
	}
}

// Shutdown closes all open WebSocket connections (since http.Server.Shutdown
// leaves hijacked connections open), cleans up their presence leases, and closes
// the Pub/Sub broker subscription, bounded by ctx.
func (h *Hub) Shutdown(ctx context.Context) error {
	h.lifecycleMu.Lock()
	if !h.closed {
		h.closed = true
		close(h.stopCh)
	}
	h.lifecycleMu.Unlock()

	<-h.doneCh

	waitCh := make(chan struct{})
	go func() {
		h.wg.Wait()
		h.presenceStopOnce.Do(func() {
			close(h.presenceStopCh)
		})
		h.presenceWg.Wait()
		close(waitCh)
	}()

	var waitErr error
	select {
	case <-waitCh:
	case <-ctx.Done():
		h.forceCloseRemainingConns()
		<-waitCh
		waitErr = ctx.Err()
	}

	h.cancelBroker()
	if h.broker != nil {
		_ = h.broker.Close()
	}
	return waitErr
}
