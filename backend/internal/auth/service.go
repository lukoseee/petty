// Package auth implements email/password accounts and cookie sessions.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"unicloud/internal/db/dbq"
)

var (
	ErrEmailTaken         = errors.New("auth: email already registered")
	ErrInvalidCredentials = errors.New("auth: invalid email or password")
	ErrInvalidInput       = errors.New("auth: invalid input")
	ErrNoSession          = errors.New("auth: no valid session")
)

const (
	MinPasswordLen = 8
	MaxPasswordLen = 256
)

// User is the authenticated principal.
type User struct {
	ID        uuid.UUID
	Email     string
	CreatedAt time.Time
}

// Session is a newly issued session. Token goes in the cookie; only its hash is stored.
type Session struct {
	Token     string
	ExpiresAt time.Time
}

type Service struct {
	q   *dbq.Queries
	ttl time.Duration
	now func() time.Time
	// dummyHash is verified against when the email is unknown, so login
	// timing does not reveal which emails are registered.
	dummyHash string
}

func NewService(q *dbq.Queries, sessionTTL time.Duration) (*Service, error) {
	dummy, err := HashPassword("dummy-password-for-timing")
	if err != nil {
		return nil, err
	}
	return &Service{q: q, ttl: sessionTTL, now: time.Now, dummyHash: dummy}, nil
}

// Register creates a user and logs them in.
func (s *Service) Register(ctx context.Context, email, password string) (User, Session, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return User{}, Session{}, err
	}
	if n := len(password); n < MinPasswordLen || n > MaxPasswordLen {
		return User{}, Session{}, fmt.Errorf("%w: password must be %d-%d characters", ErrInvalidInput, MinPasswordLen, MaxPasswordLen)
	}
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, Session{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return User{}, Session{}, err
	}
	row, err := s.q.CreateUser(ctx, dbq.CreateUserParams{ID: id, Email: email, PasswordHash: hash})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return User{}, Session{}, ErrEmailTaken
		}
		return User{}, Session{}, err
	}
	sess, err := s.newSession(ctx, row.ID)
	if err != nil {
		return User{}, Session{}, err
	}
	return toUser(row), sess, nil
}

// Login verifies credentials and issues a session.
func (s *Service) Login(ctx context.Context, email, password string) (User, Session, error) {
	row, err := s.q.GetUserByEmail(ctx, strings.TrimSpace(email))
	if errors.Is(err, pgx.ErrNoRows) {
		_, _ = VerifyPassword(s.dummyHash, password)
		return User{}, Session{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, Session{}, err
	}
	ok, err := VerifyPassword(row.PasswordHash, password)
	if err != nil {
		return User{}, Session{}, err
	}
	if !ok {
		return User{}, Session{}, ErrInvalidCredentials
	}
	sess, err := s.newSession(ctx, row.ID)
	if err != nil {
		return User{}, Session{}, err
	}
	return toUser(row), sess, nil
}

// Authenticate resolves a session token to its user.
func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	if token == "" {
		return User{}, ErrNoSession
	}
	row, err := s.q.GetSessionUser(ctx, hashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNoSession
	}
	if err != nil {
		return User{}, err
	}
	return toUser(row), nil
}

// Logout deletes the session (no-op if it does not exist).
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return s.q.DeleteSession(ctx, hashToken(token))
}

// PurgeExpired removes expired sessions.
func (s *Service) PurgeExpired(ctx context.Context) (int64, error) {
	return s.q.DeleteExpiredSessions(ctx)
}

func (s *Service) newSession(ctx context.Context, userID uuid.UUID) (Session, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := s.now().Add(s.ttl)
	if err := s.q.CreateSession(ctx, dbq.CreateSessionParams{ID: hashToken(token), UserID: userID, ExpiresAt: expires}); err != nil {
		return Session{}, err
	}
	return Session{Token: token, ExpiresAt: expires}, nil
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func normalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 {
		return "", fmt.Errorf("%w: invalid email address", ErrInvalidInput)
	}
	return email, nil
}

func toUser(u dbq.User) User {
	return User{ID: u.ID, Email: u.Email, CreatedAt: u.CreatedAt}
}

type ctxKey struct{}

// WithUser stores the authenticated user in the context.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}

// UserFrom returns the authenticated user. ok is false for public endpoints.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKey{}).(User)
	return u, ok
}
