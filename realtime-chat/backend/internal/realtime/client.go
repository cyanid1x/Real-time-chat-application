package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/metrics"
)

const (
	DefaultSendBufferSize  = 64
	maxClientReadBytes     = 64 * 1024
	writeTimeout           = 10 * time.Second
	pingInterval           = 25 * time.Second
	presenceOpTimeout      = 3 * time.Second
	minPresenceRenewPeriod = 50 * time.Millisecond
	closeHandshakeGraceTTL = 250 * time.Millisecond
)

var globalConnSeq atomic.Uint64

type outboundFrame struct {
	payload       []byte
	trackDelivery bool
	startedAtNano int64
}

// InboundHandler processes authenticated client frames received by readPump.
type InboundHandler func(ctx context.Context, client *Client, env ClientEnvelope)

// Client represents a single authenticated WebSocket connection managed by a Hub.
// Each Client runs exactly two goroutines: readPump and writePump.
type Client struct {
	hub           *Hub
	userID        int64
	connID        string
	conn          *websocket.Conn
	send          chan outboundFrame
	closeSendOnce sync.Once
	untouchOnce   sync.Once
	onMessage     InboundHandler

	readCtx    context.Context
	cancelRead context.CancelFunc
}

func newClient(hub *Hub, userID int64, conn *websocket.Conn, sendBufSize int, initialMsg []byte, onMessage InboundHandler) *Client {
	if sendBufSize <= 0 {
		sendBufSize = DefaultSendBufferSize
	}
	inst := "node"
	if hub != nil && hub.instanceID != "" {
		inst = hub.instanceID
	}
	connID := fmt.Sprintf("%s-%d-%d", inst, time.Now().UnixNano(), globalConnSeq.Add(1))

	readCtx, cancelRead := context.WithCancel(context.Background())
	c := &Client{
		hub:        hub,
		userID:     userID,
		connID:     connID,
		conn:       conn,
		send:       make(chan outboundFrame, sendBufSize),
		onMessage:  onMessage,
		readCtx:    readCtx,
		cancelRead: cancelRead,
	}
	if len(initialMsg) > 0 {
		c.send <- outboundFrame{payload: initialMsg}
	}
	return c
}

// UserID returns the authenticated user ID associated with this connection.
func (c *Client) UserID() int64 {
	return c.userID
}

// ConnID returns the unique lease identifier for this WebSocket connection.
func (c *Client) ConnID() string {
	return c.connID
}

func (c *Client) closeSend() {
	c.closeSendOnce.Do(func() {
		close(c.send)
	})
}

func (c *Client) releasePresence() {
	c.untouchOnce.Do(func() {
		if c.hub != nil {
			c.hub.untouchClientPresence(c)
		}
	})
}

// readPump is the dedicated reader goroutine for a connection.
// Keeping an active Read loop is required by coder/websocket so Ping, Pong,
// and Close frames are processed promptly alongside inbound application frames.
func (c *Client) readPump() {
	defer func() {
		c.cancelRead()
		c.hub.unregisterClient(c)
		c.releasePresence()
		_ = c.conn.CloseNow()
		c.hub.wg.Done()
	}()

	c.conn.SetReadLimit(maxClientReadBytes)
	for {
		msgType, raw, err := c.conn.Read(c.readCtx)
		if err != nil {
			return
		}
		if c.onMessage == nil {
			continue
		}
		if msgType != websocket.MessageText {
			c.hub.metrics.IncError(metrics.ErrWSFrame)
			c.hub.SendJSON(c, MessageErrorEvent{
				Type:  TypeMessageError,
				Error: "expected JSON text frame",
			})
			continue
		}
		var env ClientEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			c.hub.metrics.IncError(metrics.ErrWSFrame)
			c.hub.SendJSON(c, MessageErrorEvent{
				Type:  TypeMessageError,
				Error: "invalid JSON frame",
			})
			continue
		}
		c.onMessage(c.readCtx, c, env)
	}
}

// writePump is the dedicated writer goroutine for a connection.
// All outbound data frames, periodic keepalive pings, delivery latency measurements,
// and expiring Redis presence lease renewals are coordinated here.
func (c *Client) writePump() {
	pingTicker := time.NewTicker(pingInterval)
	renewInterval := c.hub.presenceRenewInterval()
	presenceTicker := time.NewTicker(renewInterval)
	defer func() {
		pingTicker.Stop()
		presenceTicker.Stop()
		c.cancelRead()
		c.releasePresence()
		_ = c.conn.CloseNow()
		c.hub.wg.Done()
	}()

	for {
		select {
		case frame, ok := <-c.send:
			if !ok {
				forceTimer := time.AfterFunc(closeHandshakeGraceTTL, c.cancelRead)
				_ = c.conn.Close(websocket.StatusGoingAway, "connection closed")
				forceTimer.Stop()
				return
			}
			writeCtx, cancel := context.WithTimeout(context.Background(), writeTimeout)
			err := c.conn.Write(writeCtx, websocket.MessageText, frame.payload)
			cancel()
			if err != nil {
				c.hub.metrics.IncError(metrics.ErrWSWrite)
				return
			}
			if frame.trackDelivery && frame.startedAtNano > 0 && c.hub.metrics != nil {
				elapsed := time.Duration(max(time.Now().UnixNano()-frame.startedAtNano, 0))
				c.hub.metrics.RecordDelivery(elapsed)
			}

		case <-pingTicker.C:
			pingCtx, cancel := context.WithTimeout(context.Background(), writeTimeout)
			err := c.conn.Ping(pingCtx)
			cancel()
			if err != nil {
				c.hub.metrics.IncError(metrics.ErrWSWrite)
				return
			}

		case <-presenceTicker.C:
			c.hub.touchClientPresence(c)
		}
	}
}
