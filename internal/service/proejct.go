package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"dockshift/internal/containerconfig"
	"dockshift/internal/repository"
)

var (
	ErrInvalidProjectID   = errors.New("project ID is required")
	ErrInvalidProjectName = errors.New("project name is required")
	ErrInvalidImageRepo   = errors.New("image repository is required")
	ErrInvalidPort        = errors.New("container port must be between 1 and 65535")
	ErrInvalidHealthcheck = errors.New("invalid healthcheck configuration")
)

type ProjectService struct {
	projects *repository.ProjectRepository
}

func NewProjectService(
	projects *repository.ProjectRepository,
) *ProjectService {
	return &ProjectService{projects: projects}
}

func (s *ProjectService) Create(
	ctx context.Context,
	project repository.Project,
) error {
	project.ID = strings.TrimSpace(project.ID)
	project.NodeID = strings.TrimSpace(project.NodeID)
	project.Name = strings.TrimSpace(project.Name)
	project.ImageRepo = strings.TrimSpace(project.ImageRepo)

	if project.ID == "" {
		return ErrInvalidProjectID
	}

	if project.NodeID == "" {
		return ErrInvalidNodeID
	}

	if project.Name == "" {
		return ErrInvalidProjectName
	}

	if project.ImageRepo == "" {
		return ErrInvalidImageRepo
	}

	if project.ContainerPort < 1 ||
		project.ContainerPort > 65535 {
		return ErrInvalidPort
	}

	if strings.TrimSpace(project.HealthcheckJSON) == "" {
		if project.HealthcheckTimeoutSec < 1 ||
			!strings.HasPrefix(project.HealthcheckPath, "/") {
			return ErrInvalidHealthcheck
		}
	}

	healthcheck, err := containerconfig.ResolveProjectHealthcheck(
		project.HealthcheckJSON,
		project.HealthcheckPath,
		project.HealthcheckTimeoutSec,
		project.ContainerPort,
	)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidHealthcheck, err)
	}
	healthcheckJSON, err := containerconfig.MarshalHealthcheckJSON(healthcheck)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidHealthcheck, err)
	}
	project.HealthcheckJSON = healthcheckJSON

	if err := containerconfig.ValidateImageRepo(project.ImageRepo); err != nil {
		return err
	}

	ports, err := containerconfig.ParsePortsJSON(project.PortsJSON)
	if err != nil {
		return err
	}
	portsJSON, err := containerconfig.MarshalPortsJSON(ports)
	if err != nil {
		return err
	}
	project.PortsJSON = portsJSON

	volumes, err := containerconfig.ParseVolumesJSON(project.VolumesJSON)
	if err != nil {
		return err
	}
	volumesJSON, err := containerconfig.MarshalVolumesJSON(volumes)
	if err != nil {
		return err
	}
	project.VolumesJSON = volumesJSON

	if err := containerconfig.ValidateLimits(
		project.CPULimitNano,
		project.MemoryLimitBytes,
	); err != nil {
		return err
	}

	if err := s.projects.Create(ctx, project); err != nil {
		return fmt.Errorf("create project: %w", err)
	}

	return nil
}

func (s *ProjectService) FindByID(
	ctx context.Context,
	id string,
) (*repository.Project, error) {
	id = strings.TrimSpace(id)

	if id == "" {
		return nil, ErrInvalidProjectID
	}

	project, err := s.projects.FindByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("find project: %w", err)
	}

	return project, nil
}

func (s *ProjectService) FindByName(
	ctx context.Context,
	name string,
) (*repository.Project, error) {
	name = strings.TrimSpace(name)

	if name == "" {
		return nil, ErrInvalidProjectName
	}

	project, err := s.projects.FindByName(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("find project by name: %w", err)
	}

	return project, nil
}

func (s *ProjectService) ListByNodeID(
	ctx context.Context,
	nodeID string,
) ([]repository.Project, error) {
	nodeID = strings.TrimSpace(nodeID)

	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	projects, err := s.projects.ListByNodeID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}

	return projects, nil
}
