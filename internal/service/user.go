package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"dockshift/internal/repository"
	"dockshift/internal/security"
)

var (
	ErrInvalidEmail        = errors.New("invalid email")
	ErrInvalidPasswordHash = errors.New("password hash is required")
	ErrInvalidUserRole     = errors.New("user role is required")
	ErrInvalidUserID       = errors.New("user ID is required")
	ErrInvalidCredentials  = errors.New("invalid email or password")

	dummyPasswordHash = mustDummyPasswordHash()
)

type UserService struct {
	users *repository.UserRepository
}

func NewUserService(
	users *repository.UserRepository,
) *UserService {
	return &UserService{users: users}
}

func (s *UserService) Create(
	ctx context.Context,
	user repository.User,
) error {
	user.ID = strings.TrimSpace(user.ID)
	user.Email = strings.ToLower(
		strings.TrimSpace(user.Email),
	)
	user.Role = strings.TrimSpace(user.Role)

	if user.ID == "" {
		return ErrInvalidUserID
	}

	address, err := mail.ParseAddress(user.Email)
	if err != nil || address.Address != user.Email {
		return ErrInvalidEmail
	}

	if user.PasswordHash == "" {
		return ErrInvalidPasswordHash
	}

	if user.Role == "" {
		return ErrInvalidUserRole
	}

	if err := s.users.Create(ctx, user); err != nil {
		return fmt.Errorf("create user: %w", err)
	}

	return nil
}

func (s *UserService) FindByID(
	ctx context.Context,
	id string,
) (*repository.User, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, ErrInvalidUserID
	}

	user, err := s.users.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find user by ID: %w", err)
	}

	return user, nil
}

func (s *UserService) FindByEmail(
	ctx context.Context,
	email string,
) (*repository.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))

	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email {
		return nil, ErrInvalidEmail
	}

	user, err := s.users.FindByEmail(ctx, email)
	if err != nil {
		return nil, fmt.Errorf("find user by email: %w", err)
	}

	return user, nil
}

func (s *UserService) Authenticate(
	ctx context.Context,
	email string,
	password string,
) (*repository.User, error) {
	user, err := s.FindByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) ||
			errors.Is(err, ErrInvalidEmail) {
			_ = security.VerifyPassword(dummyPasswordHash, password)
			return nil, ErrInvalidCredentials
		}

		return nil, fmt.Errorf("authenticate user: %w", err)
	}

	if err := security.VerifyPassword(
		user.PasswordHash,
		password,
	); err != nil {
		return nil, ErrInvalidCredentials
	}

	return user, nil
}

func (s *UserService) SeedAdmin(
	ctx context.Context,
	email string,
	password string,
) error {
	email = strings.ToLower(strings.TrimSpace(email))

	if password == "" {
		return errors.New("admin password is required")
	}

	user, err := s.FindByEmail(ctx, email)

	if err == nil {
		if user.Role != "ADMIN" {
			return errors.New("seed email belongs to a non-admin user")
		}

		return nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check existing admin: %w", err)
	}

	hash, err := security.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash admin password: %w", err)
	}

	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return fmt.Errorf("generate admin ID: %w", err)
	}

	admin := repository.User{
		ID:           hex.EncodeToString(idBytes),
		Email:        email,
		PasswordHash: hash,
		Role:         "ADMIN",
	}

	if err := s.Create(ctx, admin); err != nil {
		return fmt.Errorf("seed admin: %w", err)
	}

	return nil
}

func mustDummyPasswordHash() string {
	hash, err := security.HashPassword(
		"dockshift-dummy-password",
	)
	if err != nil {
		panic(err)
	}

	return hash
}
