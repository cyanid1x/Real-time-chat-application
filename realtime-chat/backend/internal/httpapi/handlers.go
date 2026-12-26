package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/realtime"
)

const maxJSONBodyBytes = 1 << 20 // 1 MB

// Pinger verifies live database connectivity for the /health endpoint.
type Pinger interface {
	PingContext(ctx context.Context) error
}

type api struct {
	logger           *slog.Logger
	db               Pinger
	chat             *chat.Service
	tokens           *auth.TokenManager
	hub              *realtime.Hub
	metrics          *metrics.Recorder
	instanceID       string
	staticDir        string
	wsOriginPatterns []string
}

func (a *api) onlineStatusMap(ctx context.Context, userIDs []int64) map[int64]bool {
	if a.hub == nil || a.hub.Presence() == nil || len(userIDs) == 0 {
		return nil
	}
	m, err := a.hub.Presence().OnlineMap(ctx, userIDs)
	if err != nil {
		a.logger.WarnContext(ctx, "failed querying online status map", "err", err)
		return nil
	}
	return m
}

func (a *api) enrichUsersPresence(ctx context.Context, users []chat.User) {
	if len(users) == 0 {
		return
	}
	ids := make([]int64, 0, len(users))
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	onlineMap := a.onlineStatusMap(ctx, ids)
	if onlineMap == nil {
		return
	}
	for i := range users {
		users[i].Online = onlineMap[users[i].ID]
	}
}

func (a *api) enrichConversationsPresence(ctx context.Context, convs []chat.Conversation) {
	if len(convs) == 0 {
		return
	}
	var ids []int64
	for i := range convs {
		if convs[i].OtherUser != nil {
			ids = append(ids, convs[i].OtherUser.ID)
		}
		for _, m := range convs[i].Members {
			ids = append(ids, m.UserID)
		}
	}
	onlineMap := a.onlineStatusMap(ctx, ids)
	if onlineMap == nil {
		return
	}
	for i := range convs {
		if convs[i].OtherUser != nil {
			convs[i].OtherUser.Online = onlineMap[convs[i].OtherUser.ID]
		}
		for j := range convs[i].Members {
			uid := convs[i].Members[j].UserID
			convs[i].Members[j].Online = onlineMap[uid]
		}
	}
}

func (a *api) enrichSingleConversationPresence(ctx context.Context, conv *chat.Conversation) {
	if conv == nil {
		return
	}
	slice := []chat.Conversation{*conv}
	a.enrichConversationsPresence(ctx, slice)
	*conv = slice[0]
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) (int, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return http.StatusRequestEntityTooLarge, errors.New("request body exceeds 1 MB limit")
		}
		return http.StatusBadRequest, errors.New("invalid JSON request body")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return http.StatusBadRequest, errors.New("request body must contain a single JSON object")
	}
	return 0, nil
}

func (a *api) writeDomainError(w http.ResponseWriter, r *http.Request, op string, err error) {
	switch {
	case errors.Is(err, chat.ErrInvalidInput):
		msg := strings.TrimPrefix(err.Error(), chat.ErrInvalidInput.Error()+": ")
		writeError(w, http.StatusBadRequest, msg)
	case errors.Is(err, chat.ErrUsernameTaken):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, chat.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, chat.ErrForbidden):
		msg := strings.TrimPrefix(err.Error(), chat.ErrForbidden.Error()+": ")
		writeError(w, http.StatusForbidden, msg)
	case errors.Is(err, chat.ErrNotFound):
		msg := strings.TrimPrefix(err.Error(), chat.ErrNotFound.Error()+": ")
		writeError(w, http.StatusNotFound, msg)
	default:
		a.logger.ErrorContext(r.Context(), "internal error handling request",
			"op", op,
			"method", r.Method,
			"path", r.URL.Path,
			"err", err,
		)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}

func (a *api) homeOrSPAHandler(w http.ResponseWriter, r *http.Request) {
	if a.staticDir != "" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		cleanRel := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
		if cleanRel != "." && !strings.HasPrefix(cleanRel, "..") {
			candidate := filepath.Join(a.staticDir, cleanRel)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				http.ServeFile(w, r, candidate)
				return
			}
		}
		indexFile := filepath.Join(a.staticDir, "index.html")
		if info, err := os.Stat(indexFile); err == nil && !info.IsDir() {
			http.ServeFile(w, r, indexFile)
			return
		}
	}

	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	_, _ = fmt.Fprintln(w, "Welcome to the Real-Time Chat server!")
}

func (a *api) metricsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.URL.Query().Get("format") == "json" || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, a.metrics.Snapshot(a.instanceID))
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, a.metrics.Prometheus(a.instanceID))
}

func (a *api) healthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := a.db.PingContext(r.Context()); err != nil {
		a.metrics.IncError(metrics.ErrDB)
		a.logger.ErrorContext(r.Context(), "database health check failed", "err", err)
		resp := map[string]string{
			"status":   "error",
			"database": "disconnected",
		}
		if a.instanceID != "" {
			resp["instance"] = a.instanceID
		}
		writeJSON(w, http.StatusServiceUnavailable, resp)
		return
	}
	resp := map[string]string{
		"status":   "ok",
		"database": "connected",
	}
	if a.instanceID != "" {
		resp["instance"] = a.instanceID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *api) registerHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Username  string `json:"username"`
		Password  string `json:"password"`
		AvatarURL string `json:"avatar_url,omitempty"`
	}
	if status, err := decodeJSON(w, r, &req); err != nil {
		writeError(w, status, err.Error())
		return
	}

	user, err := a.chat.Register(r.Context(), req.Username, req.Password, req.AvatarURL)
	if err != nil {
		a.writeDomainError(w, r, "register", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"message": "user registered successfully",
		"user":    user,
	})
}

func (a *api) loginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if status, err := decodeJSON(w, r, &req); err != nil {
		writeError(w, status, err.Error())
		return
	}

	user, err := a.chat.Authenticate(r.Context(), req.Username, req.Password)
	if err != nil {
		a.writeDomainError(w, r, "login", err)
		return
	}

	token, err := a.tokens.Issue(user.ID, user.Username)
	if err != nil {
		a.logger.ErrorContext(r.Context(), "failed to issue auth token", "user_id", user.ID, "err", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"message": "login successful",
		"token":   token,
		"user":    user,
	})
}

func (a *api) profileHandler(w http.ResponseWriter, r *http.Request) {
	userID, _ := userIDFromContext(r.Context())

	switch r.Method {
	case http.MethodGet:
		user, err := a.chat.GetProfile(r.Context(), userID)
		if err != nil {
			a.writeDomainError(w, r, "get_profile", err)
			return
		}
		slice := []chat.User{user}
		a.enrichUsersPresence(r.Context(), slice)
		writeJSON(w, http.StatusOK, map[string]any{"user": slice[0]})

	case http.MethodPut:
		var req struct {
			AvatarURL string `json:"avatar_url"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}
		user, err := a.chat.UpdateAvatar(r.Context(), userID, req.AvatarURL)
		if err != nil {
			a.writeDomainError(w, r, "update_profile", err)
			return
		}
		slice := []chat.User{user}
		a.enrichUsersPresence(r.Context(), slice)
		writeJSON(w, http.StatusOK, map[string]any{
			"message": "profile updated",
			"user":    slice[0],
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *api) searchUsersHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	userID, _ := userIDFromContext(r.Context())
	users, err := a.chat.SearchUsers(r.Context(), userID, r.URL.Query().Get("search"))
	if err != nil {
		a.writeDomainError(w, r, "search_users", err)
		return
	}
	a.enrichUsersPresence(r.Context(), users)
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (a *api) presenceHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	raw := strings.TrimSpace(r.URL.Query().Get("user_ids"))
	if raw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"online": map[string]bool{}})
		return
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 100 {
		writeError(w, http.StatusBadRequest, "at most 100 user_ids may be queried at once")
		return
	}
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		id, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "user_ids must be comma-separated positive integers")
			return
		}
		ids = append(ids, id)
	}
	statusMap := a.onlineStatusMap(r.Context(), ids)
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[strconv.FormatInt(id, 10)] = statusMap[id]
	}
	writeJSON(w, http.StatusOK, map[string]any{"online": out})
}

func (a *api) conversationsHandler(w http.ResponseWriter, r *http.Request) {
	userID, _ := userIDFromContext(r.Context())

	switch r.Method {
	case http.MethodGet:
		conversations, err := a.chat.ListConversations(r.Context(), userID)
		if err != nil {
			a.writeDomainError(w, r, "list_conversations", err)
			return
		}
		a.enrichConversationsPresence(r.Context(), conversations)
		writeJSON(w, http.StatusOK, map[string]any{"conversations": conversations})

	case http.MethodPost:
		var req struct {
			TargetUserID int64   `json:"target_user_id"`
			UserID       int64   `json:"user_id"`
			IsGroup      bool    `json:"is_group"`
			Name         string  `json:"name"`
			MemberIDs    []int64 `json:"member_ids"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}

		// Group creation path
		if req.IsGroup || strings.TrimSpace(req.Name) != "" || len(req.MemberIDs) > 0 {
			conv, err := a.chat.CreateGroupConversation(r.Context(), userID, req.Name, req.MemberIDs)
			if err != nil {
				a.writeDomainError(w, r, "create_group_conversation", err)
				return
			}
			a.enrichSingleConversationPresence(r.Context(), &conv)
			a.broadcastConversationUpdated(conv)
			writeJSON(w, http.StatusCreated, map[string]any{
				"created":      true,
				"conversation": conv,
				"messages":     []chat.Message{},
				"has_more":     false,
			})
			return
		}

		// Direct 1-to-1 path
		targetID := req.TargetUserID
		if targetID == 0 {
			targetID = req.UserID
		}
		conv, page, created, err := a.chat.OpenOrCreateDirectConversation(r.Context(), userID, targetID)
		if err != nil {
			a.writeDomainError(w, r, "open_or_create_conversation", err)
			return
		}
		a.enrichSingleConversationPresence(r.Context(), &conv)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, map[string]any{
			"created":      created,
			"conversation": conv,
			"messages":     page.Messages,
			"has_more":     page.HasMore,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *api) conversationSubroutesHandler(w http.ResponseWriter, r *http.Request) {
	userID, _ := userIDFromContext(r.Context())

	trimmed := strings.Trim(strings.TrimPrefix(r.URL.Path, "/conversations/"), "/")
	if trimmed == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	parts := strings.Split(trimmed, "/")

	convID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || convID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid conversation ID")
		return
	}

	// GET /conversations/{id}
	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		conv, page, openErr := a.chat.OpenConversation(r.Context(), convID, userID)
		if openErr != nil {
			a.writeDomainError(w, r, "open_conversation", openErr)
			return
		}
		a.enrichSingleConversationPresence(r.Context(), &conv)
		writeJSON(w, http.StatusOK, map[string]any{
			"conversation": conv,
			"messages":     page.Messages,
			"has_more":     page.HasMore,
		})
		return
	}

	switch parts[1] {
	case "messages":
		if len(parts) != 2 {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		a.handleConversationMessages(w, r, convID, userID)

	case "members":
		a.handleConversationMembers(w, r, convID, userID, parts[2:])

	case "receipts":
		if len(parts) != 2 {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		a.handleConversationReceipts(w, r, convID, userID)

	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (a *api) handleConversationMessages(w http.ResponseWriter, r *http.Request, convID, userID int64) {
	switch r.Method {
	case http.MethodGet:
		query := r.URL.Query()
		var opts chat.MessagePageOptions

		if rawBefore := strings.TrimSpace(query.Get("before")); rawBefore != "" {
			parsedBefore, parseErr := strconv.ParseInt(rawBefore, 10, 64)
			if parseErr != nil || parsedBefore <= 0 {
				writeError(w, http.StatusBadRequest, "before must be a positive integer")
				return
			}
			opts.BeforeSeq = &parsedBefore
		}

		rawAfter := strings.TrimSpace(query.Get("after"))
		if rawAfter == "" {
			rawAfter = strings.TrimSpace(query.Get("after_seq"))
		}
		if rawAfter != "" {
			parsedAfter, parseErr := strconv.ParseInt(rawAfter, 10, 64)
			if parseErr != nil || parsedAfter < 0 {
				writeError(w, http.StatusBadRequest, "after must be a non-negative integer")
				return
			}
			opts.AfterSeq = &parsedAfter
		}

		if rawLimit := strings.TrimSpace(query.Get("limit")); rawLimit != "" {
			parsedLimit, parseErr := strconv.Atoi(rawLimit)
			if parseErr != nil || parsedLimit < 1 || parsedLimit > chat.MaxMessagePageLimit {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", chat.MaxMessagePageLimit))
				return
			}
			opts.Limit = parsedLimit
		}

		page, err := a.chat.ListMessages(r.Context(), convID, userID, opts)
		if err != nil {
			a.writeDomainError(w, r, "list_messages", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"messages": page.Messages,
			"has_more": page.HasMore,
		})

	case http.MethodPost:
		sendStartedAt := time.Now()
		var req struct {
			ClientMsgID string `json:"client_msg_id,omitempty"`
			Content     string `json:"content"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}
		res, err := a.chat.SendMessage(r.Context(), convID, userID, req.ClientMsgID, req.Content, false)
		if err != nil {
			a.writeDomainError(w, r, "send_message", err)
			return
		}

		if !res.Duplicate {
			a.broadcastNewMessage(res, sendStartedAt)
		}

		status := http.StatusCreated
		if res.Duplicate {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{
			"duplicate": res.Duplicate,
			"message":   res.Message,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *api) handleConversationMembers(w http.ResponseWriter, r *http.Request, convID, actorUserID int64, rest []string) {
	// POST /conversations/{id}/members
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req struct {
			UserID   int64  `json:"user_id"`
			Username string `json:"username"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}
		conv, err := a.chat.AddGroupMember(r.Context(), convID, actorUserID, req.UserID, req.Username)
		if err != nil {
			a.writeDomainError(w, r, "add_group_member", err)
			return
		}
		a.enrichSingleConversationPresence(r.Context(), &conv)
		a.broadcastConversationUpdated(conv)
		writeJSON(w, http.StatusOK, map[string]any{"conversation": conv})
		return
	}

	// DELETE /conversations/{id}/members/{user_id}
	if len(rest) == 1 {
		if r.Method != http.MethodDelete {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		targetUserID, err := strconv.ParseInt(rest[0], 10, 64)
		if err != nil || targetUserID <= 0 {
			writeError(w, http.StatusBadRequest, "invalid member user ID")
			return
		}
		conv, err := a.chat.RemoveGroupMember(r.Context(), convID, actorUserID, targetUserID)
		if err != nil {
			a.writeDomainError(w, r, "remove_group_member", err)
			return
		}
		a.enrichSingleConversationPresence(r.Context(), &conv)
		if a.hub != nil {
			a.hub.BroadcastJSON([]int64{targetUserID}, realtime.ConversationRemovedEvent{
				Type:           realtime.TypeConversationRemoved,
				ConversationID: convID,
				RemovedUserID:  targetUserID,
			})
		}
		a.broadcastConversationUpdated(conv)
		writeJSON(w, http.StatusOK, map[string]any{"conversation": conv})
		return
	}

	writeError(w, http.StatusNotFound, "not found")
}

func (a *api) handleConversationReceipts(w http.ResponseWriter, r *http.Request, convID, userID int64) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		DeliveredSeq int64 `json:"delivered_seq"`
		ReadSeq      int64 `json:"read_seq"`
	}
	if status, err := decodeJSON(w, r, &req); err != nil {
		writeError(w, status, err.Error())
		return
	}

	res, err := a.chat.MarkReceipt(r.Context(), convID, userID, req.DeliveredSeq, req.ReadSeq)
	if err != nil {
		a.writeDomainError(w, r, "mark_receipt", err)
		return
	}
	if res.Changed {
		a.broadcastReceiptUpdated(res)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation_id":    res.ConversationID,
		"user_id":            res.UserID,
		"last_delivered_seq": res.LastDeliveredSeq,
		"last_read_seq":      res.LastReadSeq,
		"changed":            res.Changed,
	})
}
