// Package realtime implements the WebSocket hub, per-connection reader/writer
// goroutine pumps, first-message authentication, client_msg_id message sends,
// post-commit acknowledgments, delivered/read receipts, online presence updates,
// typing indicators, and cross-server pub/sub fan-out.
package realtime

import "realtime-chat/backend/internal/chat"

const (
	TypeAuth                = "auth"
	TypeAuthOK              = "auth_ok"
	TypeMessageSend         = "message.send"
	TypeMessageAck          = "message.ack"
	TypeMessageNew          = "message.new"
	TypeMessageDelivered    = "message.delivered"
	TypeMessageRead         = "message.read"
	TypeReceiptDeliveredAlt = "receipt.delivered"
	TypeReceiptReadAlt      = "receipt.read"
	TypeReceiptUpdated      = "receipt.updated"
	TypeTypingStart         = "typing.start"
	TypeTypingStop          = "typing.stop"
	TypeTyping              = "typing"
	TypeTypingUpdated       = "typing.updated"
	TypePresenceUpdated     = "presence.updated"
	TypeConversationUpdated = "conversation.updated"
	TypeConversationRemoved = "conversation.removed"
	TypeMessageError        = "message.error"
)

// ClientEnvelope represents an incoming JSON frame from a browser WebSocket client.
type ClientEnvelope struct {
	Type           string `json:"type"`
	Token          string `json:"token,omitempty"`
	ConversationID int64  `json:"conversation_id,omitempty"`
	ClientMsgID    string `json:"client_msg_id,omitempty"`
	Content        string `json:"content,omitempty"`
	Seq            int64  `json:"seq,omitempty"`
	IsTyping       *bool  `json:"is_typing,omitempty"`
}

// AuthOKEvent confirms successful WebSocket authentication to the client.
type AuthOKEvent struct {
	Type       string `json:"type"`
	UserID     int64  `json:"user_id"`
	InstanceID string `json:"instance_id,omitempty"`
}

// MessageAckEvent acknowledges a WebSocket message.send strictly after its
// PostgreSQL transaction commits (or returns the already-saved row on a duplicate client_msg_id).
type MessageAckEvent struct {
	Type        string       `json:"type"`
	ClientMsgID string       `json:"client_msg_id"`
	Duplicate   bool         `json:"duplicate"`
	Message     chat.Message `json:"message"`
}

// MessageErrorEvent reports a validation or authorization error for a client frame
// without tearing down an otherwise healthy WebSocket connection.
type MessageErrorEvent struct {
	Type        string `json:"type"`
	ClientMsgID string `json:"client_msg_id,omitempty"`
	Error       string `json:"error"`
}

// MessageNewEvent pushes a newly persisted message and its conversation metadata
// to all conversation members so both open threads and sidebar chat lists update live.
type MessageNewEvent struct {
	Type         string            `json:"type"`
	Conversation chat.Conversation `json:"conversation"`
	Participants []chat.User       `json:"participants"`
	Message      chat.Message      `json:"message"`
}

// ReceiptUpdatedEvent notifies conversation members when a participant's
// last_delivered_seq or last_read_seq watermark advances.
type ReceiptUpdatedEvent struct {
	Type             string `json:"type"`
	ConversationID   int64  `json:"conversation_id"`
	UserID           int64  `json:"user_id"`
	Username         string `json:"username"`
	LastDeliveredSeq int64  `json:"last_delivered_seq"`
	LastReadSeq      int64  `json:"last_read_seq"`
}

// TypingUpdatedEvent notifies conversation members when a participant starts or stops typing.
type TypingUpdatedEvent struct {
	Type           string `json:"type"`
	ConversationID int64  `json:"conversation_id"`
	UserID         int64  `json:"user_id"`
	Username       string `json:"username"`
	IsTyping       bool   `json:"is_typing"`
}

// PresenceUpdatedEvent notifies peers when a user transitions online or offline.
type PresenceUpdatedEvent struct {
	Type   string `json:"type"`
	UserID int64  `json:"user_id"`
	Online bool   `json:"online"`
}

// ConversationUpdatedEvent pushes group creation or membership changes live to members.
type ConversationUpdatedEvent struct {
	Type         string            `json:"type"`
	Conversation chat.Conversation `json:"conversation"`
}

// ConversationRemovedEvent notifies a user when they are removed from a group conversation.
type ConversationRemovedEvent struct {
	Type           string `json:"type"`
	ConversationID int64  `json:"conversation_id"`
	RemovedUserID  int64  `json:"removed_user_id"`
}
