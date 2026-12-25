package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
)

const maxJSONBodyBytes = 1 << 20 // 1 MB

// Pinger verifies live database connectivity for the /health endpoint.
type Pinger interface {
	PingContext(ctx context.Context) error
}

type api struct {
	logger *slog.Logger
	db     Pinger
	chat   *chat.Service
	tokens *auth.TokenManager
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

func (a *api) homeHandler(w http.ResponseWriter, r *http.Request) {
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

func (a *api) healthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err := a.db.PingContext(r.Context()); err != nil {
		a.logger.ErrorContext(r.Context(), "database health check failed", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status":   "error",
			"database": "disconnected",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":   "ok",
		"database": "connected",
	})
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
		writeJSON(w, http.StatusOK, map[string]any{"user": user})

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
		writeJSON(w, http.StatusOK, map[string]any{
			"message": "profile updated",
			"user":    user,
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
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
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
		writeJSON(w, http.StatusOK, map[string]any{"conversations": conversations})

	case http.MethodPost:
		var req struct {
			TargetUserID int64 `json:"target_user_id"`
			UserID       int64 `json:"user_id"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}
		targetID := req.TargetUserID
		if targetID == 0 {
			targetID = req.UserID
		}
		conv, messages, created, err := a.chat.OpenOrCreateDirectConversation(r.Context(), userID, targetID)
		if err != nil {
			a.writeDomainError(w, r, "open_or_create_conversation", err)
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

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (a *api) conversationMessagesHandler(w http.ResponseWriter, r *http.Request) {
	userID, _ := userIDFromContext(r.Context())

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

	switch r.Method {
	case http.MethodGet:
		messages, err := a.chat.ListMessages(r.Context(), convID, userID)
		if err != nil {
			a.writeDomainError(w, r, "list_messages", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})

	case http.MethodPost:
		var req struct {
			Content string `json:"content"`
		}
		if status, err := decodeJSON(w, r, &req); err != nil {
			writeError(w, status, err.Error())
			return
		}
		msg, err := a.chat.SendMessage(r.Context(), convID, userID, req.Content)
		if err != nil {
			a.writeDomainError(w, r, "send_message", err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
