package httpapi

import (
	"io"
	"log/slog"
	"net/http"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
)

// Options holds the dependencies required to construct the HTTP API handler.
type Options struct {
	Logger        *slog.Logger
	DB            Pinger
	Chat          *chat.Service
	Tokens        *auth.TokenManager
	AllowedOrigin string
}

// NewHandler wires routes, auth middleware, structured request/error logging, and strict CORS.
func NewHandler(opts Options) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	a := &api{
		logger: logger,
		db:     opts.DB,
		chat:   opts.Chat,
		tokens: opts.Tokens,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", a.homeHandler)
	mux.HandleFunc("/health", a.healthHandler)
	mux.HandleFunc("/register", a.registerHandler)
	mux.HandleFunc("/login", a.loginHandler)
	mux.HandleFunc("/profile", requireAuth(opts.Tokens, a.profileHandler))
	mux.HandleFunc("/users", requireAuth(opts.Tokens, a.searchUsersHandler))
	mux.HandleFunc("/conversations", requireAuth(opts.Tokens, a.conversationsHandler))
	mux.HandleFunc("/conversations/", requireAuth(opts.Tokens, a.conversationMessagesHandler))

	return withRequestLogging(logger, withStrictCORS(opts.AllowedOrigin, mux))
}
