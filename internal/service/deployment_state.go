package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/task"
)

const (
	// MaxDeploymentErrorMessageBytes bounds the optional failed-state
	// error_message in bytes.
	MaxDeploymentErrorMessageBytes = 1024

	deploymentStateTimestampLayout  = "2006-01-02 15:04:05"
	defaultDeploymentFailureMessage = "agent reported deployment failure"
)

var (
	ErrDeploymentStateServiceNotConfigured = errors.New(
		"deployment state reporting repositories are not configured",
	)
	ErrInvalidDeploymentStateReport = errors.New(
		"invalid deployment state report",
	)
	ErrDeploymentReportConflict = errors.New(
		"deployment state report conflict",
	)
	ErrDeploymentCutover = errors.New(
		"deployment cutover is not valid",
	)
	ErrRollbackCutover = errors.New(
		"rollback deployment cutover is not valid",
	)
)

// InvalidDeploymentStateReportError identifies malformed report input.
// Its message never includes lease tokens or other credential values.
type InvalidDeploymentStateReportError struct {
	Field  string
	Reason string
}

func (e *InvalidDeploymentStateReportError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf(
			"%s: %s",
			ErrInvalidDeploymentStateReport,
			e.Reason,
		)
	}

	return fmt.Sprintf(
		"%s: %s: %s",
		ErrInvalidDeploymentStateReport,
		e.Field,
		e.Reason,
	)
}

func (e *InvalidDeploymentStateReportError) Unwrap() error {
	return ErrInvalidDeploymentStateReport
}

// DeploymentStateReportConflictError identifies a report that does not
// match the persisted event receipt for the same deployment version.
type DeploymentStateReportConflictError struct {
	DeploymentID string
	TaskID       string
	Reason       string
}

func (e *DeploymentStateReportConflictError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf(
			"%s: %s",
			ErrDeploymentReportConflict,
			e.Reason,
		)
	}

	return ErrDeploymentReportConflict.Error()
}

func (e *DeploymentStateReportConflictError) Unwrap() error {
	return ErrDeploymentReportConflict
}

// DeploymentCutoverError identifies an invalid normal deployment
// cutover source or relationship.
type DeploymentCutoverError struct {
	DeploymentID       string
	SourceDeploymentID string
	Reason             string
}

func (e *DeploymentCutoverError) Error() string {
	if e.Reason == "" {
		return ErrDeploymentCutover.Error()
	}

	return fmt.Sprintf("%s: %s", ErrDeploymentCutover, e.Reason)
}

func (e *DeploymentCutoverError) Unwrap() error {
	return ErrDeploymentCutover
}

// RollbackCutoverError identifies an invalid rollback cutover source.
type RollbackCutoverError struct {
	DeploymentID       string
	SourceDeploymentID string
	Reason             string
}

func (e *RollbackCutoverError) Error() string {
	if e.Reason == "" {
		return ErrRollbackCutover.Error()
	}

	return fmt.Sprintf("%s: %s", ErrRollbackCutover, e.Reason)
}

func (e *RollbackCutoverError) Unwrap() error {
	return ErrRollbackCutover
}

type DeploymentStateServiceOption func(*DeploymentStateService)

// WithDeploymentStateClock overrides the service clock, primarily for
// deterministic expiry, timestamp, and replay tests.
func WithDeploymentStateClock(
	now func() time.Time,
) DeploymentStateServiceOption {
	return func(s *DeploymentStateService) {
		if now != nil {
			s.now = now
		}
	}
}

// WithDeploymentStateLeaseDuration overrides the lease extension used
// when an in-progress state report is accepted.
func WithDeploymentStateLeaseDuration(
	duration time.Duration,
) DeploymentStateServiceOption {
	return func(s *DeploymentStateService) {
		if duration > 0 {
			s.leaseDuration = duration
		}
	}
}

// DeploymentStateService coordinates lease-fenced deployment state
// reporting, deployment events, active pointer cutover, rollback
// cutover, and task completion/failure inside one transaction.
type DeploymentStateService struct {
	events        *repository.DeploymentEventRepository
	deployments   *repository.DeploymentRepository
	tasks         *repository.AgentTaskRepository
	projects      *repository.ProjectRepository
	now           func() time.Time
	leaseDuration time.Duration
}

func NewDeploymentStateService(
	events *repository.DeploymentEventRepository,
	deployments *repository.DeploymentRepository,
	tasks *repository.AgentTaskRepository,
	projects *repository.ProjectRepository,
	options ...DeploymentStateServiceOption,
) *DeploymentStateService {
	service := &DeploymentStateService{
		events:        events,
		deployments:   deployments,
		tasks:         tasks,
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

func (s *DeploymentStateService) configured() bool {
	return s != nil &&
		s.events != nil &&
		s.deployments != nil &&
		s.tasks != nil &&
		s.projects != nil &&
		s.now != nil
}

// DeploymentStateReportInput is a lease-fenced agent state report.
type DeploymentStateReportInput struct {
	DeploymentID    string
	TaskID          string
	NodeID          string
	LeaseToken      string
	State           deployment.State
	ExpectedVersion uint64
	ErrorMessage    string
	// ContainerID and ContainerName optionally report the resulting
	// Docker container identity after a successful container start. They
	// are accepted only while the deployment is in the starting state.
	ContainerID   string
	ContainerName string
}

// DeploymentStateResult is returned for both newly applied reports and
// idempotent replays. Replay is true when the same report was already
// applied; in that case no state version or event was added.
type DeploymentStateResult struct {
	DeploymentID  string
	TaskID        string
	State         deployment.State
	StateVersion  uint64
	Changed       bool
	Replay        bool
	ContainerID   string
	ContainerName string
}

// ReportState validates the authenticated node's task lease, applies an
// agent-permitted deployment transition using the shared deployment
// state machine, and atomically persists the deployment update, event,
// active pointer update, rollback cutover, and task completion/failure.
func (s *DeploymentStateService) ReportState(
	ctx context.Context,
	input DeploymentStateReportInput,
) (*DeploymentStateResult, error) {
	if !s.configured() {
		return nil, ErrDeploymentStateServiceNotConfigured
	}

	deploymentID := strings.TrimSpace(input.DeploymentID)
	if deploymentID == "" {
		return nil, &InvalidDeploymentStateReportError{
			Field:  "deployment_id",
			Reason: "is required",
		}
	}

	taskID := strings.TrimSpace(input.TaskID)
	if taskID == "" {
		return nil, &InvalidDeploymentStateReportError{
			Field:  "task_id",
			Reason: "is required",
		}
	}

	nodeID := strings.TrimSpace(input.NodeID)
	if nodeID == "" {
		return nil, ErrInvalidNodeID
	}

	if strings.TrimSpace(input.LeaseToken) == "" {
		return nil, &InvalidDeploymentStateReportError{
			Field:  "lease_token",
			Reason: "is required",
		}
	}

	if input.ExpectedVersion > uint64(math.MaxInt64-1) {
		return nil, &InvalidDeploymentStateReportError{
			Field:  "expected_version",
			Reason: "is too large",
		}
	}

	parsedState, err := deployment.ParseState(string(input.State))
	if err != nil {
		return nil, err
	}

	effectiveErrorMessage, err := normalizeDeploymentErrorMessage(
		parsedState,
		input.ErrorMessage,
	)
	if err != nil {
		return nil, err
	}

	containerID := strings.TrimSpace(input.ContainerID)
	containerName := strings.TrimSpace(input.ContainerName)
	hasContainerIdentity := containerID != "" || containerName != ""
	if hasContainerIdentity {
		if parsedState != deployment.StateStarting {
			return nil, &InvalidDeploymentStateReportError{
				Field:  "container_id",
				Reason: "is only valid when reporting the starting state",
			}
		}
		if containerID == "" {
			return nil, &InvalidDeploymentStateReportError{
				Field:  "container_id",
				Reason: "is required when container_name is set",
			}
		}
		if containerName == "" {
			return nil, &InvalidDeploymentStateReportError{
				Field:  "container_name",
				Reason: "is required when container_id is set",
			}
		}
	}

	now := s.now().UTC()
	nowString := formatDeploymentStateTimestamp(now)
	leaseTokenHash := hashLeaseToken(input.LeaseToken)

	var result *DeploymentStateResult

	err = s.events.WithTransaction(
		ctx,
		func(tx *sql.Tx) error {
			eventsTx := s.events.WithTx(tx)
			deploymentsTx := s.deployments.WithTx(tx)
			tasksTx := s.tasks.WithTx(tx)
			projectsTx := s.projects.WithTx(tx)

			taskRecord, err := tasksTx.FindByID(ctx, taskID)
			if err != nil {
				return err
			}

			if taskRecord.DeploymentID != deploymentID {
				return &repository.InvalidLeaseError{
					TaskID: taskID,
					NodeID: nodeID,
					Reason: "task does not belong to deployment",
				}
			}

			if taskRecord.NodeID != nodeID {
				return &repository.InvalidLeaseError{
					TaskID: taskID,
					NodeID: nodeID,
					Reason: "lease does not belong to authenticated node",
				}
			}

			deploymentRecord, err := deploymentsTx.FindByID(
				ctx,
				deploymentID,
			)
			if errors.Is(err, sql.ErrNoRows) {
				return &repository.DeploymentNotFoundError{
					ID: deploymentID,
				}
			}
			if err != nil {
				return err
			}

			project, err := projectsTx.FindByID(
				ctx,
				deploymentRecord.ProjectID,
			)
			if errors.Is(err, sql.ErrNoRows) {
				return &repository.ProjectNotFoundError{
					ID: deploymentRecord.ProjectID,
				}
			}
			if err != nil {
				return err
			}

			if project.NodeID != nodeID {
				return &repository.InvalidLeaseError{
					TaskID: taskID,
					NodeID: nodeID,
					Reason: "deployment does not belong to authenticated node",
				}
			}

			if hasContainerIdentity {
				if err := containerconfig.ValidateReportedContainerIdentity(
					project.ID,
					deploymentRecord.ID,
					containerID,
					containerName,
				); err != nil {
					return asInvalidDeploymentStateReportError(err)
				}

				existingID := nullStringValue(deploymentRecord.ContainerID)
				existingName := nullStringValue(deploymentRecord.ContainerName)
				if existingID != "" && existingID != containerID {
					return &DeploymentStateReportConflictError{
						DeploymentID: deploymentID,
						TaskID:       taskID,
						Reason:       "container_id differs from persisted container identity",
					}
				}
				if existingName != "" && existingName != containerName {
					return &DeploymentStateReportConflictError{
						DeploymentID: deploymentID,
						TaskID:       taskID,
						Reason:       "container_name differs from persisted container identity",
					}
				}
			}

			if err := validateAgentReportState(
				deploymentRecord.State,
				parsedState,
			); err != nil {
				return err
			}

			// Replay detection happens before current-lease validation
			// because active/failed reports clear the task lease. The
			// persisted event receipt includes the lease token hash so
			// a stale or wrong token cannot replay a terminal report.
			// A replay returns only the stored receipt and never renews
			// the lease; agents that still need a lease must call renew.
			expectedEventVersion := input.ExpectedVersion + 1

			event, err := eventsTx.FindByDeploymentAndVersion(
				ctx,
				deploymentID,
				expectedEventVersion,
			)
			switch {
			case err == nil:
				replayed, err := resolveDeploymentReportReplay(
					event,
					deploymentRecord,
					taskID,
					nodeID,
					parsedState,
					leaseTokenHash,
					effectiveErrorMessage,
				)
				if err != nil {
					return err
				}

				replayed.ContainerID = nullStringValue(deploymentRecord.ContainerID)
				replayed.ContainerName = nullStringValue(deploymentRecord.ContainerName)
				result = replayed

				return nil
			case errors.Is(
				err,
				repository.ErrDeploymentEventNotFound,
			):
				// No event for this version; continue normally.
			default:
				return err
			}

			if _, err := tasksTx.ValidateLease(
				ctx,
				taskID,
				nodeID,
				input.LeaseToken,
				now,
			); err != nil {
				return err
			}

			errorMessageForDeployment := ""
			errorMessageForEvent := sql.NullString{}
			if parsedState == deployment.StateFailed {
				errorMessageForDeployment = effectiveErrorMessage
				errorMessageForEvent = sql.NullString{
					String: effectiveErrorMessage,
					Valid:  true,
				}
			}

			updated, transition, err := deploymentsTx.
				ApplyStateTransition(
					ctx,
					repository.DeploymentTransitionParams{
						ID:              deploymentID,
						NextState:       parsedState,
						Source:          deployment.SourceAgent,
						ExpectedVersion: input.ExpectedVersion,
						OccurredAt:      nowString,
						ErrorMessage:    errorMessageForDeployment,
						ContainerID:     containerID,
						ContainerName:   containerName,
					},
				)
			if err != nil {
				return err
			}

			if !transition.Changed {
				if err := applySameStateReportEffectsTx(
					ctx,
					tasksTx,
					parsedState,
					taskID,
					nodeID,
					input.LeaseToken,
					now,
					s.leaseDuration,
				); err != nil {
					return err
				}

				result = &DeploymentStateResult{
					DeploymentID:  updated.ID,
					TaskID:        taskID,
					State:         updated.State,
					StateVersion:  updated.StateVersion,
					ContainerID:   nullStringValue(updated.ContainerID),
					ContainerName: nullStringValue(updated.ContainerName),
				}

				return nil
			}

			if _, err := eventsTx.Create(
				ctx,
				repository.DeploymentEvent{
					DeploymentID:   updated.ID,
					TaskID:         taskID,
					NodeID:         nodeID,
					FromState:      transition.From,
					ToState:        transition.State,
					StateVersion:   transition.Version,
					LeaseTokenHash: leaseTokenHash,
					ErrorMessage:   errorMessageForEvent,
					CreatedAt:      nowString,
				},
			); err != nil {
				return err
			}

			switch parsedState {
			case deployment.StatePulling,
				deployment.StateStarting,
				deployment.StateHealthcheck:
				if _, err := tasksTx.RenewLease(
					ctx,
					taskID,
					nodeID,
					input.LeaseToken,
					now,
					s.leaseDuration,
				); err != nil {
					return err
				}

			case deployment.StateFailed:
				if _, err := tasksTx.Fail(
					ctx,
					taskID,
					nodeID,
					input.LeaseToken,
					now,
				); err != nil {
					return err
				}

			case deployment.StateHealthy:
				// Healthy is a final health-check result: the new
				// container passed readiness checks but has NOT been
				// activated/cut over to production traffic. The task is
				// completed to avoid orphan leases; cutover remains a
				// later phase.
				if _, err := tasksTx.Complete(
					ctx,
					taskID,
					nodeID,
					input.LeaseToken,
					now,
				); err != nil {
					return err
				}

			case deployment.StateActive:
				if err := applyActiveCutoverTx(
					ctx,
					deploymentsTx,
					projectsTx,
					eventsTx,
					updated,
					taskID,
					nodeID,
					leaseTokenHash,
					nowString,
				); err != nil {
					return err
				}

				if _, err := tasksTx.Complete(
					ctx,
					taskID,
					nodeID,
					input.LeaseToken,
					now,
				); err != nil {
					return err
				}

			default:
				return fmt.Errorf(
					"unsupported agent deployment state %q",
					parsedState,
				)
			}

			result = &DeploymentStateResult{
				DeploymentID:  updated.ID,
				TaskID:        taskID,
				State:         updated.State,
				StateVersion:  updated.StateVersion,
				Changed:       true,
				ContainerID:   nullStringValue(updated.ContainerID),
				ContainerName: nullStringValue(updated.ContainerName),
			}

			return nil
		},
	)
	if err != nil {
		return nil, err
	}

	return result, nil
}

func nullStringValue(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return strings.TrimSpace(value.String)
}

func asInvalidDeploymentStateReportError(err error) error {
	var validationErr *containerconfig.ValidationError
	if errors.As(err, &validationErr) {
		return &InvalidDeploymentStateReportError{
			Field:  validationErr.Field,
			Reason: validationErr.Reason,
		}
	}
	return err
}

func validateAgentReportState(
	current deployment.State,
	requested deployment.State,
) error {
	switch requested {
	case deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck,
		deployment.StateHealthy,
		deployment.StateActive,
		deployment.StateFailed:
		return nil
	case deployment.StateRolledBack:
		return &deployment.TransitionError{
			From:   current,
			To:     requested,
			Source: deployment.SourceAgent,
			Err:    deployment.ErrServerControlledTransition,
		}
	default:
		return &deployment.TransitionError{
			From:   current,
			To:     requested,
			Source: deployment.SourceAgent,
			Err:    deployment.ErrInvalidTransition,
		}
	}
}

func resolveDeploymentReportReplay(
	event *repository.DeploymentEvent,
	deploymentRecord *repository.Deployment,
	taskID string,
	nodeID string,
	state deployment.State,
	leaseTokenHash string,
	effectiveErrorMessage string,
) (*DeploymentStateResult, error) {
	if event.TaskID != taskID || event.NodeID != nodeID {
		return nil, &DeploymentStateReportConflictError{
			DeploymentID: deploymentRecord.ID,
			TaskID:       taskID,
			Reason:       "event receipt belongs to another task or node",
		}
	}

	if event.ToState != state {
		return nil, &deployment.VersionConflictError{
			Expected: event.StateVersion - 1,
			Actual:   deploymentRecord.StateVersion,
		}
	}

	if !leaseTokenHashMatches(event.LeaseTokenHash, leaseTokenHash) {
		return nil, &repository.InvalidLeaseError{
			TaskID: taskID,
			NodeID: nodeID,
			Reason: "lease token does not match",
		}
	}

	if state == deployment.StateFailed {
		eventMessage := ""
		if event.ErrorMessage.Valid {
			eventMessage = event.ErrorMessage.String
		}
		if eventMessage != effectiveErrorMessage {
			return nil, &DeploymentStateReportConflictError{
				DeploymentID: deploymentRecord.ID,
				TaskID:       taskID,
				Reason:       "error_message differs from applied report",
			}
		}
	}

	return &DeploymentStateResult{
		DeploymentID: event.DeploymentID,
		TaskID:       event.TaskID,
		State:        event.ToState,
		StateVersion: event.StateVersion,
		Replay:       true,
	}, nil
}

func applySameStateReportEffectsTx(
	ctx context.Context,
	tasks *repository.AgentTaskRepository,
	state deployment.State,
	taskID string,
	nodeID string,
	leaseToken string,
	now time.Time,
	leaseDuration time.Duration,
) error {
	switch state {
	case deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck:
		_, err := tasks.RenewLease(
			ctx,
			taskID,
			nodeID,
			leaseToken,
			now,
			leaseDuration,
		)
		return err
	case deployment.StateFailed:
		_, err := tasks.Fail(
			ctx,
			taskID,
			nodeID,
			leaseToken,
			now,
		)
		return err
	case deployment.StateHealthy, deployment.StateActive:
		_, err := tasks.Complete(
			ctx,
			taskID,
			nodeID,
			leaseToken,
			now,
		)
		return err
	default:
		return nil
	}
}

func applyActiveCutoverTx(
	ctx context.Context,
	deployments *repository.DeploymentRepository,
	projects *repository.ProjectRepository,
	events *repository.DeploymentEventRepository,
	activated *repository.Deployment,
	taskID string,
	nodeID string,
	leaseTokenHash string,
	nowString string,
) error {
	project, err := projects.FindByID(ctx, activated.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return &repository.ProjectNotFoundError{
			ID: activated.ProjectID,
		}
	}
	if err != nil {
		return err
	}

	currentActiveID := ""
	if project.ActiveDeploymentID.Valid {
		currentActiveID = strings.TrimSpace(
			project.ActiveDeploymentID.String,
		)
	}

	replacesID := ""
	if activated.ReplacesDeploymentID.Valid {
		replacesID = strings.TrimSpace(
			activated.ReplacesDeploymentID.String,
		)
	}

	switch activated.Kind {
	case deployment.KindDeploy:
		if replacesID != "" {
			if replacesID == activated.ID {
				return newDeploymentCutoverError(
					activated.Kind,
					activated.ID,
					replacesID,
					"deployment cannot replace itself",
				)
			}
			if currentActiveID == "" || replacesID != currentActiveID {
				return newDeploymentCutoverError(
					activated.Kind,
					activated.ID,
					replacesID,
					"replaces_deployment_id does not match the project's current active deployment",
				)
			}
		}

	case deployment.KindRollback:
		if replacesID == "" {
			return newDeploymentCutoverError(
				activated.Kind,
				activated.ID,
				replacesID,
				"rollback deployment is missing replaces_deployment_id",
			)
		}
		if replacesID == activated.ID {
			return newDeploymentCutoverError(
				activated.Kind,
				activated.ID,
				replacesID,
				"rollback deployment cannot replace itself",
			)
		}
		if currentActiveID == "" || replacesID != currentActiveID {
			return newDeploymentCutoverError(
				activated.Kind,
				activated.ID,
				replacesID,
				"replaced deployment is not the project's current active deployment",
			)
		}

	default:
		return fmt.Errorf(
			"unsupported deployment kind %q",
			activated.Kind,
		)
	}

	sourceID := currentActiveID
	if activated.Kind == deployment.KindRollback {
		sourceID = replacesID
	}

	// No current active deployment (or the pointer already names the
	// activated deployment) is a first deployment cutover with no old
	// deployment to roll back.
	if sourceID == "" || sourceID == activated.ID {
		return deployments.SetActiveDeployment(
			ctx,
			activated.ProjectID,
			activated.ID,
		)
	}

	return cutoverActiveSourceTx(
		ctx,
		deployments,
		events,
		activated,
		sourceID,
		currentActiveID,
		taskID,
		nodeID,
		leaseTokenHash,
		nowString,
	)
}

// cutoverActiveSourceTx retires the current active deployment using the
// shared state machine, records its server-controlled event, and moves
// the project pointer to the newly activated deployment. Normal deploy
// and rollback share these transition and audit rules.
func cutoverActiveSourceTx(
	ctx context.Context,
	deployments *repository.DeploymentRepository,
	events *repository.DeploymentEventRepository,
	activated *repository.Deployment,
	sourceID string,
	currentActiveID string,
	taskID string,
	nodeID string,
	leaseTokenHash string,
	nowString string,
) error {
	source, err := deployments.FindByID(ctx, sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return &repository.DeploymentNotFoundError{ID: sourceID}
	}
	if err != nil {
		return err
	}

	if source.ProjectID != activated.ProjectID {
		field := "active_deployment_id"
		if activated.Kind == deployment.KindRollback {
			field = "replaces_deployment_id"
		}

		return &repository.CrossProjectDeploymentError{
			ProjectID:    activated.ProjectID,
			DeploymentID: source.ID,
			Field:        field,
		}
	}

	if activated.Kind == deployment.KindRollback &&
		(currentActiveID == "" || currentActiveID != source.ID) {
		return newDeploymentCutoverError(
			activated.Kind,
			activated.ID,
			source.ID,
			"replaced deployment is not the project's current active deployment",
		)
	}

	if source.State != deployment.StateActive {
		return newDeploymentCutoverError(
			activated.Kind,
			activated.ID,
			source.ID,
			"replaced deployment is not active",
		)
	}

	_, sourceTransition, err := deployments.ApplyStateTransition(
		ctx,
		repository.DeploymentTransitionParams{
			ID:              source.ID,
			NextState:       deployment.StateRolledBack,
			Source:          deployment.SourceServer,
			ExpectedVersion: source.StateVersion,
			OccurredAt:      nowString,
		},
	)
	if err != nil {
		return err
	}

	if !sourceTransition.Changed {
		return newDeploymentCutoverError(
			activated.Kind,
			activated.ID,
			source.ID,
			"replaced deployment did not transition to rolled_back",
		)
	}

	if _, err := events.Create(
		ctx,
		repository.DeploymentEvent{
			DeploymentID:   source.ID,
			TaskID:         taskID,
			NodeID:         nodeID,
			FromState:      sourceTransition.From,
			ToState:        sourceTransition.State,
			StateVersion:   sourceTransition.Version,
			LeaseTokenHash: leaseTokenHash,
			CreatedAt:      nowString,
		},
	); err != nil {
		return err
	}

	return deployments.SetActiveDeployment(
		ctx,
		activated.ProjectID,
		activated.ID,
	)
}

func newDeploymentCutoverError(
	kind deployment.Kind,
	deploymentID string,
	sourceID string,
	reason string,
) error {
	if kind == deployment.KindRollback {
		return &RollbackCutoverError{
			DeploymentID:       deploymentID,
			SourceDeploymentID: sourceID,
			Reason:             reason,
		}
	}

	return &DeploymentCutoverError{
		DeploymentID:       deploymentID,
		SourceDeploymentID: sourceID,
		Reason:             reason,
	}
}

func normalizeDeploymentErrorMessage(
	state deployment.State,
	raw string,
) (string, error) {
	if len(raw) > MaxDeploymentErrorMessageBytes {
		return "", &InvalidDeploymentStateReportError{
			Field:  "error_message",
			Reason: "exceeds maximum length",
		}
	}

	trimmed := strings.TrimSpace(raw)

	if state != deployment.StateFailed {
		if trimmed != "" {
			return "", &InvalidDeploymentStateReportError{
				Field:  "error_message",
				Reason: "is only allowed when state is failed",
			}
		}

		return "", nil
	}

	if trimmed == "" {
		return defaultDeploymentFailureMessage, nil
	}

	if !utf8.ValidString(trimmed) {
		return "", &InvalidDeploymentStateReportError{
			Field:  "error_message",
			Reason: "must be valid UTF-8",
		}
	}

	if strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", &InvalidDeploymentStateReportError{
			Field:  "error_message",
			Reason: "must not contain control characters",
		}
	}

	if len(trimmed) > MaxDeploymentErrorMessageBytes {
		return "", &InvalidDeploymentStateReportError{
			Field:  "error_message",
			Reason: "exceeds maximum length",
		}
	}

	return trimmed, nil
}

func formatDeploymentStateTimestamp(t time.Time) string {
	return t.UTC().Format(deploymentStateTimestampLayout)
}

func hashLeaseToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func leaseTokenHashMatches(stored string, candidate string) bool {
	if len(stored) != len(candidate) {
		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(stored),
		[]byte(candidate),
	) == 1
}
