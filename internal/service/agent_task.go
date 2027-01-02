package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/security"
	"dockshift/internal/task"
)

var ErrAgentTaskServiceNotConfigured = errors.New(
	"agent task repositories are not configured",
)

type AgentTaskServiceOption func(*AgentTaskService)

// WithAgentTaskClock overrides the service clock, primarily for
// deterministic lease expiry and renewal tests.
func WithAgentTaskClock(now func() time.Time) AgentTaskServiceOption {
	return func(s *AgentTaskService) {
		if now != nil {
			s.now = now
		}
	}
}

// WithAgentTaskLeaseDuration overrides the default two-minute lease.
func WithAgentTaskLeaseDuration(
	duration time.Duration,
) AgentTaskServiceOption {
	return func(s *AgentTaskService) {
		if duration > 0 {
			s.leaseDuration = duration
		}
	}
}

// WithAgentTaskEnvConfig enables claim-time environment variable loading
// and decryption for polled deployment tasks. Production callers should
// wire both the repository and the server encryptor. When this option is
// omitted, polled tasks carry no environment variables.
func WithAgentTaskEnvConfig(
	envVars *repository.EnvVarRepository,
	encryptor *security.Encryptor,
) AgentTaskServiceOption {
	return func(s *AgentTaskService) {
		s.envVars = envVars
		s.encryptor = encryptor
	}
}

// AgentTaskService coordinates polling, lease renewal, fencing, and
// recovery of persistent agent tasks.
type AgentTaskService struct {
	tasks         *repository.AgentTaskRepository
	deployments   *repository.DeploymentRepository
	projects      *repository.ProjectRepository
	envVars       *repository.EnvVarRepository
	encryptor     *security.Encryptor
	now           func() time.Time
	leaseDuration time.Duration
}

// AgentTaskAssignment is the workload returned to an agent after a
// successful claim. Config contains the validated, translated project
// container configuration, including claim-time decrypted environment
// values; callers must treat it as secret material and never log it.
type AgentTaskAssignment struct {
	TaskID                 string
	DeploymentID           string
	ProjectID              string
	Kind                   deployment.Kind
	ImageTag               string
	Attempt                int
	LeaseToken             string
	LeaseExpiresAt         string
	DeploymentState        deployment.State
	DeploymentStateVersion uint64
	Config                 containerconfig.Config
}

func NewAgentTaskService(
	tasks *repository.AgentTaskRepository,
	deployments *repository.DeploymentRepository,
	projects *repository.ProjectRepository,
	options ...AgentTaskServiceOption,
) *AgentTaskService {
	service := &AgentTaskService{
		tasks:         tasks,
		deployments:   deployments,
		projects:      projects,
		now:           time.Now,
		leaseDuration: task.DefaultLeaseDuration,
	}

	for _, option := range options {
		if option != nil {
			option(service)
		}
	}

	return service
}

func (s *AgentTaskService) configured() bool {
	return s != nil &&
		s.tasks != nil &&
		s.deployments != nil &&
		s.projects != nil &&
		s.now != nil
}

// RecoverExpiredLeases recovers every expired lease. Tasks with remaining
// attempts return to pending; exhausted tasks and their in-progress
// deployments are failed atomically.
func (s *AgentTaskService) RecoverExpiredLeases(
	ctx context.Context,
) (*repository.RecoveryResult, error) {
	if s == nil || s.tasks == nil || s.now == nil {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	return s.tasks.RecoverExpiredLeases(ctx, s.now().UTC())
}

// Poll atomically recovers expired leases and attempts to claim the
// oldest pending task belonging to nodeID. A nil assignment with nil
// error means the node has no claimable task (HTTP 204).
func (s *AgentTaskService) Poll(
	ctx context.Context,
	nodeID string,
) (*AgentTaskAssignment, error) {
	if !s.configured() {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	now := s.now().UTC()
	var assignment *AgentTaskAssignment

	err := s.tasks.WithTransaction(
		ctx,
		func(tx *sql.Tx) error {
			taskTx := s.tasks.WithTx(tx)

			claimed, err := taskTx.ClaimNext(
				ctx,
				nodeID,
				now,
				s.leaseDuration,
			)
			if errors.Is(err, repository.ErrNoTaskAvailable) ||
				errors.Is(err, repository.ErrTaskAlreadyLeased) {
				return nil
			}
			if err != nil {
				return err
			}

			deploymentRecord, err := s.deployments.
				WithTx(tx).
				FindByID(ctx, claimed.DeploymentID)
			if err != nil {
				return err
			}

			project, err := s.projects.
				WithTx(tx).
				FindByID(ctx, deploymentRecord.ProjectID)
			if err != nil {
				return err
			}

			if !claimed.LeaseToken.Valid ||
				claimed.LeaseToken.String == "" {
				return fmt.Errorf(
					"claimed task %q is missing lease token",
					claimed.ID,
				)
			}

			config, err := s.buildTaskConfig(
				ctx,
				tx,
				project,
				deploymentRecord.ID,
				deploymentRecord.ImageTag,
			)
			if err != nil {
				return err
			}

			assignment = &AgentTaskAssignment{
				TaskID:                 claimed.ID,
				DeploymentID:           claimed.DeploymentID,
				ProjectID:              project.ID,
				Kind:                   deploymentRecord.Kind,
				ImageTag:               deploymentRecord.ImageTag,
				Attempt:                claimed.Attempt,
				LeaseToken:             claimed.LeaseToken.String,
				LeaseExpiresAt:         claimed.LeaseExpiresAt.String,
				DeploymentState:        deploymentRecord.State,
				DeploymentStateVersion: deploymentRecord.StateVersion,
				Config:                 config,
			}

			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return assignment, nil
}

func (s *AgentTaskService) buildTaskConfig(
	ctx context.Context,
	tx *sql.Tx,
	project *repository.Project,
	deploymentID string,
	imageTag string,
) (containerconfig.Config, error) {
	ports, err := containerconfig.ParsePortsJSON(project.PortsJSON)
	if err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"project %q ports configuration: %w",
			project.ID,
			err,
		)
	}
	ports, err = containerconfig.EffectivePorts(ports, project.ContainerPort)
	if err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"project %q ports configuration: %w",
			project.ID,
			err,
		)
	}

	volumes, err := containerconfig.ParseVolumesJSON(project.VolumesJSON)
	if err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"project %q volumes configuration: %w",
			project.ID,
			err,
		)
	}

	healthcheck, err := containerconfig.ResolveProjectHealthcheck(
		project.HealthcheckJSON,
		project.HealthcheckPath,
		project.HealthcheckTimeoutSec,
		project.ContainerPort,
	)
	if err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"project %q healthcheck configuration: %w",
			project.ID,
			err,
		)
	}

	if (s.envVars == nil) != (s.encryptor == nil) {
		return containerconfig.Config{}, errors.New(
			"agent task environment configuration is incomplete",
		)
	}

	env := make([]containerconfig.EnvVar, 0)
	if s.envVars != nil && s.encryptor != nil {
		records, err := s.envVars.WithTx(tx).ListByProjectID(
			ctx,
			project.ID,
		)
		if err != nil {
			return containerconfig.Config{}, fmt.Errorf(
				"list environment variables for project %q: %w",
				project.ID,
				err,
			)
		}
		env = make([]containerconfig.EnvVar, 0, len(records))
		for _, record := range records {
			value, err := s.encryptor.Decrypt(record.ValueEncrypted)
			if err != nil {
				return containerconfig.Config{}, fmt.Errorf(
					"decrypt environment variable %q: %w",
					record.KeyName,
					err,
				)
			}
			env = append(env, containerconfig.EnvVar{
				Key:   record.KeyName,
				Value: value,
			})
		}
	}

	config := containerconfig.Config{
		ImageRepo:        project.ImageRepo,
		Env:              env,
		Ports:            ports,
		Volumes:          volumes,
		CPULimitNano:     project.CPULimitNano,
		MemoryLimitBytes: project.MemoryLimitBytes,
		Healthcheck:      healthcheck,
	}
	if err := containerconfig.ValidateConfig(config); err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"project %q container configuration: %w",
			project.ID,
			err,
		)
	}
	if _, err := containerconfig.ComposeImage(
		config.ImageRepo,
		imageTag,
	); err != nil {
		return containerconfig.Config{}, fmt.Errorf(
			"deployment image configuration: %w",
			err,
		)
	}
	if err := containerconfig.ValidateIdentityFields(
		project.ID,
		deploymentID,
	); err != nil {
		return containerconfig.Config{}, err
	}

	return config, nil
}

// Renew extends a node's active lease and returns the updated task.
func (s *AgentTaskService) Renew(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
) (*repository.AgentTask, error) {
	if s == nil || s.tasks == nil || s.now == nil {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	return s.tasks.RenewLease(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		s.now().UTC(),
		s.leaseDuration,
	)
}

// ValidateLease runs fencing validation without mutating the lease.
func (s *AgentTaskService) ValidateLease(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
) (*repository.AgentTask, error) {
	if s == nil || s.tasks == nil || s.now == nil {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	return s.tasks.ValidateLease(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		s.now().UTC(),
	)
}

// Complete finishes a validly leased task. It is an internal Phase 3.5
// API (not exposed over HTTP; reserved for Phase 3.6 agent reporting)
// and requires the deployment to already be active.
func (s *AgentTaskService) Complete(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
) (*repository.AgentTask, error) {
	if s == nil || s.tasks == nil || s.now == nil {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	return s.tasks.Complete(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		s.now().UTC(),
	)
}

// Fail marks a validly leased task as failed and atomically transitions
// its in-progress deployment to failed according to the Phase 3.3 state
// machine. It is an internal Phase 3.5 API and is not exposed over HTTP;
// it is reserved for Phase 3.6 agent reporting.
func (s *AgentTaskService) Fail(
	ctx context.Context,
	taskID string,
	nodeID string,
	leaseToken string,
) (*repository.AgentTask, error) {
	if s == nil || s.tasks == nil || s.now == nil {
		return nil, ErrAgentTaskServiceNotConfigured
	}

	return s.tasks.Fail(
		ctx,
		taskID,
		nodeID,
		leaseToken,
		s.now().UTC(),
	)
}
