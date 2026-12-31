package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"dockshift/internal/deployment"
	"dockshift/internal/repository"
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

// AgentTaskService coordinates polling, lease renewal, fencing, and
// recovery of persistent agent tasks.
type AgentTaskService struct {
	tasks         *repository.AgentTaskRepository
	deployments   *repository.DeploymentRepository
	projects      *repository.ProjectRepository
	now           func() time.Time
	leaseDuration time.Duration
}

// AgentTaskAssignment is the workload returned to an agent after a
// successful claim. It intentionally carries no environment variables.
type AgentTaskAssignment struct {
	TaskID         string
	DeploymentID   string
	ProjectID      string
	Kind           deployment.Kind
	ImageTag       string
	Attempt        int
	LeaseToken     string
	LeaseExpiresAt string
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

			assignment = &AgentTaskAssignment{
				TaskID:         claimed.ID,
				DeploymentID:   claimed.DeploymentID,
				ProjectID:      project.ID,
				Kind:           deploymentRecord.Kind,
				ImageTag:       deploymentRecord.ImageTag,
				Attempt:        claimed.Attempt,
				LeaseToken:     claimed.LeaseToken.String,
				LeaseExpiresAt: claimed.LeaseExpiresAt.String,
			}

			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return assignment, nil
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
