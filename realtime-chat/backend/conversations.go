package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Conversation struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name,omitempty"`
	IsGroup     bool      `json:"is_group"`
	CreatedAt   time.Time `json:"created_at"`
	OtherUser   *User     `json:"other_user,omitempty"`
	LastMessage *Message  `json:"last_message,omitempty"`
}

type Message struct {
	ID             int64     `json:"id"`
	ConversationID int64     `json:"conversation_id"`
	SenderID       int64     `json:"sender_id"`
	SenderUsername string    `json:"sender_username"`
	Content        string    `json:"content"`
	CreatedAt      time.Time `json:"created_at"`
}

type createConversationRequest struct {
	TargetUserID int64 `json:"target_user_id"`
	UserID       int64 `json:"user_id"`
}

type createMessageRequest struct {
	Content string `json:"content"`
}

func loadConversationMessages(ctx context.Context, conversationID int64) ([]Message, error) {
	rows, err := DB.QueryContext(
		ctx,
		`SELECT m.id, m.conversation_id, m.sender_id, u.username, m.content, m.created_at
		 FROM messages m
		 JOIN users u ON u.id = m.sender_id
		 WHERE m.conversation_id = $1
		 ORDER BY m.created_at ASC, m.id ASC`,
		conversationID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	messages := make([]Message, 0)
	for rows.Next() {
		var msg Message
		if err := rows.Scan(
			&msg.ID,
			&msg.ConversationID,
			&msg.SenderID,
			&msg.SenderUsername,
			&msg.Content,
			&msg.CreatedAt,
		); err != nil {
			return nil, err
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return messages, nil
}

func conversationsHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	switch r.Method {
	case http.MethodGet:
		listConversationsHandler(w, r, userID)
	case http.MethodPost:
		openOrCreateConversationHandler(w, r, userID)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func listConversationsHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	rows, err := DB.QueryContext(
		r.Context(),
		`SELECT
			c.id,
			COALESCE(c.name, ''),
			c.is_group,
			c.created_at,
			u.id,
			u.username,
			COALESCE(u.avatar_url, ''),
			u.created_at,
			lm.id,
			lm.sender_id,
			lm.sender_username,
			lm.content,
			lm.created_at
		 FROM conversations c
		 JOIN conversation_members cm_self
		   ON cm_self.conversation_id = c.id AND cm_self.user_id = $1
		 JOIN conversation_members cm_other
		   ON cm_other.conversation_id = c.id AND cm_other.user_id <> $1
		 JOIN users u
		   ON u.id = cm_other.user_id
		 LEFT JOIN LATERAL (
			SELECT m.id, m.sender_id, su.username AS sender_username, m.content, m.created_at
			FROM messages m
			JOIN users su ON su.id = m.sender_id
			WHERE m.conversation_id = c.id
			ORDER BY m.created_at DESC, m.id DESC
			LIMIT 1
		 ) lm ON TRUE
		 WHERE c.is_group = FALSE
		 ORDER BY COALESCE(lm.created_at, c.created_at) DESC, c.id DESC`,
		userID,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load conversations")
		return
	}
	defer rows.Close()

	conversations := make([]Conversation, 0)
	for rows.Next() {
		var conv Conversation
		var other User
		var lmID, lmSenderID sql.NullInt64
		var lmSenderUsername, lmContent sql.NullString
		var lmCreatedAt sql.NullTime

		if err := rows.Scan(
			&conv.ID,
			&conv.Name,
			&conv.IsGroup,
			&conv.CreatedAt,
			&other.ID,
			&other.Username,
			&other.AvatarURL,
			&other.CreatedAt,
			&lmID,
			&lmSenderID,
			&lmSenderUsername,
			&lmContent,
			&lmCreatedAt,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to scan conversation")
			return
		}
		conv.OtherUser = &other
		if lmID.Valid {
			conv.LastMessage = &Message{
				ID:             lmID.Int64,
				ConversationID: conv.ID,
				SenderID:       lmSenderID.Int64,
				SenderUsername: lmSenderUsername.String,
				Content:        lmContent.String,
				CreatedAt:      lmCreatedAt.Time,
			}
		}
		conversations = append(conversations, conv)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed iterating conversations")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"conversations": conversations})
}

func openOrCreateConversationHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	var req createConversationRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}

	targetID := req.TargetUserID
	if targetID == 0 {
		targetID = req.UserID
	}
	if targetID <= 0 {
		writeError(w, http.StatusBadRequest, "target_user_id is required")
		return
	}
	if targetID == userID {
		writeError(w, http.StatusBadRequest, "cannot create a one-to-one conversation with yourself")
		return
	}

	var targetUser User
	err := DB.QueryRowContext(
		r.Context(),
		`SELECT id, username, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE id = $1`,
		targetID,
	).Scan(&targetUser.ID, &targetUser.Username, &targetUser.AvatarURL, &targetUser.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "target user not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to look up target user")
		return
	}

	tx, err := DB.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start database transaction")
		return
	}
	defer func() { _ = tx.Rollback() }()

	// Serialize find-or-create for this unordered user pair to prevent duplicate 1:1 threads.
	lowID, highID := userID, targetID
	if lowID > highID {
		lowID, highID = highID, lowID
	}
	lockKey := strconv.FormatInt(lowID, 10) + ":" + strconv.FormatInt(highID, 10)
	if _, err := tx.ExecContext(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to acquire conversation lock")
		return
	}

	var conv Conversation
	created := false
	err = tx.QueryRowContext(
		r.Context(),
		`SELECT c.id, COALESCE(c.name, ''), c.is_group, c.created_at
		 FROM conversations c
		 JOIN conversation_members cm1 ON cm1.conversation_id = c.id AND cm1.user_id = $1
		 JOIN conversation_members cm2 ON cm2.conversation_id = c.id AND cm2.user_id = $2
		 WHERE c.is_group = FALSE
		 ORDER BY c.id ASC
		 LIMIT 1`,
		userID, targetID,
	).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.CreatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		created = true
		if err := tx.QueryRowContext(
			r.Context(),
			`INSERT INTO conversations (is_group)
			 VALUES (FALSE)
			 RETURNING id, COALESCE(name, ''), is_group, created_at`,
		).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.CreatedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to create conversation")
			return
		}

		if _, err := tx.ExecContext(
			r.Context(),
			`INSERT INTO conversation_members (conversation_id, user_id) VALUES ($1, $2), ($1, $3)`,
			conv.ID, userID, targetID,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to add conversation members")
			return
		}
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "failed checking existing conversation")
		return
	}

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit conversation")
		return
	}

	conv.OtherUser = &targetUser
	messages, err := loadConversationMessages(r.Context(), conv.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load message history")
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{
		"created":      created,
		"conversation": conv,
		"messages":     messages,
	})
}

func checkConversationAccess(ctx context.Context, conversationID, userID int64) (int, string) {
	var exists bool
	if err := DB.QueryRowContext(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM conversations WHERE id = $1)`,
		conversationID,
	).Scan(&exists); err != nil {
		return http.StatusInternalServerError, "failed to verify conversation"
	}
	if !exists {
		return http.StatusNotFound, "conversation not found"
	}

	var isMember bool
	if err := DB.QueryRowContext(
		ctx,
		`SELECT EXISTS(
			SELECT 1 FROM conversation_members
			WHERE conversation_id = $1 AND user_id = $2
		)`,
		conversationID, userID,
	).Scan(&isMember); err != nil {
		return http.StatusInternalServerError, "failed to verify conversation membership"
	}
	if !isMember {
		return http.StatusForbidden, "you are not a member of this conversation"
	}
	return 0, ""
}

// conversationSubroutesHandler handles /conversations/{id}/messages (GET and POST).
func conversationSubroutesHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/conversations/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) != 2 || parts[1] != "messages" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	convID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || convID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid conversation ID")
		return
	}

	if errStatus, errMsg := checkConversationAccess(r.Context(), convID, userID); errStatus != 0 {
		writeError(w, errStatus, errMsg)
		return
	}

	switch r.Method {
	case http.MethodGet:
		messages, err := loadConversationMessages(r.Context(), convID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load messages")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})

	case http.MethodPost:
		var req createMessageRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
		content := strings.TrimSpace(req.Content)
		if content == "" {
			writeError(w, http.StatusBadRequest, "message content cannot be empty")
			return
		}
		if len(content) > 4000 {
			writeError(w, http.StatusBadRequest, "message content must be 4000 characters or fewer")
			return
		}

		var msg Message
		err := DB.QueryRowContext(
			r.Context(),
			`INSERT INTO messages (conversation_id, sender_id, content)
			 VALUES ($1, $2, $3)
			 RETURNING id, conversation_id, sender_id,
			           (SELECT username FROM users WHERE id = $2),
			           content, created_at`,
			convID, userID, content,
		).Scan(
			&msg.ID,
			&msg.ConversationID,
			&msg.SenderID,
			&msg.SenderUsername,
			&msg.Content,
			&msg.CreatedAt,
		)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save message")
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
