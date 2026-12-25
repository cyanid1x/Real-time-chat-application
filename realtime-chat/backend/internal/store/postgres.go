package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"realtime-chat/backend/internal/chat"
	"realtime-chat/backend/migrations"
)

const migrationAdvisoryLockKey int64 = 74839201

// Open creates and verifies a PostgreSQL connection pool.
func Open(ctx context.Context, dsn string) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("database DSN is empty")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres connection: %w", err)
	}

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return db, nil
}

// Migrate applies all pending goose SQL migrations safely across concurrent processes.
func Migrate(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration lock connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, migrationAdvisoryLockKey); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationAdvisoryLockKey)
	}()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("init goose provider: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply goose migrations: %w", err)
	}
	return nil
}

// PostgresStore implements chat.Store backed by PostgreSQL.
type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) CreateUser(ctx context.Context, username, passwordHash, avatarURL string) (chat.User, error) {
	var user chat.User
	err := s.db.QueryRowContext(
		ctx,
		`INSERT INTO users (username, password_hash, avatar_url)
		 VALUES ($1, $2, NULLIF($3, ''))
		 RETURNING id, username, COALESCE(avatar_url, ''), created_at`,
		username, passwordHash, avatarURL,
	).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return chat.User{}, chat.ErrUsernameTaken
		}
		return chat.User{}, fmt.Errorf("insert user: %w", err)
	}
	return user, nil
}

func (s *PostgresStore) GetUserByUsername(ctx context.Context, username string) (chat.UserWithHash, error) {
	var record chat.UserWithHash
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, username, password_hash, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE username = $1`,
		username,
	).Scan(&record.ID, &record.Username, &record.PasswordHash, &record.AvatarURL, &record.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return chat.UserWithHash{}, chat.ErrNotFound
	}
	if err != nil {
		return chat.UserWithHash{}, fmt.Errorf("query user by username: %w", err)
	}
	return record, nil
}

func (s *PostgresStore) GetUserByID(ctx context.Context, userID int64) (chat.User, error) {
	var user chat.User
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, username, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE id = $1`,
		userID,
	).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return chat.User{}, chat.ErrNotFound
	}
	if err != nil {
		return chat.User{}, fmt.Errorf("query user by id: %w", err)
	}
	return user, nil
}

func (s *PostgresStore) UpdateUserAvatar(ctx context.Context, userID int64, avatarURL string) (chat.User, error) {
	var user chat.User
	err := s.db.QueryRowContext(
		ctx,
		`UPDATE users
		 SET avatar_url = NULLIF($1, '')
		 WHERE id = $2
		 RETURNING id, username, COALESCE(avatar_url, ''), created_at`,
		avatarURL, userID,
	).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return chat.User{}, chat.ErrNotFound
	}
	if err != nil {
		return chat.User{}, fmt.Errorf("update user avatar: %w", err)
	}
	return user, nil
}

func escapeILIKE(term string) string {
	return strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	).Replace(term)
}

func (s *PostgresStore) SearchUsers(ctx context.Context, excludeUserID int64, term string, limit int) ([]chat.User, error) {
	if limit <= 0 {
		limit = 25
	}
	pattern := "%" + escapeILIKE(term) + "%"
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, username, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE id <> $1 AND username ILIKE $2 ESCAPE '\'
		 ORDER BY username ASC
		 LIMIT $3`,
		excludeUserID, pattern, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("search users: %w", err)
	}
	defer rows.Close()

	users := make([]chat.User, 0)
	for rows.Next() {
		var u chat.User
		if err := rows.Scan(&u.ID, &u.Username, &u.AvatarURL, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan searched user: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate searched users: %w", err)
	}
	return users, nil
}

func (s *PostgresStore) ListDirectConversations(ctx context.Context, userID int64) ([]chat.Conversation, error) {
	rows, err := s.db.QueryContext(
		ctx,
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
		return nil, fmt.Errorf("list direct conversations: %w", err)
	}
	defer rows.Close()

	conversations := make([]chat.Conversation, 0)
	for rows.Next() {
		var conv chat.Conversation
		var other chat.User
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
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		conv.OtherUser = &other
		if lmID.Valid {
			conv.LastMessage = &chat.Message{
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
		return nil, fmt.Errorf("iterate conversations: %w", err)
	}
	return conversations, nil
}

func (s *PostgresStore) FindOrCreateDirectConversation(ctx context.Context, userID, targetUserID int64) (chat.Conversation, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return chat.Conversation{}, false, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	lowID, highID := userID, targetUserID
	if lowID > highID {
		lowID, highID = highID, lowID
	}
	lockKey := strconv.FormatInt(lowID, 10) + ":" + strconv.FormatInt(highID, 10)
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
		return chat.Conversation{}, false, fmt.Errorf("advisory lock pair: %w", err)
	}

	var conv chat.Conversation
	created := false
	err = tx.QueryRowContext(
		ctx,
		`SELECT c.id, COALESCE(c.name, ''), c.is_group, c.created_at
		 FROM conversations c
		 JOIN conversation_members cm1 ON cm1.conversation_id = c.id AND cm1.user_id = $1
		 JOIN conversation_members cm2 ON cm2.conversation_id = c.id AND cm2.user_id = $2
		 WHERE c.is_group = FALSE
		 ORDER BY c.id ASC
		 LIMIT 1`,
		userID, targetUserID,
	).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.CreatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		created = true
		if err := tx.QueryRowContext(
			ctx,
			`INSERT INTO conversations (is_group)
			 VALUES (FALSE)
			 RETURNING id, COALESCE(name, ''), is_group, created_at`,
		).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.CreatedAt); err != nil {
			return chat.Conversation{}, false, fmt.Errorf("insert conversation: %w", err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO conversation_members (conversation_id, user_id) VALUES ($1, $2), ($1, $3)`,
			conv.ID, userID, targetUserID,
		); err != nil {
			return chat.Conversation{}, false, fmt.Errorf("insert conversation members: %w", err)
		}
	} else if err != nil {
		return chat.Conversation{}, false, fmt.Errorf("query existing conversation: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return chat.Conversation{}, false, fmt.Errorf("commit conversation tx: %w", err)
	}
	return conv, created, nil
}

func (s *PostgresStore) CheckConversationMembership(ctx context.Context, conversationID, userID int64) (bool, bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT EXISTS(SELECT 1 FROM conversations WHERE id = $1)`,
		conversationID,
	).Scan(&exists); err != nil {
		return false, false, fmt.Errorf("check conversation existence: %w", err)
	}
	if !exists {
		return false, false, nil
	}

	var isMember bool
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT EXISTS(
			SELECT 1 FROM conversation_members
			WHERE conversation_id = $1 AND user_id = $2
		)`,
		conversationID, userID,
	).Scan(&isMember); err != nil {
		return true, false, fmt.Errorf("check conversation membership: %w", err)
	}
	return true, isMember, nil
}

func (s *PostgresStore) ListMessages(ctx context.Context, conversationID int64) ([]chat.Message, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT m.id, m.conversation_id, m.sender_id, u.username, m.content, m.created_at
		 FROM messages m
		 JOIN users u ON u.id = m.sender_id
		 WHERE m.conversation_id = $1
		 ORDER BY m.created_at ASC, m.id ASC`,
		conversationID,
	)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	defer rows.Close()

	messages := make([]chat.Message, 0)
	for rows.Next() {
		var msg chat.Message
		if err := rows.Scan(
			&msg.ID,
			&msg.ConversationID,
			&msg.SenderID,
			&msg.SenderUsername,
			&msg.Content,
			&msg.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan message: %w", err)
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate messages: %w", err)
	}
	return messages, nil
}

func (s *PostgresStore) CreateMessage(ctx context.Context, conversationID, senderID int64, content string) (chat.Message, error) {
	var msg chat.Message
	err := s.db.QueryRowContext(
		ctx,
		`INSERT INTO messages (conversation_id, sender_id, content)
		 VALUES ($1, $2, $3)
		 RETURNING id, conversation_id, sender_id,
		           (SELECT username FROM users WHERE id = $2),
		           content, created_at`,
		conversationID, senderID, content,
	).Scan(
		&msg.ID,
		&msg.ConversationID,
		&msg.SenderID,
		&msg.SenderUsername,
		&msg.Content,
		&msg.CreatedAt,
	)
	if err != nil {
		return chat.Message{}, fmt.Errorf("insert message: %w", err)
	}
	return msg, nil
}
