package chat

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"realtime-chat/backend/internal/auth"
)

var (
	ErrInvalidInput       = errors.New("invalid input")
	ErrUsernameTaken      = errors.New("username is already taken")
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrNotFound           = errors.New("resource not found")
	ErrForbidden          = errors.New("forbidden")
)

type User struct {
	ID        int64     `json:"id"`
	Username  string    `json:"username"`
	AvatarURL string    `json:"avatar_url,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type UserWithHash struct {
	User
	PasswordHash string
}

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

// Store abstracts all persistence queries needed by the chat domain.
type Store interface {
	CreateUser(ctx context.Context, username, passwordHash, avatarURL string) (User, error)
	GetUserByUsername(ctx context.Context, username string) (UserWithHash, error)
	GetUserByID(ctx context.Context, userID int64) (User, error)
	UpdateUserAvatar(ctx context.Context, userID int64, avatarURL string) (User, error)
	SearchUsers(ctx context.Context, excludeUserID int64, term string, limit int) ([]User, error)

	ListDirectConversations(ctx context.Context, userID int64) ([]Conversation, error)
	FindOrCreateDirectConversation(ctx context.Context, userID, targetUserID int64) (Conversation, bool, error)
	CheckConversationMembership(ctx context.Context, conversationID, userID int64) (exists bool, isMember bool, err error)
	ListMessages(ctx context.Context, conversationID int64) ([]Message, error)
	CreateMessage(ctx context.Context, conversationID, senderID int64, content string) (Message, error)
}

// Service enforces chat domain rules: validation, membership, direct conversations, and messaging.
type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

func ValidateCredentialsInput(username, password string) (string, error) {
	trimmed := strings.TrimSpace(username)
	uLen := utf8.RuneCountInString(trimmed)
	if uLen < 3 || uLen > 50 {
		return "", fmt.Errorf("%w: username must be between 3 and 50 characters", ErrInvalidInput)
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", fmt.Errorf("%w: username cannot contain spaces", ErrInvalidInput)
	}
	pLen := utf8.RuneCountInString(password)
	if pLen < 6 {
		return "", fmt.Errorf("%w: password must be at least 6 characters", ErrInvalidInput)
	}
	if pLen > 128 {
		return "", fmt.Errorf("%w: password must be 128 characters or fewer", ErrInvalidInput)
	}
	return trimmed, nil
}

func ValidateAvatarURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 2048 {
		return "", fmt.Errorf("%w: avatar_url must be 2048 characters or fewer", ErrInvalidInput)
	}
	parsed, err := url.ParseRequestURI(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%w: avatar_url must be a valid http:// or https:// URL", ErrInvalidInput)
	}
	return trimmed, nil
}

func (s *Service) Register(ctx context.Context, username, password, rawAvatar string) (User, error) {
	cleanUsername, err := ValidateCredentialsInput(username, password)
	if err != nil {
		return User{}, err
	}
	avatarURL, err := ValidateAvatarURL(rawAvatar)
	if err != nil {
		return User{}, err
	}
	pwHash, err := auth.HashPassword(password)
	if err != nil {
		return User{}, err
	}
	return s.store.CreateUser(ctx, cleanUsername, pwHash, avatarURL)
}

func (s *Service) Authenticate(ctx context.Context, username, password string) (User, error) {
	trimmed := strings.TrimSpace(username)
	if trimmed == "" || password == "" {
		return User{}, fmt.Errorf("%w: username and password are required", ErrInvalidInput)
	}
	record, err := s.store.GetUserByUsername(ctx, trimmed)
	if errors.Is(err, ErrNotFound) {
		return User{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, err
	}
	if !auth.VerifyPassword(password, record.PasswordHash) {
		return User{}, ErrInvalidCredentials
	}
	return record.User, nil
}

func (s *Service) GetProfile(ctx context.Context, userID int64) (User, error) {
	return s.store.GetUserByID(ctx, userID)
}

func (s *Service) UpdateAvatar(ctx context.Context, userID int64, rawAvatar string) (User, error) {
	avatarURL, err := ValidateAvatarURL(rawAvatar)
	if err != nil {
		return User{}, err
	}
	return s.store.UpdateUserAvatar(ctx, userID, avatarURL)
}

func (s *Service) SearchUsers(ctx context.Context, userID int64, rawQuery string) ([]User, error) {
	query := strings.TrimSpace(rawQuery)
	if query == "" {
		return []User{}, nil
	}
	if utf8.RuneCountInString(query) > 50 {
		return nil, fmt.Errorf("%w: search query must be 50 characters or fewer", ErrInvalidInput)
	}
	return s.store.SearchUsers(ctx, userID, query, 25)
}

func (s *Service) ListConversations(ctx context.Context, userID int64) ([]Conversation, error) {
	return s.store.ListDirectConversations(ctx, userID)
}

func (s *Service) OpenOrCreateDirectConversation(ctx context.Context, userID, targetUserID int64) (Conversation, []Message, bool, error) {
	if targetUserID <= 0 {
		return Conversation{}, nil, false, fmt.Errorf("%w: target_user_id is required", ErrInvalidInput)
	}
	if targetUserID == userID {
		return Conversation{}, nil, false, fmt.Errorf("%w: cannot create a one-to-one conversation with yourself", ErrInvalidInput)
	}
	targetUser, err := s.store.GetUserByID(ctx, targetUserID)
	if err != nil {
		return Conversation{}, nil, false, err
	}
	conv, created, err := s.store.FindOrCreateDirectConversation(ctx, userID, targetUserID)
	if err != nil {
		return Conversation{}, nil, false, err
	}
	conv.OtherUser = &targetUser
	messages, err := s.store.ListMessages(ctx, conv.ID)
	if err != nil {
		return Conversation{}, nil, false, err
	}
	return conv, messages, created, nil
}

func (s *Service) ensureMembership(ctx context.Context, conversationID, userID int64) error {
	exists, isMember, err := s.store.CheckConversationMembership(ctx, conversationID, userID)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: conversation not found", ErrNotFound)
	}
	if !isMember {
		return fmt.Errorf("%w: you are not a member of this conversation", ErrForbidden)
	}
	return nil
}

func (s *Service) ListMessages(ctx context.Context, conversationID, userID int64) ([]Message, error) {
	if err := s.ensureMembership(ctx, conversationID, userID); err != nil {
		return nil, err
	}
	return s.store.ListMessages(ctx, conversationID)
}

func (s *Service) SendMessage(ctx context.Context, conversationID, senderID int64, rawContent string) (Message, error) {
	content := strings.TrimSpace(rawContent)
	if content == "" {
		return Message{}, fmt.Errorf("%w: message content cannot be empty", ErrInvalidInput)
	}
	if utf8.RuneCountInString(content) > 4000 {
		return Message{}, fmt.Errorf("%w: message content must be 4000 characters or fewer", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, senderID); err != nil {
		return Message{}, err
	}
	return s.store.CreateMessage(ctx, conversationID, senderID, content)
}
