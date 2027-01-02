package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// PortBinding maps a container port/protocol to a host binding. HostPort
// and HostIP are optional; an empty HostPort asks Docker to allocate one.
type PortBinding struct {
	ContainerPort string
	HostPort      string
	HostIP        string
}

// VolumeMount describes a bind mount or named volume mount.
type VolumeMount struct {
	Type     string // "bind", "volume", or empty to infer from Source
	Source   string
	Target   string
	ReadOnly bool
}

// RestartPolicy configures a container's basic Docker restart policy.
type RestartPolicy struct {
	Name              string // no, always, on-failure, unless-stopped (empty means no)
	MaximumRetryCount int
}

// CreateContainerRequest contains the validated inputs for creating a
// DockShift-owned container. Environment values are never rendered by
// String and are never included in returned errors.
type CreateContainerRequest struct {
	Identity      ContainerIdentity
	Image         string
	Env           []string
	Ports         []PortBinding
	Mounts        []VolumeMount
	Labels        map[string]string
	RestartPolicy RestartPolicy

	// CPULimitNano and MemoryLimitBytes are optional basic Docker
	// resource limits. Zero means no limit.
	CPULimitNano     int64
	MemoryLimitBytes int64
}

func (r CreateContainerRequest) String() string {
	return fmt.Sprintf(
		"CreateContainerRequest{Identity:%s, Image:%q, Env:[REDACTED:%d], Ports:%d, Mounts:%d, Labels:%d, RestartPolicy:%s, CPULimitNano:%d, MemoryLimitBytes:%d}",
		r.Identity,
		r.Image,
		len(r.Env),
		len(r.Ports),
		len(r.Mounts),
		len(r.Labels),
		r.RestartPolicy.Name,
		r.CPULimitNano,
		r.MemoryLimitBytes,
	)
}

// ValidateCreateContainerRequest validates a create request without
// calling the Docker Engine. It is used by callers that must reject
// invalid configuration before starting external state changes.
func ValidateCreateContainerRequest(request CreateContainerRequest) error {
	_, err := prepareCreateContainer(request)
	return err
}

// CreateContainerResult reports the created or reused container. Reused is
// true when an existing container with the same deterministic name and
// DockShift identity was found; it is not modified or deleted.
type CreateContainerResult struct {
	ID       string
	Name     string
	Identity ContainerIdentity
	Reused   bool
	Warnings []string
}

// CreateContainer validates the request, reuses an existing container with
// the same deterministic name and DockShift ownership/identity, or creates
// a new container. It never deletes or modifies existing containers.
func (a *Adapter) CreateContainer(
	ctx context.Context,
	request CreateContainerRequest,
) (CreateContainerResult, error) {
	const operation = "create"

	if err := a.ready(operation); err != nil {
		return CreateContainerResult{}, err
	}

	prepared, err := prepareCreateContainer(request)
	if err != nil {
		return CreateContainerResult{}, err
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	existing, found, inspectErr := a.inspectRaw(opCtx, prepared.name)
	if inspectErr != nil {
		return CreateContainerResult{}, classifyError(
			opCtx,
			operation,
			ErrContainerCreateFailed,
			inspectErr,
		)
	}
	if found {
		return reuseOrRejectCreate(operation, prepared, existing)
	}

	result, createErr := a.engine.ContainerCreate(opCtx, client.ContainerCreateOptions{
		Config:     prepared.config,
		HostConfig: prepared.hostConfig,
		Name:       prepared.name,
	})
	if createErr != nil {
		if cerrdefs.IsConflict(createErr) || cerrdefs.IsAlreadyExists(createErr) {
			// A concurrent create may have won the race. Re-inspect and
			// reuse only if the existing container is owned by DockShift
			// and has exactly the same identity.
			existing, found, inspectErr = a.inspectRaw(opCtx, prepared.name)
			if inspectErr == nil && found {
				return reuseOrRejectCreate(operation, prepared, existing)
			}
		}
		return CreateContainerResult{}, classifyError(
			opCtx,
			operation,
			ErrContainerCreateFailed,
			createErr,
		)
	}
	if strings.TrimSpace(result.ID) == "" {
		return CreateContainerResult{}, newError(
			operation,
			ErrContainerCreateFailed,
			errors.New("docker daemon returned an empty container ID"),
		)
	}

	return CreateContainerResult{
		ID:       result.ID,
		Name:     prepared.name,
		Identity: prepared.identity,
		Reused:   false,
		Warnings: append([]string(nil), result.Warnings...),
	}, nil
}

type preparedCreate struct {
	identity   ContainerIdentity
	name       string
	config     *container.Config
	hostConfig *container.HostConfig
}

func prepareCreateContainer(request CreateContainerRequest) (preparedCreate, error) {
	if err := validateContainerIdentity(request.Identity); err != nil {
		return preparedCreate{}, invalidRequest("create", "identity: %s", err.Error())
	}
	if err := validateImageReference(request.Image); err != nil {
		return preparedCreate{}, invalidRequest("create", "image: %s", err.Error())
	}
	if err := validateEnv(request.Env); err != nil {
		return preparedCreate{}, invalidRequest("create", "%s", err.Error())
	}
	if err := validateUserLabels(request.Labels); err != nil {
		return preparedCreate{}, invalidRequest("create", "labels: %s", err.Error())
	}

	exposedPorts, portBindings, err := buildPortBindings(request.Ports)
	if err != nil {
		return preparedCreate{}, invalidRequest("create", "%s", err.Error())
	}
	mounts, err := buildMounts(request.Mounts)
	if err != nil {
		return preparedCreate{}, invalidRequest("create", "%s", err.Error())
	}
	restartPolicy, err := buildRestartPolicy(request.RestartPolicy)
	if err != nil {
		return preparedCreate{}, invalidRequest("create", "restart_policy: %s", err.Error())
	}
	if err := validateResourceLimits(request.CPULimitNano, request.MemoryLimitBytes); err != nil {
		return preparedCreate{}, invalidRequest("create", "%s", err.Error())
	}

	labels := make(map[string]string, len(request.Labels)+4)
	for key, value := range request.Labels {
		labels[key] = value
	}
	for key, value := range ownershipLabels(request.Identity) {
		labels[key] = value
	}

	env := append([]string(nil), request.Env...)

	config := &container.Config{
		Image:        request.Image,
		Env:          env,
		Labels:       labels,
		ExposedPorts: exposedPorts,
	}
	resources := container.Resources{}
	if request.CPULimitNano > 0 {
		resources.NanoCPUs = request.CPULimitNano
	}
	if request.MemoryLimitBytes > 0 {
		resources.Memory = request.MemoryLimitBytes
	}
	hostConfig := &container.HostConfig{
		PortBindings:  portBindings,
		Mounts:        mounts,
		RestartPolicy: restartPolicy,
		Resources:     resources,
	}

	digest, err := computeConfigDigest(config, hostConfig)
	if err != nil {
		return preparedCreate{}, invalidRequest(
			"create",
			"could not compute container configuration digest",
		)
	}
	labels[LabelConfigDigest] = digest

	return preparedCreate{
		identity:   request.Identity,
		name:       deterministicContainerName(request.Identity),
		config:     config,
		hostConfig: hostConfig,
	}, nil
}

func reuseOrRejectCreate(
	operation string,
	prepared preparedCreate,
	existing inspectedContainer,
) (CreateContainerResult, error) {
	info := existing.info
	if !info.Owned {
		return CreateContainerResult{}, newError(
			operation,
			ErrContainerNotOwned,
			fmt.Errorf(
				"container %q exists but is not owned by DockShift",
				prepared.name,
			),
		)
	}
	if info.Identity != prepared.identity {
		return CreateContainerResult{}, newError(
			operation,
			ErrContainerNotOwned,
			fmt.Errorf(
				"container %q belongs to a different DockShift identity",
				prepared.name,
			),
		)
	}

	id := info.ID
	if id == "" {
		return CreateContainerResult{}, newError(
			operation,
			ErrContainerCreateFailed,
			errors.New("existing container is missing its Docker ID"),
		)
	}

	if field := incompatibleConfigField(prepared, existing.config); field != "" {
		return CreateContainerResult{}, newError(
			operation,
			ErrContainerCreateFailed,
			fmt.Errorf(
				"%w: existing container %q differs in %s",
				ErrContainerConfigMismatch,
				prepared.name,
				field,
			),
		)
	}

	return CreateContainerResult{
		ID:       id,
		Name:     prepared.name,
		Identity: prepared.identity,
		Reused:   true,
	}, nil
}

// HostPortBinding is a published host port binding for a container port.
type HostPortBinding struct {
	HostIP   string
	HostPort string
}

// ContainerInfo is a sanitized view of an owned container. It deliberately
// excludes container environment variables and other configuration that
// may contain secrets.
type ContainerInfo struct {
	ID           string
	Name         string
	Image        string
	State        string
	Running      bool
	Paused       bool
	Restarting   bool
	ExitCode     int
	RestartCount int
	Health       string
	Labels       map[string]string
	Identity     ContainerIdentity
	Owned        bool
	// NetworkIPs contains container network IP addresses keyed by network
	// name. Only non-empty addresses are included.
	NetworkIPs map[string]string
	// PublishedPorts contains host port bindings keyed by container port
	// (e.g. "80/tcp"). It is used only for probe target fallback when a
	// container network IP is unavailable.
	PublishedPorts map[string][]HostPortBinding

	tty bool
}

// InspectContainer returns sanitized details for a DockShift-owned
// container. Non-owned containers are rejected with ErrContainerNotOwned.
func (a *Adapter) InspectContainer(
	ctx context.Context,
	containerRef string,
) (ContainerInfo, error) {
	const operation = "inspect"

	if err := a.ready(operation); err != nil {
		return ContainerInfo{}, err
	}
	if err := validateContainerRef(containerRef); err != nil {
		return ContainerInfo{}, invalidRequest(operation, "%s", err.Error())
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	return a.inspectOwned(opCtx, operation, containerRef)
}

// StartContainer starts an owned container. Starting an already running
// container is treated as success by Docker and is idempotent.
func (a *Adapter) StartContainer(ctx context.Context, containerRef string) error {
	const operation = "start"

	if err := a.ready(operation); err != nil {
		return err
	}
	if err := validateContainerRef(containerRef); err != nil {
		return invalidRequest(operation, "%s", err.Error())
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	info, err := a.inspectOwned(opCtx, operation, containerRef)
	if err != nil {
		return err
	}

	_, err = a.engine.ContainerStart(opCtx, containerTarget(info, containerRef), client.ContainerStartOptions{})
	if err != nil {
		return classifyError(opCtx, operation, ErrContainerStartFailed, err)
	}
	return nil
}

// StopContainer stops an owned container. The optional timeout is the
// grace period in seconds before Docker force-kills the container. Stopping
// an already stopped container is idempotent.
func (a *Adapter) StopContainer(
	ctx context.Context,
	containerRef string,
	timeout *int,
) error {
	const operation = "stop"

	if err := a.ready(operation); err != nil {
		return err
	}
	if err := validateContainerRef(containerRef); err != nil {
		return invalidRequest(operation, "%s", err.Error())
	}
	if timeout != nil && *timeout < 0 {
		return invalidRequest(operation, "timeout must not be negative")
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	info, found, err := a.inspectOwnedOptional(opCtx, operation, containerRef)
	if err != nil {
		return err
	}
	if !found {
		// Stopping a missing container is a safe no-op; deployment cleanup
		// can be retried after partial failures.
		return nil
	}

	options := client.ContainerStopOptions{}
	if timeout != nil {
		value := *timeout
		options.Timeout = &value
	}

	_, err = a.engine.ContainerStop(opCtx, containerTarget(info, containerRef), options)
	if err != nil {
		return classifyError(opCtx, operation, ErrContainerStopFailed, err)
	}
	return nil
}

// RemoveContainer removes an owned, stopped container without forcing or
// removing volumes. Non-owned containers are never touched. Removing a
// missing container is a safe no-op.
func (a *Adapter) RemoveContainer(ctx context.Context, containerRef string) error {
	const operation = "remove"

	if err := a.ready(operation); err != nil {
		return err
	}
	if err := validateContainerRef(containerRef); err != nil {
		return invalidRequest(operation, "%s", err.Error())
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.RequestTimeout)
	defer cancel()

	info, found, err := a.inspectOwnedOptional(opCtx, operation, containerRef)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}

	_, err = a.engine.ContainerRemove(
		opCtx,
		containerTarget(info, containerRef),
		client.ContainerRemoveOptions{},
	)
	if err != nil {
		return classifyError(opCtx, operation, ErrContainerRemoveFailed, err)
	}
	return nil
}

func (a *Adapter) inspectOwned(
	ctx context.Context,
	operation string,
	containerRef string,
) (ContainerInfo, error) {
	info, found, err := a.inspectOwnedOptional(ctx, operation, containerRef)
	if err != nil {
		return ContainerInfo{}, err
	}
	if !found {
		return ContainerInfo{}, newError(
			operation,
			ErrContainerNotFound,
			fmt.Errorf("docker container %q was not found", containerRef),
		)
	}
	return info, nil
}

func (a *Adapter) inspectOwnedOptional(
	ctx context.Context,
	operation string,
	containerRef string,
) (ContainerInfo, bool, error) {
	inspected, found, err := a.inspectRaw(ctx, containerRef)
	if err != nil {
		return ContainerInfo{}, false, classifyError(ctx, operation, inspectFallback(operation), err)
	}
	if !found {
		return ContainerInfo{}, false, nil
	}
	if !inspected.info.Owned {
		return ContainerInfo{}, false, newError(
			operation,
			ErrContainerNotOwned,
			fmt.Errorf("docker container %q is not owned by DockShift", containerRef),
		)
	}
	return inspected.info, true, nil
}

func inspectFallback(operation string) error {
	switch operation {
	case "start":
		return ErrContainerStartFailed
	case "stop":
		return ErrContainerStopFailed
	case "remove":
		return ErrContainerRemoveFailed
	case "logs":
		return ErrContainerLogsFailed
	default:
		return ErrContainerInspectFailed
	}
}

type inspectedContainer struct {
	info   ContainerInfo
	config containerConfigSnapshot
}

// inspectRaw returns found=false only for a not-found Docker error.
func (a *Adapter) inspectRaw(
	ctx context.Context,
	containerRef string,
) (inspectedContainer, bool, error) {
	result, err := a.engine.ContainerInspect(
		ctx,
		containerRef,
		client.ContainerInspectOptions{},
	)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return inspectedContainer{}, false, nil
		}
		return inspectedContainer{}, false, err
	}

	inspected := inspectedContainer{
		info:   containerInfoFromInspect(result.Container, containerRef),
		config: containerConfigFromInspect(result.Container),
	}
	return inspected, true, nil
}

func containerInfoFromInspect(
	inspect container.InspectResponse,
	fallbackName string,
) ContainerInfo {
	labels := map[string]string(nil)
	if inspect.Config != nil {
		labels = copyLabels(inspect.Config.Labels)
	}

	name := strings.TrimPrefix(inspect.Name, "/")
	if name == "" {
		name = fallbackName
	}

	image := inspect.Image
	if image == "" && inspect.Config != nil {
		image = inspect.Config.Image
	}

	state := ""
	running := false
	paused := false
	restarting := false
	exitCode := 0
	health := ""
	if inspect.State != nil {
		state = string(inspect.State.Status)
		running = inspect.State.Running
		paused = inspect.State.Paused
		restarting = inspect.State.Restarting
		exitCode = inspect.State.ExitCode
		if inspect.State.Health != nil {
			health = string(inspect.State.Health.Status)
		}
	}

	identity, owned := ownedIdentity(labels)

	tty := false
	if inspect.Config != nil {
		tty = inspect.Config.Tty
	}

	networkIPs := map[string]string(nil)
	publishedPorts := map[string][]HostPortBinding(nil)
	if inspect.NetworkSettings != nil {
		if len(inspect.NetworkSettings.Networks) > 0 {
			networkIPs = make(map[string]string, len(inspect.NetworkSettings.Networks))
			for networkName, endpoint := range inspect.NetworkSettings.Networks {
				if endpoint.IPAddress.IsValid() {
					networkIPs[networkName] = endpoint.IPAddress.String()
					continue
				}
				// Some API responses may expose only the legacy string field
				// through unmarshaling behavior; IPAddress is the typed field.
			}
		}
		if len(inspect.NetworkSettings.Ports) > 0 {
			publishedPorts = make(map[string][]HostPortBinding, len(inspect.NetworkSettings.Ports))
			for port, bindings := range inspect.NetworkSettings.Ports {
				if len(bindings) == 0 {
					continue
				}
				out := make([]HostPortBinding, 0, len(bindings))
				for _, binding := range bindings {
					if strings.TrimSpace(binding.HostPort) == "" {
						continue
					}
					out = append(out, HostPortBinding{
						HostIP:   binding.HostIP.String(),
						HostPort: binding.HostPort,
					})
				}
				if len(out) > 0 {
					publishedPorts[port.String()] = out
				}
			}
		}
	}

	return ContainerInfo{
		ID:             inspect.ID,
		Name:           name,
		Image:          image,
		State:          state,
		Running:        running,
		Paused:         paused,
		Restarting:     restarting,
		ExitCode:       exitCode,
		RestartCount:   inspect.RestartCount,
		Health:         health,
		Labels:         labels,
		Identity:       identity,
		Owned:          owned,
		NetworkIPs:     networkIPs,
		PublishedPorts: publishedPorts,
		tty:            tty,
	}
}

func containerTarget(info ContainerInfo, fallback string) string {
	if info.ID != "" {
		return info.ID
	}
	return fallback
}

func copyLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}
	out := make(map[string]string, len(labels))
	for key, value := range labels {
		out[key] = value
	}
	return out
}
