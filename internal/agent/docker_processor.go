package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/docker"
)

const maxProcessorErrorMessageBytes = 1024

var ErrTaskProcessorNotConfigured = errors.New(
	"task processor is not configured",
)

// ContainerRuntime is the narrow Docker operation boundary used by
// DockerTaskProcessor. It deliberately exposes no stop, remove, or
// cleanup operation: deployment execution and health checks must never
// stop or remove an existing active container.
type ContainerRuntime interface {
	PullImage(ctx context.Context, request docker.PullImageRequest) error
	CreateContainer(
		ctx context.Context,
		request docker.CreateContainerRequest,
	) (docker.CreateContainerResult, error)
	StartContainer(ctx context.Context, containerRef string) error
	InspectContainer(ctx context.Context, containerRef string) (docker.ContainerInfo, error)
}

var _ ContainerRuntime = (*docker.Adapter)(nil)

// DockerTaskProcessor validates a claimed deployment task, translates
// the configured project container settings into a Docker create
// request, and executes pull -> create -> start -> healthcheck ->
// healthy/failed.
//
// It never performs Caddy routing, traffic switching, cutover, or
// old-container cleanup. A healthy result means the new container is
// ready, not that it is active production.
type DockerTaskProcessor struct {
	runtime ContainerRuntime
	logger  *log.Logger
}

// DockerTaskProcessorOption configures a DockerTaskProcessor.
type DockerTaskProcessorOption func(*DockerTaskProcessor)

// WithDockerTaskProcessorLogger overrides the processor logger. Log
// messages never include environment variable values or task lease
// tokens.
func WithDockerTaskProcessorLogger(logger *log.Logger) DockerTaskProcessorOption {
	return func(processor *DockerTaskProcessor) {
		if logger != nil {
			processor.logger = logger
		}
	}
}

// NewDockerTaskProcessor constructs a Docker-backed task processor.
func NewDockerTaskProcessor(
	runtime ContainerRuntime,
	options ...DockerTaskProcessorOption,
) (*DockerTaskProcessor, error) {
	if runtime == nil {
		return nil, ErrTaskProcessorNotConfigured
	}

	processor := &DockerTaskProcessor{runtime: runtime}
	for _, option := range options {
		if option != nil {
			option(processor)
		}
	}
	if processor.runtime == nil {
		return nil, ErrTaskProcessorNotConfigured
	}
	return processor, nil
}

// ProcessTask executes the container configuration and health-check flow
// for a single claimed task. All validation happens before the first Docker
// operation. Environment values are treated as secrets and are never
// included in logs or returned errors.
func (p *DockerTaskProcessor) ProcessTask(
	ctx context.Context,
	task Task,
	session TaskSession,
) error {
	if p == nil || p.runtime == nil {
		return ErrTaskProcessorNotConfigured
	}
	if session == nil {
		return ErrTaskProcessorNotConfigured
	}
	if ctx == nil {
		ctx = context.Background()
	}

	deploymentState, err := deployment.ParseState(task.DeploymentState)
	if err != nil {
		return fmt.Errorf("invalid task deployment state: %w", err)
	}
	switch deploymentState {
	case deployment.StateQueued,
		deployment.StatePulling,
		deployment.StateStarting,
		deployment.StateHealthcheck:
	default:
		return fmt.Errorf(
			"task deployment state %q is not executable",
			deploymentState,
		)
	}

	secrets := envSecrets(task.Config.Env)
	version := task.DeploymentStateVersion

	if err := validateTaskMetadata(task); err != nil {
		return p.failTask(ctx, task, session, version, secrets, err)
	}

	createRequest, image, expectedName, err := translateTaskConfig(task)
	if err != nil {
		return p.failTask(ctx, task, session, version, secrets, err)
	}
	if err := docker.ValidatePullImageRequest(docker.PullImageRequest{Image: image}); err != nil {
		return p.failTask(ctx, task, session, version, secrets, err)
	}
	if err := docker.ValidateCreateContainerRequest(createRequest); err != nil {
		return p.failTask(ctx, task, session, version, secrets, err)
	}

	containerID := ""
	containerName := expectedName

	// Resume path: if already in healthcheck, skip create/start and only run
	// health checks against the deterministic container identity.
	if deploymentState == deployment.StateHealthcheck {
		info, inspectErr := p.runtime.InspectContainer(ctx, expectedName)
		if inspectErr != nil {
			return p.failTask(ctx, task, session, version, secrets, fmt.Errorf("inspect container for healthcheck resume: %w", inspectErr))
		}
		if info.ID == "" || info.Name == "" {
			return p.failTask(ctx, task, session, version, secrets, errors.New("container identity unavailable for healthcheck resume"))
		}
		containerID = info.ID
		containerName = info.Name
	} else {
		if deploymentState != deployment.StateStarting {
			result, reportErr := session.ReportState(ctx, SessionStateReport{
				State:           string(deployment.StatePulling),
				ExpectedVersion: version,
			})
			if reportErr != nil {
				return wrapRedacted(reportErr, secrets)
			}
			if result == nil {
				return fmt.Errorf("%w: pulling state report returned no result", ErrUnexpectedResponse)
			}
			version = result.StateVersion
		}

		if err := p.runtime.PullImage(ctx, docker.PullImageRequest{Image: image}); err != nil {
			return p.failTask(ctx, task, session, version, secrets, err)
		}

		created, err := p.runtime.CreateContainer(ctx, createRequest)
		if err != nil {
			return p.failTask(ctx, task, session, version, secrets, err)
		}
		if err := validateCreateResult(created, task, expectedName); err != nil {
			return p.failTask(ctx, task, session, version, secrets, err)
		}

		if deploymentState != deployment.StateStarting {
			result, reportErr := session.ReportState(ctx, SessionStateReport{
				State:           string(deployment.StateStarting),
				ExpectedVersion: version,
			})
			if reportErr != nil {
				return wrapRedacted(reportErr, secrets)
			}
			if result == nil {
				return fmt.Errorf("%w: starting state report returned no result", ErrUnexpectedResponse)
			}
			version = result.StateVersion
		}

		if err := p.runtime.StartContainer(ctx, created.ID); err != nil {
			return p.failTask(ctx, task, session, version, secrets, err)
		}

		// Report the resulting container identity after StartContainer
		// succeeded. A same-state starting report persists the identity and
		// renews the lease.
		result, reportErr := session.ReportState(ctx, SessionStateReport{
			State:           string(deployment.StateStarting),
			ExpectedVersion: version,
			ContainerID:     created.ID,
			ContainerName:   created.Name,
		})
		if reportErr != nil {
			return wrapRedacted(reportErr, secrets)
		}
		if result == nil {
			return fmt.Errorf("%w: container identity state report returned no result", ErrUnexpectedResponse)
		}
		version = result.StateVersion
		containerID = created.ID
		containerName = created.Name

		if p.logger != nil {
			p.logger.Printf("task %s deployment %s container %s started (name=%s)", task.TaskID, task.DeploymentID, created.ID, created.Name)
		}
	}

	// Report healthcheck state before running probes.
	hcResult, err := session.ReportState(ctx, SessionStateReport{
		State:           string(deployment.StateHealthcheck),
		ExpectedVersion: version,
	})
	if err != nil {
		return wrapRedacted(err, secrets)
	}
	if hcResult == nil {
		return fmt.Errorf("%w: healthcheck state report returned no result", ErrUnexpectedResponse)
	}
	version = hcResult.StateVersion

	runner := newHealthcheckRunner(p.runtime)
	runResult, hcErr := runner.Run(ctx, containerID, task.Config.Healthcheck)
	if hcErr != nil {
		return p.failTask(ctx, task, session, version, secrets, hcErr)
	}
	if p.logger != nil {
		if runResult.Skipped {
			p.logger.Printf("task %s deployment %s healthcheck skipped (%s)", task.TaskID, task.DeploymentID, runResult.Reason)
		} else {
			p.logger.Printf("task %s deployment %s healthcheck passed (container=%s)", task.TaskID, task.DeploymentID, containerName)
		}
	}

	final, err := session.ReportState(ctx, SessionStateReport{
		State:           string(deployment.StateHealthy),
		ExpectedVersion: version,
	})
	if err != nil {
		return wrapRedacted(err, secrets)
	}
	if final == nil {
		return fmt.Errorf("%w: healthy state report returned no result", ErrUnexpectedResponse)
	}
	_ = final
	return nil
}

func validateTaskMetadata(task Task) error {
	if strings.TrimSpace(task.TaskID) == "" {
		return errors.New("task_id is required")
	}
	if strings.TrimSpace(task.DeploymentID) == "" {
		return errors.New("deployment_id is required")
	}
	if strings.TrimSpace(task.ProjectID) == "" {
		return errors.New("project_id is required")
	}

	kind, err := deployment.ParseKind(task.Kind)
	if err != nil {
		return fmt.Errorf("invalid task kind: %w", err)
	}
	switch kind {
	case deployment.KindDeploy, deployment.KindRollback:
	default:
		return fmt.Errorf("unsupported task kind %q", kind)
	}

	if err := containerconfig.ValidateIdentityFields(
		task.ProjectID,
		task.DeploymentID,
	); err != nil {
		return err
	}
	if err := containerconfig.ValidateConfig(task.Config); err != nil {
		return err
	}
	if _, err := containerconfig.ComposeImage(
		task.Config.ImageRepo,
		task.ImageTag,
	); err != nil {
		return err
	}
	return nil
}

func translateTaskConfig(
	task Task,
) (docker.CreateContainerRequest, string, string, error) {
	if err := containerconfig.ValidateConfig(task.Config); err != nil {
		return docker.CreateContainerRequest{}, "", "", err
	}
	if err := containerconfig.ValidateIdentityFields(
		task.ProjectID,
		task.DeploymentID,
	); err != nil {
		return docker.CreateContainerRequest{}, "", "", err
	}

	image, err := containerconfig.ComposeImage(
		task.Config.ImageRepo,
		task.ImageTag,
	)
	if err != nil {
		return docker.CreateContainerRequest{}, "", "", err
	}

	expectedName, err := containerconfig.ContainerName(
		task.ProjectID,
		task.DeploymentID,
	)
	if err != nil {
		return docker.CreateContainerRequest{}, "", "", err
	}

	env := make([]string, 0, len(task.Config.Env))
	for _, entry := range task.Config.Env {
		env = append(env, entry.Key+"="+entry.Value)
	}

	ports := make([]docker.PortBinding, 0, len(task.Config.Ports))
	for _, mapping := range task.Config.Ports {
		hostPort := ""
		if mapping.HostPort > 0 {
			hostPort = strconv.Itoa(mapping.HostPort)
		}
		ports = append(ports, docker.PortBinding{
			ContainerPort: fmt.Sprintf("%d/tcp", mapping.ContainerPort),
			HostPort:      hostPort,
			HostIP:        mapping.HostIP,
		})
	}

	mounts := make([]docker.VolumeMount, 0, len(task.Config.Volumes))
	for _, volume := range task.Config.Volumes {
		mounts = append(mounts, docker.VolumeMount{
			Type:     volume.Type,
			Source:   volume.Source,
			Target:   volume.Target,
			ReadOnly: volume.ReadOnly,
		})
	}

	request := docker.CreateContainerRequest{
		Identity: docker.ContainerIdentity{
			ProjectID:    task.ProjectID,
			DeploymentID: task.DeploymentID,
		},
		Image:            image,
		Env:              env,
		Ports:            ports,
		Mounts:           mounts,
		CPULimitNano:     task.Config.CPULimitNano,
		MemoryLimitBytes: task.Config.MemoryLimitBytes,
	}

	return request, image, expectedName, nil
}

func validateCreateResult(
	created docker.CreateContainerResult,
	task Task,
	expectedName string,
) error {
	if strings.TrimSpace(created.ID) == "" {
		return errors.New("docker create returned an empty container ID")
	}
	if created.Name != expectedName {
		return errors.New("docker create returned an unexpected container name")
	}
	expectedIdentity := docker.ContainerIdentity{
		ProjectID:    task.ProjectID,
		DeploymentID: task.DeploymentID,
	}
	if created.Identity != expectedIdentity {
		return errors.New("docker create returned an unexpected container identity")
	}
	return nil
}

func (p *DockerTaskProcessor) failTask(
	ctx context.Context,
	task Task,
	session TaskSession,
	version uint64,
	secrets []string,
	cause error,
) error {
	if cause == nil {
		cause = errors.New("deployment execution failed")
	}
	redactedCause := wrapRedacted(cause, secrets)

	// Do not attempt a state report on an already-canceled context:
	// shutdown or lease fencing cancellation leaves recovery to the
	// server's lease expiry/requeue path.
	if ctx.Err() != nil {
		return redactedCause
	}

	message := sanitizeErrorMessage(redactedCause.Error(), secrets)
	_, reportErr := session.ReportState(ctx, SessionStateReport{
		State:           string(deployment.StateFailed),
		ExpectedVersion: version,
		ErrorMessage:    message,
	})
	if reportErr != nil {
		return wrapRedacted(
			errors.Join(cause, fmt.Errorf("report failed state: %w", reportErr)),
			secrets,
		)
	}
	return redactedCause
}

func envSecrets(env []containerconfig.EnvVar) []string {
	secrets := make([]string, 0, len(env))
	for _, entry := range env {
		if entry.Value == "" {
			continue
		}
		secrets = append(secrets, entry.Value)
	}
	return secrets
}

type redactedError struct {
	err     error
	secrets []string
}

func (e *redactedError) Error() string {
	if e == nil || e.err == nil {
		return ""
	}
	message := e.err.Error()
	for _, secret := range e.secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
	}
	return message
}

func (e *redactedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func wrapRedacted(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	if len(secrets) == 0 {
		return err
	}
	return &redactedError{err: err, secrets: append([]string(nil), secrets...)}
}

func sanitizeErrorMessage(message string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[REDACTED]")
		}
	}
	message = strings.ToValidUTF8(message, "?")
	message = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, message)
	message = strings.TrimSpace(message)
	if message == "" {
		message = "deployment execution failed"
	}
	if len(message) > maxProcessorErrorMessageBytes {
		message = message[:maxProcessorErrorMessageBytes]
		for !utf8.ValidString(message) && len(message) > 0 {
			message = message[:len(message)-1]
		}
		message = strings.TrimSpace(message)
	}
	if message == "" {
		message = "deployment execution failed"
	}
	return message
}
