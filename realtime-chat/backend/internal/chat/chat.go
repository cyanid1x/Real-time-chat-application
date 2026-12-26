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

const (
	DefaultMessagePageLimit = 50
	MaxMessagePageLimit     = 100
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
	Online    bool      `json:"online"`
	CreatedAt time.Time `json:"created_at"`
}

type UserWithHash struct {
	User
	PasswordHash string
}

type ConversationMember struct {
	UserID           int64     `json:"user_id"`
	Username         string    `json:"username"`
	AvatarURL        string    `json:"avatar_url,omitempty"`
	Online           bool      `json:"online"`
	CreatedAt        time.Time `json:"created_at"`
	LastDeliveredSeq int64     `json:"last_delivered_seq"`
	LastReadSeq      int64     `json:"last_read_seq"`
}

type Conversation struct {
	ID          int64                `json:"id"`
	Name        string               `json:"name,omitempty"`
	IsGroup     bool                 `json:"is_group"`
	LastSeq     int64                `json:"last_seq"`
	CreatedAt   time.Time            `json:"created_at"`
	OtherUser   *User                `json:"other_user,omitempty"`
	Members     []ConversationMember `json:"members,omitempty"`
	LastMessage *Message             `json:"last_message,omitempty"`
}

type Message struct {
	ID             int64     `json:"id"`
	ConversationID int64     `json:"conversation_id"`
	Seq            int64     `json:"seq"`
	ClientMsgID    string    `json:"client_msg_id,omitempty"`
	SenderID       int64     `json:"sender_id"`
	SenderUsername string    `json:"sender_username"`
	Content        string    `json:"content"`
	CreatedAt      time.Time `json:"created_at"`
}

type MessagePageOptions struct {
	BeforeSeq *int64
	AfterSeq  *int64
	Limit     int
}

type MessagePage struct {
	Messages []Message
	HasMore  bool
}

type SendMessageResult struct {
	Message      Message
	Duplicate    bool
	Conversation Conversation
	Participants []User
}

type ReceiptUpdateResult struct {
	ConversationID   int64
	UserID           int64
	Username         string
	LastDeliveredSeq int64
	LastReadSeq      int64
	Changed          bool
	MemberIDs        []int64
}

// Store abstracts all persistence queries needed by the chat domain.
type Store interface {
	CreateUser(ctx context.Context, username, passwordHash, avatarURL string) (User, error)
	GetUserByUsername(ctx context.Context, username string) (UserWithHash, error)
	GetUserByID(ctx context.Context, userID int64) (User, error)
	UpdateUserAvatar(ctx context.Context, userID int64, avatarURL string) (User, error)
	SearchUsers(ctx context.Context, excludeUserID int64, term string, limit int) ([]User, error)

	ListConversations(ctx context.Context, userID int64) ([]Conversation, error)
	GetConversationDetail(ctx context.Context, conversationID, viewerUserID int64) (Conversation, error)
	FindOrCreateDirectConversation(ctx context.Context, userID, targetUserID int64) (Conversation, bool, error)
	CreateGroupConversation(ctx context.Context, name string, memberIDs []int64) (Conversation, error)
	AddGroupMember(ctx context.Context, conversationID, newUserID int64) error
	RemoveGroupMember(ctx context.Context, conversationID, targetUserID int64) error
	GetConversationWithMembers(ctx context.Context, conversationID int64) (Conversation, []User, error)
	CheckConversationMembership(ctx context.Context, conversationID, userID int64) (exists bool, isMember bool, err error)

	ListMessagesPage(ctx context.Context, conversationID int64, opts MessagePageOptions) (MessagePage, error)
	CreateMessage(ctx context.Context, conversationID, senderID int64, clientMsgID, content string) (Message, bool, error)
	UpdateReceipt(ctx context.Context, conversationID, userID int64, deliveredSeq, readSeq int64) (lastDelivered int64, lastRead int64, changed bool, err error)
	ListPeerUserIDs(ctx context.Context, userID int64) ([]int64, error)
}

// Service enforces chat domain rules: validation, membership, direct & group chats, messaging, and receipts.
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

// ValidateUUID checks canonical 36-char UUID syntax (8-4-4-4-12 hex digits) without external deps.
func ValidateUUID(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if len(trimmed) != 36 {
		return "", fmt.Errorf("%w: client_msg_id must be a valid UUID", ErrInvalidInput)
	}
	for i := 0; i < 36; i++ {
		ch := trimmed[i]
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return "", fmt.Errorf("%w: client_msg_id must be a valid UUID", ErrInvalidInput)
			}
		default:
			isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')
			if !isHex {
				return "", fmt.Errorf("%w: client_msg_id must be a valid UUID", ErrInvalidInput)
			}
		}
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
	return s.store.ListConversations(ctx, userID)
}

func (s *Service) OpenConversation(ctx context.Context, conversationID, userID int64) (Conversation, MessagePage, error) {
	if conversationID <= 0 {
		return Conversation{}, MessagePage{}, fmt.Errorf("%w: invalid conversation ID", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, userID); err != nil {
		return Conversation{}, MessagePage{}, err
	}
	conv, err := s.store.GetConversationDetail(ctx, conversationID, userID)
	if err != nil {
		return Conversation{}, MessagePage{}, err
	}
	page, err := s.store.ListMessagesPage(ctx, conversationID, MessagePageOptions{
		Limit: DefaultMessagePageLimit,
	})
	if err != nil {
		return Conversation{}, MessagePage{}, err
	}
	return conv, page, nil
}

func (s *Service) OpenOrCreateDirectConversation(ctx context.Context, userID, targetUserID int64) (Conversation, MessagePage, bool, error) {
	if targetUserID <= 0 {
		return Conversation{}, MessagePage{}, false, fmt.Errorf("%w: target_user_id is required", ErrInvalidInput)
	}
	if targetUserID == userID {
		return Conversation{}, MessagePage{}, false, fmt.Errorf("%w: cannot create a one-to-one conversation with yourself", ErrInvalidInput)
	}
	if _, err := s.store.GetUserByID(ctx, targetUserID); err != nil {
		return Conversation{}, MessagePage{}, false, err
	}
	baseConv, created, err := s.store.FindOrCreateDirectConversation(ctx, userID, targetUserID)
	if err != nil {
		return Conversation{}, MessagePage{}, false, err
	}
	conv, err := s.store.GetConversationDetail(ctx, baseConv.ID, userID)
	if err != nil {
		return Conversation{}, MessagePage{}, false, err
	}
	page, err := s.store.ListMessagesPage(ctx, conv.ID, MessagePageOptions{
		Limit: DefaultMessagePageLimit,
	})
	if err != nil {
		return Conversation{}, MessagePage{}, false, err
	}
	return conv, page, created, nil
}

func (s *Service) CreateGroupConversation(ctx context.Context, creatorID int64, rawName string, extraMemberIDs []int64) (Conversation, error) {
	name := strings.TrimSpace(rawName)
	nameLen := utf8.RuneCountInString(name)
	if nameLen < 1 || nameLen > 100 {
		return Conversation{}, fmt.Errorf("%w: group name must be between 1 and 100 characters", ErrInvalidInput)
	}

	seen := map[int64]struct{}{creatorID: {}}
	memberIDs := []int64{creatorID}
	for _, id := range extraMemberIDs {
		if id <= 0 {
			return Conversation{}, fmt.Errorf("%w: invalid member user ID", ErrInvalidInput)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		memberIDs = append(memberIDs, id)
	}
	if len(memberIDs) < 2 {
		return Conversation{}, fmt.Errorf("%w: group chat requires at least one other member", ErrInvalidInput)
	}

	for _, id := range memberIDs {
		if _, err := s.store.GetUserByID(ctx, id); err != nil {
			if errors.Is(err, ErrNotFound) {
				return Conversation{}, fmt.Errorf("%w: user %d not found", ErrNotFound, id)
			}
			return Conversation{}, err
		}
	}

	created, err := s.store.CreateGroupConversation(ctx, name, memberIDs)
	if err != nil {
		return Conversation{}, err
	}
	return s.store.GetConversationDetail(ctx, created.ID, creatorID)
}

func (s *Service) AddGroupMember(ctx context.Context, conversationID, actorUserID, newUserID int64, newUsername string) (Conversation, error) {
	if conversationID <= 0 {
		return Conversation{}, fmt.Errorf("%w: invalid conversation ID", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, actorUserID); err != nil {
		return Conversation{}, err
	}

	conv, err := s.store.GetConversationDetail(ctx, conversationID, actorUserID)
	if err != nil {
		return Conversation{}, err
	}
	if !conv.IsGroup {
		return Conversation{}, fmt.Errorf("%w: cannot add members to a direct conversation", ErrInvalidInput)
	}

	targetID := newUserID
	if targetID <= 0 && strings.TrimSpace(newUsername) != "" {
		u, lookupErr := s.store.GetUserByUsername(ctx, strings.TrimSpace(newUsername))
		if lookupErr != nil {
			if errors.Is(lookupErr, ErrNotFound) {
				return Conversation{}, fmt.Errorf("%w: user %q not found", ErrNotFound, strings.TrimSpace(newUsername))
			}
			return Conversation{}, lookupErr
		}
		targetID = u.ID
	}
	if targetID <= 0 {
		return Conversation{}, fmt.Errorf("%w: user_id or username is required", ErrInvalidInput)
	}
	if _, err := s.store.GetUserByID(ctx, targetID); err != nil {
		return Conversation{}, err
	}

	if err := s.store.AddGroupMember(ctx, conversationID, targetID); err != nil {
		return Conversation{}, err
	}
	return s.store.GetConversationDetail(ctx, conversationID, actorUserID)
}

func (s *Service) RemoveGroupMember(ctx context.Context, conversationID, actorUserID, targetUserID int64) (Conversation, error) {
	if conversationID <= 0 || targetUserID <= 0 {
		return Conversation{}, fmt.Errorf("%w: invalid conversation or user ID", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, actorUserID); err != nil {
		return Conversation{}, err
	}

	conv, err := s.store.GetConversationDetail(ctx, conversationID, actorUserID)
	if err != nil {
		return Conversation{}, err
	}
	if !conv.IsGroup {
		return Conversation{}, fmt.Errorf("%w: cannot remove members from a direct conversation", ErrInvalidInput)
	}

	targetInGroup := false
	for _, m := range conv.Members {
		if m.UserID == targetUserID {
			targetInGroup = true
			break
		}
	}
	if !targetInGroup {
		return Conversation{}, fmt.Errorf("%w: user is not a member of this group", ErrNotFound)
	}
	if len(conv.Members) <= 1 {
		return Conversation{}, fmt.Errorf("%w: cannot remove the last member of a group", ErrInvalidInput)
	}

	if err := s.store.RemoveGroupMember(ctx, conversationID, targetUserID); err != nil {
		return Conversation{}, err
	}
	return s.store.GetConversationDetail(ctx, conversationID, actorUserID)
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

func (s *Service) ListMessages(ctx context.Context, conversationID, userID int64, opts MessagePageOptions) (MessagePage, error) {
	if opts.BeforeSeq != nil && opts.AfterSeq != nil {
		return MessagePage{}, fmt.Errorf("%w: cannot specify both before and after cursors", ErrInvalidInput)
	}
	if opts.BeforeSeq != nil && *opts.BeforeSeq <= 0 {
		return MessagePage{}, fmt.Errorf("%w: before must be a positive integer", ErrInvalidInput)
	}
	if opts.AfterSeq != nil && *opts.AfterSeq < 0 {
		return MessagePage{}, fmt.Errorf("%w: after must be a non-negative integer", ErrInvalidInput)
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultMessagePageLimit
	}
	if opts.Limit < 1 || opts.Limit > MaxMessagePageLimit {
		return MessagePage{}, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidInput, MaxMessagePageLimit)
	}

	if err := s.ensureMembership(ctx, conversationID, userID); err != nil {
		return MessagePage{}, err
	}
	return s.store.ListMessagesPage(ctx, conversationID, opts)
}

func (s *Service) SendMessage(ctx context.Context, conversationID, senderID int64, rawClientMsgID, rawContent string, requireClientID bool) (SendMessageResult, error) {
	if conversationID <= 0 {
		return SendMessageResult{}, fmt.Errorf("%w: valid conversation_id is required", ErrInvalidInput)
	}

	var clientMsgID string
	if strings.TrimSpace(rawClientMsgID) != "" || requireClientID {
		validatedID, err := ValidateUUID(rawClientMsgID)
		if err != nil {
			return SendMessageResult{}, err
		}
		clientMsgID = validatedID
	}

	content := strings.TrimSpace(rawContent)
	if content == "" {
		return SendMessageResult{}, fmt.Errorf("%w: message content cannot be empty", ErrInvalidInput)
	}
	if utf8.RuneCountInString(content) > 4000 {
		return SendMessageResult{}, fmt.Errorf("%w: message content must be 4000 characters or fewer", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, senderID); err != nil {
		return SendMessageResult{}, err
	}

	msg, duplicate, err := s.store.CreateMessage(ctx, conversationID, senderID, clientMsgID, content)
	if err != nil {
		return SendMessageResult{}, err
	}
	conv, err := s.store.GetConversationDetail(ctx, conversationID, senderID)
	if err != nil {
		return SendMessageResult{}, err
	}
	participants := make([]User, 0, len(conv.Members))
	for _, m := range conv.Members {
		participants = append(participants, User{
			ID:        m.UserID,
			Username:  m.Username,
			AvatarURL: m.AvatarURL,
			CreatedAt: m.CreatedAt,
		})
	}
	return SendMessageResult{
		Message:      msg,
		Duplicate:    duplicate,
		Conversation: conv,
		Participants: participants,
	}, nil
}

// MarkReceipt advances a member's delivered and/or read seq watermarks monotonically.
func (s *Service) MarkReceipt(ctx context.Context, conversationID, userID, deliveredSeq, readSeq int64) (ReceiptUpdateResult, error) {
	if conversationID <= 0 {
		return ReceiptUpdateResult{}, fmt.Errorf("%w: valid conversation_id is required", ErrInvalidInput)
	}
	if deliveredSeq < 0 || readSeq < 0 {
		return ReceiptUpdateResult{}, fmt.Errorf("%w: receipt seq must be non-negative", ErrInvalidInput)
	}
	if deliveredSeq == 0 && readSeq == 0 {
		return ReceiptUpdateResult{}, fmt.Errorf("%w: seq must be > 0", ErrInvalidInput)
	}
	if readSeq > deliveredSeq {
		deliveredSeq = readSeq
	}

	if err := s.ensureMembership(ctx, conversationID, userID); err != nil {
		return ReceiptUpdateResult{}, err
	}

	actor, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return ReceiptUpdateResult{}, err
	}

	lastDeliv, lastRead, changed, err := s.store.UpdateReceipt(ctx, conversationID, userID, deliveredSeq, readSeq)
	if err != nil {
		return ReceiptUpdateResult{}, err
	}

	_, members, err := s.store.GetConversationWithMembers(ctx, conversationID)
	if err != nil {
		return ReceiptUpdateResult{}, err
	}
	memberIDs := make([]int64, 0, len(members))
	for _, m := range members {
		memberIDs = append(memberIDs, m.ID)
	}

	return ReceiptUpdateResult{
		ConversationID:   conversationID,
		UserID:           userID,
		Username:         actor.Username,
		LastDeliveredSeq: lastDeliv,
		LastReadSeq:      lastRead,
		Changed:          changed,
		MemberIDs:        memberIDs,
	}, nil
}

// ListPeerUserIDs returns distinct user IDs sharing any conversation with userID.
func (s *Service) ListPeerUserIDs(ctx context.Context, userID int64) ([]int64, error) {
	if userID <= 0 {
		return nil, nil
	}
	return s.store.ListPeerUserIDs(ctx, userID)
}

// TypingTargets verifies actorUserID belongs to conversationID and returns actor
// metadata plus all other member user IDs who should receive typing.updated.
func (s *Service) TypingTargets(ctx context.Context, conversationID, actorUserID int64) (User, []int64, error) {
	if conversationID <= 0 {
		return User{}, nil, fmt.Errorf("%w: valid conversation_id is required", ErrInvalidInput)
	}
	if err := s.ensureMembership(ctx, conversationID, actorUserID); err != nil {
		return User{}, nil, err
	}
	actor, err := s.store.GetUserByID(ctx, actorUserID)
	if err != nil {
		return User{}, nil, err
	}
	_, members, err := s.store.GetConversationWithMembers(ctx, conversationID)
	if err != nil {
		return User{}, nil, err
	}
	recipients := make([]int64, 0, len(members))
	for _, m := range members {
		if m.ID != actorUserID {
			recipients = append(recipients, m.ID)
		}
	}
	return actor, recipients, nil
}
