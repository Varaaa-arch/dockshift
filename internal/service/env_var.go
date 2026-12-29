package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"dockshift/internal/repository"
	"dockshift/internal/security"
)

var (
	ErrInvalidEnvVarID = errors.New(
		"environment variable ID is required",
	)
	ErrInvalidEnvVarKey = errors.New(
		"invalid environment variable key",
	)
	envVarKeyPattern = regexp.MustCompile(
		`^[A-Za-z_][A-Za-z0-9_]*$`,
	)
)

type EnvVarService struct {
	envVars   *repository.EnvVarRepository
	encryptor *security.Encryptor
}

func NewEnvVarService(
	envVars *repository.EnvVarRepository,
	encryptor *security.Encryptor,
) *EnvVarService {
	return &EnvVarService{
		envVars:   envVars,
		encryptor: encryptor,
	}
}

func (s *EnvVarService) Create(
	ctx context.Context,
	envVar repository.EnvVar,
	plaintext string,
) error {
	envVar.ID = strings.TrimSpace(envVar.ID)
	envVar.ProjectID = strings.TrimSpace(envVar.ProjectID)
	envVar.KeyName = strings.TrimSpace(envVar.KeyName)

	if envVar.ID == "" {
		return ErrInvalidEnvVarID
	}

	if envVar.ProjectID == "" {
		return ErrInvalidProjectID
	}

	if !envVarKeyPattern.MatchString(envVar.KeyName) {
		return ErrInvalidEnvVarKey
	}

	encrypted, err := s.encryptor.Encrypt(plaintext)
	if err != nil {
		return fmt.Errorf(
			"encrypt environment variable: %w", err,
		)
	}

	envVar.ValueEncrypted = encrypted

	if err := s.envVars.Create(ctx, envVar); err != nil {
		return fmt.Errorf("create environment variable: %w", err)
	}

	return nil
}

func (s *EnvVarService) FindByID(
	ctx context.Context,
	id string,
) (*repository.EnvVar, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, ErrInvalidEnvVarID
	}

	envVar, err := s.envVars.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find environment variable: %w", err)
	}

	return envVar, nil
}

func (s *EnvVarService) FindByProjectAndKey(
	ctx context.Context,
	projectID string,
	keyName string,
) (*repository.EnvVar, error) {
	projectID = strings.TrimSpace(projectID)
	keyName = strings.TrimSpace(keyName)

	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	if !envVarKeyPattern.MatchString(keyName) {
		return nil, ErrInvalidEnvVarKey
	}

	envVar, err := s.envVars.FindByProjectAndKey(
		ctx,
		projectID,
		keyName,
	)
	if err != nil {
		return nil, fmt.Errorf("find environment variable by key: %w", err)
	}

	return envVar, nil
}

func (s *EnvVarService) ListByProjectID(
	ctx context.Context,
	projectID string,
) ([]repository.EnvVar, error) {
	projectID = strings.TrimSpace(projectID)

	if projectID == "" {
		return nil, ErrInvalidProjectID
	}

	envVars, err := s.envVars.ListByProjectID(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("list environment variables: %w", err)
	}

	return envVars, nil
}

func (s *EnvVarService) Delete(
	ctx context.Context,
	id string,
) error {
	id = strings.TrimSpace(id)

	if id == "" {
		return ErrInvalidEnvVarID
	}

	if err := s.envVars.Delete(ctx, id); err != nil {
		return fmt.Errorf("delete environment variable: %w", err)
	}

	return nil
}
