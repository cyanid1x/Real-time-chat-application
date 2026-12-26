package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"strings"

	"realtime-chat/backend/internal/auth"
	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/internal/metrics"
	"realtime-chat/backend/internal/realtime"
)

// Options holds the dependencies required to construct the HTTP API handler.
type Options struct {
	Logger        *slog.Logger
	DB            Pinger
	Chat          *chat.Service
	Tokens        *auth.TokenManager
	Hub           *realtime.Hub
	Metrics       *metrics.Recorder
	AllowedOrigin string
	InstanceID    string
	StaticDir     string
}

// NewHandler wires routes, auth middleware, WebSocket upgrade, observability metrics,
// optional SPA static asset serving, structured logging, and strict CORS.
func NewHandler(opts Options) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	instanceID := opts.InstanceID
	if instanceID == "" && opts.Hub != nil {
		instanceID = opts.Hub.InstanceID()
	}

	rec := opts.Metrics
	if rec == nil && opts.Hub != nil {
		rec = opts.Hub.Metrics()
	}
	if rec == nil {
		rec = metrics.NewRecorder()
	}

	a := &api{
		logger:           logger,
		db:               opts.DB,
		chat:             opts.Chat,
		tokens:           opts.Tokens,
		hub:              opts.Hub,
		metrics:          rec,
		instanceID:       instanceID,
		staticDir:        strings.TrimSpace(opts.StaticDir),
		wsOriginPatterns: buildWSOriginPatterns(opts.AllowedOrigin),
	}

	if opts.Hub != nil && opts.Chat != nil {
		opts.Hub.SetOnPresenceChange(a.handlePresenceChange)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", a.homeOrSPAHandler)
	mux.HandleFunc("/health", a.healthHandler)
	mux.HandleFunc("/metrics", a.metricsHandler)
	mux.HandleFunc("/ws", a.wsHandler)
	mux.HandleFunc("/register", a.registerHandler)
	mux.HandleFunc("/login", a.loginHandler)
	mux.HandleFunc("/profile", requireAuth(opts.Tokens, a.profileHandler))
	mux.HandleFunc("/users", requireAuth(opts.Tokens, a.searchUsersHandler))
	mux.HandleFunc("/presence", requireAuth(opts.Tokens, a.presenceHandler))
	mux.HandleFunc("/conversations", requireAuth(opts.Tokens, a.conversationsHandler))
	mux.HandleFunc("/conversations/", requireAuth(opts.Tokens, a.conversationSubroutesHandler))

	var handler http.Handler = mux
	if instanceID != "" {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Server-Instance", instanceID)
			mux.ServeHTTP(w, r)
		})
	}

	return withRequestLogging(logger, rec, withStrictCORS(opts.AllowedOrigin, handler))
}
