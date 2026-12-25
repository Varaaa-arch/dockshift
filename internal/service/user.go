package service

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"dockshift/internal/repository"
)

var (
	ErrInvalidEmail        = errors.New("invalid email")
	ErrInvalidPasswordHash = errors.New("password hash is required")
	ErrInvalidUserRole     = errors.New("user role is required")
	ErrInvalidUserID       = errors.New("user ID is required")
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
