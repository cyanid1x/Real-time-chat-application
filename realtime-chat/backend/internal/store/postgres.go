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

// attachMembersAndDirectPartner batch-loads members and receipt watermarks for all
// given conversations in one query, populating Members (and OtherUser for 1:1 chats).
func (s *PostgresStore) attachMembersAndDirectPartner(ctx context.Context, conversations []chat.Conversation, viewerUserID int64) error {
	if len(conversations) == 0 {
		return nil
	}
	convIDs := make([]int64, 0, len(conversations))
	indexByID := make(map[int64]int, len(conversations))
	for i := range conversations {
		cid := conversations[i].ID
		convIDs = append(convIDs, cid)
		indexByID[cid] = i
		conversations[i].Members = make([]chat.ConversationMember, 0, 2)
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT cm.conversation_id,
		        u.id,
		        u.username,
		        COALESCE(u.avatar_url, ''),
		        u.created_at,
		        cm.last_delivered_seq,
		        cm.last_read_seq
		 FROM conversation_members cm
		 JOIN users u ON u.id = cm.user_id
		 WHERE cm.conversation_id = ANY($1)
		 ORDER BY cm.conversation_id ASC, u.username ASC, u.id ASC`,
		convIDs,
	)
	if err != nil {
		return fmt.Errorf("load conversation members: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int64
		var m chat.ConversationMember
		if err := rows.Scan(
			&cid,
			&m.UserID,
			&m.Username,
			&m.AvatarURL,
			&m.CreatedAt,
			&m.LastDeliveredSeq,
			&m.LastReadSeq,
		); err != nil {
			return fmt.Errorf("scan conversation member: %w", err)
		}
		idx, ok := indexByID[cid]
		if !ok {
			continue
		}
		conversations[idx].Members = append(conversations[idx].Members, m)
		if !conversations[idx].IsGroup && m.UserID != viewerUserID && conversations[idx].OtherUser == nil {
			other := chat.User{
				ID:        m.UserID,
				Username:  m.Username,
				AvatarURL: m.AvatarURL,
				CreatedAt: m.CreatedAt,
			}
			conversations[idx].OtherUser = &other
		}
	}
	return rows.Err()
}

// ListConversations returns both 1:1 and group conversations for userID, ordered by
// most recent message/activity, along with all members and their receipt watermarks.
func (s *PostgresStore) ListConversations(ctx context.Context, userID int64) ([]chat.Conversation, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT
			c.id,
			COALESCE(c.name, ''),
			c.is_group,
			c.last_seq,
			c.created_at,
			lm.id,
			lm.seq,
			lm.client_msg_id,
			lm.sender_id,
			lm.sender_username,
			lm.content,
			lm.created_at
		 FROM conversations c
		 JOIN conversation_members cm_self
		   ON cm_self.conversation_id = c.id AND cm_self.user_id = $1
		 LEFT JOIN LATERAL (
			SELECT m.id, m.seq, COALESCE(m.client_msg_id::text, '') AS client_msg_id,
			       m.sender_id, su.username AS sender_username, m.content, m.created_at
			FROM messages m
			JOIN users su ON su.id = m.sender_id
			WHERE m.conversation_id = c.id
			ORDER BY m.seq DESC
			LIMIT 1
		 ) lm ON TRUE
		 ORDER BY COALESCE(lm.created_at, c.created_at) DESC, c.id DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()

	conversations := make([]chat.Conversation, 0)
	for rows.Next() {
		var conv chat.Conversation
		var lmID, lmSeq, lmSenderID sql.NullInt64
		var lmClientMsgID, lmSenderUsername, lmContent sql.NullString
		var lmCreatedAt sql.NullTime

		if err := rows.Scan(
			&conv.ID,
			&conv.Name,
			&conv.IsGroup,
			&conv.LastSeq,
			&conv.CreatedAt,
			&lmID,
			&lmSeq,
			&lmClientMsgID,
			&lmSenderID,
			&lmSenderUsername,
			&lmContent,
			&lmCreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan conversation: %w", err)
		}
		if lmID.Valid {
			conv.LastMessage = &chat.Message{
				ID:             lmID.Int64,
				ConversationID: conv.ID,
				Seq:            lmSeq.Int64,
				ClientMsgID:    lmClientMsgID.String,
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

	if err := s.attachMembersAndDirectPartner(ctx, conversations, userID); err != nil {
		return nil, err
	}
	return conversations, nil
}

// GetConversationDetail loads a single conversation with all members, receipt watermarks,
// and latest message from viewerUserID's perspective.
func (s *PostgresStore) GetConversationDetail(ctx context.Context, conversationID, viewerUserID int64) (chat.Conversation, error) {
	var conv chat.Conversation
	var lmID, lmSeq, lmSenderID sql.NullInt64
	var lmClientMsgID, lmSenderUsername, lmContent sql.NullString
	var lmCreatedAt sql.NullTime

	err := s.db.QueryRowContext(
		ctx,
		`SELECT
			c.id,
			COALESCE(c.name, ''),
			c.is_group,
			c.last_seq,
			c.created_at,
			lm.id,
			lm.seq,
			lm.client_msg_id,
			lm.sender_id,
			lm.sender_username,
			lm.content,
			lm.created_at
		 FROM conversations c
		 LEFT JOIN LATERAL (
			SELECT m.id, m.seq, COALESCE(m.client_msg_id::text, '') AS client_msg_id,
			       m.sender_id, su.username AS sender_username, m.content, m.created_at
			FROM messages m
			JOIN users su ON su.id = m.sender_id
			WHERE m.conversation_id = c.id
			ORDER BY m.seq DESC
			LIMIT 1
		 ) lm ON TRUE
		 WHERE c.id = $1`,
		conversationID,
	).Scan(
		&conv.ID,
		&conv.Name,
		&conv.IsGroup,
		&conv.LastSeq,
		&conv.CreatedAt,
		&lmID,
		&lmSeq,
		&lmClientMsgID,
		&lmSenderID,
		&lmSenderUsername,
		&lmContent,
		&lmCreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return chat.Conversation{}, chat.ErrNotFound
	}
	if err != nil {
		return chat.Conversation{}, fmt.Errorf("get conversation detail: %w", err)
	}

	if lmID.Valid {
		conv.LastMessage = &chat.Message{
			ID:             lmID.Int64,
			ConversationID: conv.ID,
			Seq:            lmSeq.Int64,
			ClientMsgID:    lmClientMsgID.String,
			SenderID:       lmSenderID.Int64,
			SenderUsername: lmSenderUsername.String,
			Content:        lmContent.String,
			CreatedAt:      lmCreatedAt.Time,
		}
	}

	slice := []chat.Conversation{conv}
	if err := s.attachMembersAndDirectPartner(ctx, slice, viewerUserID); err != nil {
		return chat.Conversation{}, err
	}
	return slice[0], nil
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
		`SELECT c.id, COALESCE(c.name, ''), c.is_group, c.last_seq, c.created_at
		 FROM conversations c
		 JOIN conversation_members cm1 ON cm1.conversation_id = c.id AND cm1.user_id = $1
		 JOIN conversation_members cm2 ON cm2.conversation_id = c.id AND cm2.user_id = $2
		 WHERE c.is_group = FALSE
		 ORDER BY c.id ASC
		 LIMIT 1`,
		userID, targetUserID,
	).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.LastSeq, &conv.CreatedAt)

	if errors.Is(err, sql.ErrNoRows) {
		created = true
		if err := tx.QueryRowContext(
			ctx,
			`INSERT INTO conversations (is_group)
			 VALUES (FALSE)
			 RETURNING id, COALESCE(name, ''), is_group, last_seq, created_at`,
		).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.LastSeq, &conv.CreatedAt); err != nil {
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

func (s *PostgresStore) CreateGroupConversation(ctx context.Context, name string, memberIDs []int64) (chat.Conversation, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return chat.Conversation{}, fmt.Errorf("begin create group tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var conv chat.Conversation
	if err := tx.QueryRowContext(
		ctx,
		`INSERT INTO conversations (name, is_group)
		 VALUES ($1, TRUE)
		 RETURNING id, COALESCE(name, ''), is_group, last_seq, created_at`,
		name,
	).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.LastSeq, &conv.CreatedAt); err != nil {
		return chat.Conversation{}, fmt.Errorf("insert group conversation: %w", err)
	}

	for _, uid := range memberIDs {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO conversation_members (conversation_id, user_id)
			 VALUES ($1, $2)
			 ON CONFLICT (conversation_id, user_id) DO NOTHING`,
			conv.ID, uid,
		); err != nil {
			return chat.Conversation{}, fmt.Errorf("insert group member %d: %w", uid, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return chat.Conversation{}, fmt.Errorf("commit create group tx: %w", err)
	}
	return conv, nil
}

func (s *PostgresStore) AddGroupMember(ctx context.Context, conversationID, newUserID int64) error {
	_, err := s.db.ExecContext(
		ctx,
		`INSERT INTO conversation_members (conversation_id, user_id)
		 VALUES ($1, $2)
		 ON CONFLICT (conversation_id, user_id) DO NOTHING`,
		conversationID, newUserID,
	)
	if err != nil {
		return fmt.Errorf("add group member: %w", err)
	}
	return nil
}

func (s *PostgresStore) RemoveGroupMember(ctx context.Context, conversationID, targetUserID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove group member tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Serialize membership removal with CreateMessage on the same conversation row lock.
	var lockedID int64
	if err := tx.QueryRowContext(
		ctx,
		`SELECT id FROM conversations WHERE id = $1 FOR UPDATE`,
		conversationID,
	).Scan(&lockedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return chat.ErrNotFound
		}
		return fmt.Errorf("lock conversation for member removal: %w", err)
	}

	res, err := tx.ExecContext(
		ctx,
		`DELETE FROM conversation_members
		 WHERE conversation_id = $1 AND user_id = $2`,
		conversationID, targetUserID,
	)
	if err != nil {
		return fmt.Errorf("remove group member: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return chat.ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit remove group member tx: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetConversationWithMembers(ctx context.Context, conversationID int64) (chat.Conversation, []chat.User, error) {
	var conv chat.Conversation
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, COALESCE(name, ''), is_group, last_seq, created_at
		 FROM conversations
		 WHERE id = $1`,
		conversationID,
	).Scan(&conv.ID, &conv.Name, &conv.IsGroup, &conv.LastSeq, &conv.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return chat.Conversation{}, nil, chat.ErrNotFound
	}
	if err != nil {
		return chat.Conversation{}, nil, fmt.Errorf("query conversation: %w", err)
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT u.id, u.username, COALESCE(u.avatar_url, ''), u.created_at
		 FROM conversation_members cm
		 JOIN users u ON u.id = cm.user_id
		 WHERE cm.conversation_id = $1
		 ORDER BY u.id ASC`,
		conversationID,
	)
	if err != nil {
		return chat.Conversation{}, nil, fmt.Errorf("query conversation members: %w", err)
	}
	defer rows.Close()

	members := make([]chat.User, 0, 2)
	for rows.Next() {
		var u chat.User
		if err := rows.Scan(&u.ID, &u.Username, &u.AvatarURL, &u.CreatedAt); err != nil {
			return chat.Conversation{}, nil, fmt.Errorf("scan conversation member: %w", err)
		}
		members = append(members, u)
	}
	if err := rows.Err(); err != nil {
		return chat.Conversation{}, nil, fmt.Errorf("iterate conversation members: %w", err)
	}
	return conv, members, nil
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

func (s *PostgresStore) ListMessagesPage(ctx context.Context, conversationID int64, opts chat.MessagePageOptions) (chat.MessagePage, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = chat.DefaultMessagePageLimit
	}
	fetchLimit := limit + 1

	var (
		rows *sql.Rows
		err  error
		desc bool
	)

	switch {
	case opts.AfterSeq != nil:
		rows, err = s.db.QueryContext(
			ctx,
			`SELECT m.id, m.conversation_id, m.seq, COALESCE(m.client_msg_id::text, ''),
			        m.sender_id, u.username, m.content, m.created_at
			 FROM messages m
			 JOIN users u ON u.id = m.sender_id
			 WHERE m.conversation_id = $1 AND m.seq > $2
			 ORDER BY m.seq ASC
			 LIMIT $3`,
			conversationID, *opts.AfterSeq, fetchLimit,
		)

	case opts.BeforeSeq != nil:
		desc = true
		rows, err = s.db.QueryContext(
			ctx,
			`SELECT m.id, m.conversation_id, m.seq, COALESCE(m.client_msg_id::text, ''),
			        m.sender_id, u.username, m.content, m.created_at
			 FROM messages m
			 JOIN users u ON u.id = m.sender_id
			 WHERE m.conversation_id = $1 AND m.seq < $2
			 ORDER BY m.seq DESC
			 LIMIT $3`,
			conversationID, *opts.BeforeSeq, fetchLimit,
		)

	default:
		desc = true
		rows, err = s.db.QueryContext(
			ctx,
			`SELECT m.id, m.conversation_id, m.seq, COALESCE(m.client_msg_id::text, ''),
			        m.sender_id, u.username, m.content, m.created_at
			 FROM messages m
			 JOIN users u ON u.id = m.sender_id
			 WHERE m.conversation_id = $1
			 ORDER BY m.seq DESC
			 LIMIT $2`,
			conversationID, fetchLimit,
		)
	}
	if err != nil {
		return chat.MessagePage{}, fmt.Errorf("list messages page: %w", err)
	}
	defer rows.Close()

	messages := make([]chat.Message, 0, fetchLimit)
	for rows.Next() {
		var msg chat.Message
		if err := rows.Scan(
			&msg.ID,
			&msg.ConversationID,
			&msg.Seq,
			&msg.ClientMsgID,
			&msg.SenderID,
			&msg.SenderUsername,
			&msg.Content,
			&msg.CreatedAt,
		); err != nil {
			return chat.MessagePage{}, fmt.Errorf("scan message: %w", err)
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return chat.MessagePage{}, fmt.Errorf("iterate messages: %w", err)
	}

	hasMore := false
	if len(messages) > limit {
		hasMore = true
		messages = messages[:limit]
	}

	if desc {
		for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
			messages[i], messages[j] = messages[j], messages[i]
		}
	}

	return chat.MessagePage{
		Messages: messages,
		HasMore:  hasMore,
	}, nil
}

func (s *PostgresStore) CreateMessage(ctx context.Context, conversationID, senderID int64, clientMsgID, content string) (chat.Message, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return chat.Message{}, false, fmt.Errorf("begin create message tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var currentSeq int64
	if err := tx.QueryRowContext(
		ctx,
		`SELECT last_seq FROM conversations WHERE id = $1 FOR UPDATE`,
		conversationID,
	).Scan(&currentSeq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return chat.Message{}, false, chat.ErrNotFound
		}
		return chat.Message{}, false, fmt.Errorf("lock conversation for seq: %w", err)
	}

	// Re-verify membership inside the conversation row lock so a concurrently removed
	// group member cannot insert a message after removal commits.
	var stillMember bool
	if err := tx.QueryRowContext(
		ctx,
		`SELECT EXISTS(
			SELECT 1 FROM conversation_members
			WHERE conversation_id = $1 AND user_id = $2
		)`,
		conversationID, senderID,
	).Scan(&stillMember); err != nil {
		return chat.Message{}, false, fmt.Errorf("verify sender membership in tx: %w", err)
	}
	if !stillMember {
		return chat.Message{}, false, fmt.Errorf("%w: you are not a member of this conversation", chat.ErrForbidden)
	}

	if clientMsgID != "" {
		var existing chat.Message
		err := tx.QueryRowContext(
			ctx,
			`SELECT m.id, m.conversation_id, m.seq, COALESCE(m.client_msg_id::text, ''),
			        m.sender_id, u.username, m.content, m.created_at
			 FROM messages m
			 JOIN users u ON u.id = m.sender_id
			 WHERE m.conversation_id = $1 AND m.sender_id = $2 AND m.client_msg_id = $3::uuid`,
			conversationID, senderID, clientMsgID,
		).Scan(
			&existing.ID,
			&existing.ConversationID,
			&existing.Seq,
			&existing.ClientMsgID,
			&existing.SenderID,
			&existing.SenderUsername,
			&existing.Content,
			&existing.CreatedAt,
		)
		if err == nil {
			if commitErr := tx.Commit(); commitErr != nil {
				return chat.Message{}, false, fmt.Errorf("commit duplicate lookup tx: %w", commitErr)
			}
			return existing, true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return chat.Message{}, false, fmt.Errorf("check existing client_msg_id: %w", err)
		}
	}

	var nextSeq int64
	if err := tx.QueryRowContext(
		ctx,
		`UPDATE conversations
		 SET last_seq = last_seq + 1
		 WHERE id = $1
		 RETURNING last_seq`,
		conversationID,
	).Scan(&nextSeq); err != nil {
		return chat.Message{}, false, fmt.Errorf("increment conversation last_seq: %w", err)
	}

	var msg chat.Message
	err = tx.QueryRowContext(
		ctx,
		`INSERT INTO messages (conversation_id, seq, client_msg_id, sender_id, content)
		 VALUES ($1, $2, NULLIF($3, '')::uuid, $4, $5)
		 RETURNING id, conversation_id, seq, COALESCE(client_msg_id::text, ''),
		           sender_id, (SELECT username FROM users WHERE id = $4),
		           content, created_at`,
		conversationID, nextSeq, clientMsgID, senderID, content,
	).Scan(
		&msg.ID,
		&msg.ConversationID,
		&msg.Seq,
		&msg.ClientMsgID,
		&msg.SenderID,
		&msg.SenderUsername,
		&msg.Content,
		&msg.CreatedAt,
	)
	if err != nil {
		return chat.Message{}, false, fmt.Errorf("insert message: %w", err)
	}

	// Sender has inherently delivered and read up to their own newly created message seq.
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE conversation_members
		 SET last_delivered_seq = GREATEST(last_delivered_seq, $3),
		     last_read_seq      = GREATEST(last_read_seq, $3)
		 WHERE conversation_id = $1 AND user_id = $2`,
		conversationID, senderID, nextSeq,
	); err != nil {
		return chat.Message{}, false, fmt.Errorf("advance sender receipt watermark: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return chat.Message{}, false, fmt.Errorf("commit message tx: %w", err)
	}
	return msg, false, nil
}

// UpdateReceipt monotonically advances last_delivered_seq and last_read_seq for a member,
// clamped to conversations.last_seq, and reports whether either watermark increased.
func (s *PostgresStore) UpdateReceipt(ctx context.Context, conversationID, userID int64, deliveredSeq, readSeq int64) (int64, int64, bool, error) {
	var prevDelivered, prevRead, maxSeq int64
	err := s.db.QueryRowContext(
		ctx,
		`SELECT cm.last_delivered_seq, cm.last_read_seq, c.last_seq
		 FROM conversation_members cm
		 JOIN conversations c ON c.id = cm.conversation_id
		 WHERE cm.conversation_id = $1 AND cm.user_id = $2`,
		conversationID, userID,
	).Scan(&prevDelivered, &prevRead, &maxSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, chat.ErrForbidden
	}
	if err != nil {
		return 0, 0, false, fmt.Errorf("read current receipt state: %w", err)
	}

	if deliveredSeq > maxSeq {
		deliveredSeq = maxSeq
	}
	if readSeq > maxSeq {
		readSeq = maxSeq
	}
	if readSeq > deliveredSeq {
		deliveredSeq = readSeq
	}

	targetDelivered := max(prevDelivered, deliveredSeq)
	targetRead := max(prevRead, readSeq)
	if targetDelivered == prevDelivered && targetRead == prevRead {
		return prevDelivered, prevRead, false, nil
	}

	var newDelivered, newRead int64
	err = s.db.QueryRowContext(
		ctx,
		`UPDATE conversation_members cm
		 SET last_delivered_seq = GREATEST(cm.last_delivered_seq, LEAST($3, (SELECT last_seq FROM conversations WHERE id = $1))),
		     last_read_seq      = GREATEST(cm.last_read_seq,      LEAST($4, (SELECT last_seq FROM conversations WHERE id = $1)))
		 WHERE cm.conversation_id = $1 AND cm.user_id = $2
		 RETURNING cm.last_delivered_seq, cm.last_read_seq`,
		conversationID, userID, targetDelivered, targetRead,
	).Scan(&newDelivered, &newRead)
	if err != nil {
		return 0, 0, false, fmt.Errorf("update receipt watermarks: %w", err)
	}
	changed := newDelivered > prevDelivered || newRead > prevRead
	return newDelivered, newRead, changed, nil
}

// ListPeerUserIDs returns all distinct peer user IDs (excluding userID itself)
// that share at least one conversation with userID.
func (s *PostgresStore) ListPeerUserIDs(ctx context.Context, userID int64) ([]int64, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT DISTINCT cm_peer.user_id
		 FROM conversation_members cm_self
		 JOIN conversation_members cm_peer
		   ON cm_peer.conversation_id = cm_self.conversation_id
		 WHERE cm_self.user_id = $1 AND cm_peer.user_id <> $1`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("list peer user IDs: %w", err)
	}
	defer rows.Close()

	peers := make([]int64, 0, 8)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan peer user ID: %w", err)
		}
		peers = append(peers, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate peer user IDs: %w", err)
	}
	return peers, nil
}
