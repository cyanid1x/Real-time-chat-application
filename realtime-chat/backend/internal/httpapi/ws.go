package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"

	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/realtime"
)

const (
	wsAuthTimeout      = 5 * time.Second
	wsAuthMaxReadBytes = 8 * 1024
	wsSendOpTimeout    = 5 * time.Second
)

// buildWSOriginPatterns derives coder/websocket OriginPatterns from the configured
// frontend origin (e.g. "localhost:5173" during local development, or exact "https://host" in prod).
func buildWSOriginPatterns(allowedOrigin string) []string {
	trimmed := strings.TrimSpace(allowedOrigin)
	if trimmed == "" {
		return nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return []string{trimmed}
	}
	host := parsed.Hostname()
	if host == "localhost" || host == "127.0.0.1" {
		return []string{parsed.Host}
	}
	return []string{trimmed}
}

func (a *api) wsHandler(w http.ResponseWriter, r *http.Request) {
	if a.hub == nil {
		writeError(w, http.StatusServiceUnavailable, "realtime hub unavailable")
		return
	}

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: a.wsOriginPatterns,
	})
	if err != nil {
		a.metrics.IncError(metrics.ErrWSUpgrade)
		a.logger.WarnContext(r.Context(), "websocket upgrade rejected", "err", err)
		return
	}

	authCtx, cancel := context.WithTimeout(r.Context(), wsAuthTimeout)
	defer cancel()

	conn.SetReadLimit(wsAuthMaxReadBytes)
	msgType, raw, err := conn.Read(authCtx)
	if err != nil {
		a.metrics.IncError(metrics.ErrWSAuth)
		_ = conn.Close(websocket.StatusPolicyViolation, "expected initial auth message")
		return
	}
	if msgType != websocket.MessageText {
		a.metrics.IncError(metrics.ErrWSAuth)
		_ = conn.Close(websocket.StatusPolicyViolation, "auth message must be JSON text")
		return
	}

	var env realtime.ClientEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != realtime.TypeAuth || strings.TrimSpace(env.Token) == "" {
		a.metrics.IncError(metrics.ErrWSAuth)
		_ = conn.Close(websocket.StatusPolicyViolation, "first message must be auth with token")
		return
	}

	claims, err := a.tokens.Verify(strings.TrimSpace(env.Token))
	if err != nil {
		a.metrics.IncError(metrics.ErrWSAuth)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid or expired token")
		return
	}

	if err := a.hub.AttachAuthenticated(conn, claims.UserID, a.handleWSFrame); err != nil {
		a.logger.ErrorContext(r.Context(), "failed attaching websocket client to hub",
			"user_id", claims.UserID,
			"err", err,
		)
	}
}

func (a *api) handleWSFrame(_ context.Context, client *realtime.Client, env realtime.ClientEnvelope) {
	switch env.Type {
	case realtime.TypeMessageSend:
		sendStartedAt := time.Now()
		opCtx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
		defer cancel()

		res, err := a.chat.SendMessage(
			opCtx,
			env.ConversationID,
			client.UserID(),
			env.ClientMsgID,
			env.Content,
			true,
		)
		if err != nil {
			a.sendWSDomainError(client, env.ClientMsgID, err)
			return
		}

		a.hub.SendJSON(client, realtime.MessageAckEvent{
			Type:        realtime.TypeMessageAck,
			ClientMsgID: res.Message.ClientMsgID,
			Duplicate:   res.Duplicate,
			Message:     res.Message,
		})

		if !res.Duplicate {
			a.broadcastNewMessage(res, sendStartedAt)
		}

	case realtime.TypeMessageDelivered, realtime.TypeReceiptDeliveredAlt:
		opCtx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
		defer cancel()

		res, err := a.chat.MarkReceipt(opCtx, env.ConversationID, client.UserID(), env.Seq, 0)
		if err != nil {
			a.sendWSDomainError(client, "", err)
			return
		}
		if res.Changed {
			a.broadcastReceiptUpdated(res)
		}

	case realtime.TypeMessageRead, realtime.TypeReceiptReadAlt:
		opCtx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
		defer cancel()

		res, err := a.chat.MarkReceipt(opCtx, env.ConversationID, client.UserID(), env.Seq, env.Seq)
		if err != nil {
			a.sendWSDomainError(client, "", err)
			return
		}
		if res.Changed {
			a.broadcastReceiptUpdated(res)
		}

	case realtime.TypeTypingStart, realtime.TypeTypingStop, realtime.TypeTyping:
		isTyping := env.Type == realtime.TypeTypingStart
		if env.Type == realtime.TypeTyping && env.IsTyping != nil {
			isTyping = *env.IsTyping
		}

		opCtx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
		defer cancel()

		actor, recipientIDs, err := a.chat.TypingTargets(opCtx, env.ConversationID, client.UserID())
		if err != nil {
			a.sendWSDomainError(client, "", err)
			return
		}
		if len(recipientIDs) > 0 {
			a.hub.BroadcastJSON(recipientIDs, realtime.TypingUpdatedEvent{
				Type:           realtime.TypeTypingUpdated,
				ConversationID: env.ConversationID,
				UserID:         actor.ID,
				Username:       actor.Username,
				IsTyping:       isTyping,
			})
		}

	default:
		a.metrics.IncError(metrics.ErrWSFrame)
		a.hub.SendJSON(client, realtime.MessageErrorEvent{
			Type:        realtime.TypeMessageError,
			ClientMsgID: env.ClientMsgID,
			Error:       "unsupported message type",
		})
	}
}

func (a *api) sendWSDomainError(client *realtime.Client, clientMsgID string, err error) {
	a.metrics.IncError(metrics.ErrWSFrame)
	var userMsg string
	switch {
	case errors.Is(err, chat.ErrInvalidInput):
		userMsg = strings.TrimPrefix(err.Error(), chat.ErrInvalidInput.Error()+": ")
	case errors.Is(err, chat.ErrForbidden):
		userMsg = strings.TrimPrefix(err.Error(), chat.ErrForbidden.Error()+": ")
	case errors.Is(err, chat.ErrNotFound):
		userMsg = strings.TrimPrefix(err.Error(), chat.ErrNotFound.Error()+": ")
	default:
		a.logger.Error("websocket frame handler error",
			"user_id", client.UserID(),
			"client_msg_id", clientMsgID,
			"err", err,
		)
		userMsg = "internal server error"
	}

	a.hub.SendJSON(client, realtime.MessageErrorEvent{
		Type:        realtime.TypeMessageError,
		ClientMsgID: clientMsgID,
		Error:       userMsg,
	})
}

func (a *api) broadcastNewMessage(res chat.SendMessageResult, startedAt time.Time) {
	if a.hub == nil {
		return
	}
	memberIDs := make([]int64, 0, len(res.Participants))
	for _, m := range res.Participants {
		memberIDs = append(memberIDs, m.ID)
	}

	enrichCtx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
	if onlineMap := a.onlineStatusMap(enrichCtx, memberIDs); onlineMap != nil {
		if res.Conversation.OtherUser != nil {
			res.Conversation.OtherUser.Online = onlineMap[res.Conversation.OtherUser.ID]
		}
		for i := range res.Conversation.Members {
			uid := res.Conversation.Members[i].UserID
			res.Conversation.Members[i].Online = onlineMap[uid]
		}
		for i := range res.Participants {
			res.Participants[i].Online = onlineMap[res.Participants[i].ID]
		}
	}
	cancel()

	a.hub.BroadcastTimedJSON(memberIDs, realtime.MessageNewEvent{
		Type:         realtime.TypeMessageNew,
		Conversation: res.Conversation,
		Participants: res.Participants,
		Message:      res.Message,
	}, startedAt)
}

func (a *api) handlePresenceChange(userID int64, online bool) {
	if a.hub == nil || a.chat == nil || userID <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wsSendOpTimeout)
	defer cancel()

	peers, err := a.chat.ListPeerUserIDs(ctx, userID)
	if err != nil {
		a.logger.Warn("failed listing peer user IDs for presence update", "user_id", userID, "err", err)
		return
	}
	if len(peers) == 0 {
		return
	}

	// Re-check authoritative presence state after the DB query so a fast cross-server
	// reconnect (e.g. F5 refresh from server-1 to server-2) never emits a stale offline event.
	if tracker := a.hub.Presence(); tracker != nil {
		if currentOnline, checkErr := tracker.IsOnline(ctx, userID); checkErr == nil {
			online = currentOnline
		}
	}

	a.hub.BroadcastJSON(peers, realtime.PresenceUpdatedEvent{
		Type:   realtime.TypePresenceUpdated,
		UserID: userID,
		Online: online,
	})
}

func (a *api) broadcastReceiptUpdated(res chat.ReceiptUpdateResult) {
	if a.hub == nil || len(res.MemberIDs) == 0 {
		return
	}
	a.hub.BroadcastJSON(res.MemberIDs, realtime.ReceiptUpdatedEvent{
		Type:             realtime.TypeReceiptUpdated,
		ConversationID:   res.ConversationID,
		UserID:           res.UserID,
		Username:         res.Username,
		LastDeliveredSeq: res.LastDeliveredSeq,
		LastReadSeq:      res.LastReadSeq,
	})
}

func (a *api) broadcastConversationUpdated(conv chat.Conversation) {
	if a.hub == nil || len(conv.Members) == 0 {
		return
	}
	memberIDs := make([]int64, 0, len(conv.Members))
	for _, m := range conv.Members {
		memberIDs = append(memberIDs, m.UserID)
	}
	a.hub.BroadcastJSON(memberIDs, realtime.ConversationUpdatedEvent{
		Type:         realtime.TypeConversationUpdated,
		Conversation: conv,
	})
}
