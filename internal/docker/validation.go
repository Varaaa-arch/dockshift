package docker

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

const (
	maxImageReferenceLength = 512
	maxContainerRefLength   = 256
	maxIdentityFieldLength  = 64
	maxContainerNameLength  = 200

	// MinMemoryLimitBytes is the minimum memory limit accepted by the
	// Docker Engine on Linux (6 MiB).
	MinMemoryLimitBytes = 6 * 1024 * 1024
	// MaxNanoCPUs bounds a single container's CPU limit to 1024 CPUs.
	MaxNanoCPUs int64 = 1024 * 1_000_000_000
	// MaxMemoryLimitBytes bounds a container's memory limit to 1 TiB.
	MaxMemoryLimitBytes int64 = 1 << 40
)

func validateResourceLimits(nanoCPUs, memoryBytes int64) error {
	if nanoCPUs < 0 {
		return errors.New("cpu_limit_nano must not be negative")
	}
	if nanoCPUs > MaxNanoCPUs {
		return errors.New("cpu_limit_nano is too large")
	}
	if memoryBytes < 0 {
		return errors.New("memory_limit_bytes must not be negative")
	}
	if memoryBytes > 0 && memoryBytes < MinMemoryLimitBytes {
		return fmt.Errorf(
			"memory_limit_bytes must be at least %d bytes",
			MinMemoryLimitBytes,
		)
	}
	if memoryBytes > MaxMemoryLimitBytes {
		return errors.New("memory_limit_bytes is too large")
	}
	return nil
}

func validateImageReference(image string) error {
	if image == "" {
		return errors.New("is required")
	}
	if len(image) > maxImageReferenceLength {
		return errors.New("is too long")
	}
	if strings.TrimSpace(image) != image || strings.ContainsAny(image, "\x00\r\n\t ") {
		return errors.New("must not contain whitespace or control characters")
	}
	if strings.Contains(image, "://") {
		return errors.New("must be an image reference, not a URL")
	}
	if _, err := reference.ParseNormalizedNamed(image); err != nil {
		return errors.New("must be a valid Docker image reference")
	}
	return nil
}

func validateContainerRef(ref string) error {
	if ref == "" {
		return errors.New("container reference is required")
	}
	if len(ref) > maxContainerRefLength {
		return errors.New("container reference is too long")
	}
	if strings.TrimSpace(ref) != ref || strings.ContainsAny(ref, "\x00\r\n\t /") {
		return errors.New("container reference must not contain whitespace, control characters, or slashes")
	}
	if !isAlphaNumeric(ref[0]) {
		return errors.New("container reference must start with an alphanumeric character")
	}
	for i := 1; i < len(ref); i++ {
		c := ref[i]
		if !isAlphaNumeric(c) && c != '_' && c != '.' && c != '-' {
			return errors.New("container reference contains invalid characters")
		}
	}
	return nil
}

func validateContainerIdentity(identity ContainerIdentity) error {
	if err := validateIdentityField("project_id", identity.ProjectID); err != nil {
		return err
	}
	if err := validateIdentityField("deployment_id", identity.DeploymentID); err != nil {
		return err
	}
	return nil
}

func validateIdentityField(field, value string) error {
	if value == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(value) > maxIdentityFieldLength {
		return fmt.Errorf("%s is too long", field)
	}
	if !isAlphaNumeric(value[0]) {
		return fmt.Errorf("%s must start with an alphanumeric character", field)
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !isAlphaNumeric(c) && c != '_' && c != '.' && c != '-' {
			return fmt.Errorf("%s contains invalid characters", field)
		}
	}
	return nil
}

func isAlphaNumeric(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9')
}

func validateEnv(env []string) error {
	for i, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return fmt.Errorf("env[%d] must use KEY=value format", i)
		}
		if strings.ContainsAny(key, "\x00\r\n\t =") {
			return fmt.Errorf("env[%d] key contains invalid characters", i)
		}
		if strings.ContainsAny(entry, "\x00\r\n") {
			return fmt.Errorf("env[%d] must not contain control characters", i)
		}
	}
	return nil
}

func validateUserLabels(labels map[string]string) error {
	for key, value := range labels {
		if key == "" {
			return errors.New("label key is required")
		}
		if len(key) > 256 {
			return fmt.Errorf("label key %q is too long", key)
		}
		if strings.HasPrefix(key, "dockshift.") {
			return fmt.Errorf("label key %q uses reserved prefix dockshift.", key)
		}
		if strings.ContainsAny(key, "\x00\r\n\t ") {
			return fmt.Errorf("label key %q contains invalid characters", key)
		}
		if strings.ContainsAny(value, "\x00\r\n") {
			return fmt.Errorf("label %q value contains control characters", key)
		}
	}
	return nil
}

func buildPortBindings(ports []PortBinding) (network.PortSet, network.PortMap, error) {
	if len(ports) == 0 {
		return nil, nil, nil
	}

	exposed := make(network.PortSet, len(ports))
	bindings := make(network.PortMap, len(ports))

	for i, portBinding := range ports {
		containerPort := portBinding.ContainerPort
		if containerPort == "" {
			return nil, nil, fmt.Errorf("ports[%d].container_port is required", i)
		}
		if strings.TrimSpace(containerPort) != containerPort ||
			strings.ContainsAny(containerPort, "\x00\r\n\t ") {
			return nil, nil, fmt.Errorf("ports[%d].container_port is invalid", i)
		}
		parsedPort, err := network.ParsePort(containerPort)
		if err != nil || parsedPort.IsZero() || parsedPort.Num() == 0 {
			return nil, nil, fmt.Errorf("ports[%d].container_port is invalid", i)
		}
		switch parsedPort.Proto() {
		case network.TCP, network.UDP, network.SCTP:
		default:
			return nil, nil, fmt.Errorf("ports[%d].container_port protocol must be tcp, udp, or sctp", i)
		}

		hostPort := portBinding.HostPort
		if hostPort != "" {
			if strings.TrimSpace(hostPort) != hostPort ||
				strings.ContainsAny(hostPort, "\x00\r\n\t ") ||
				!isDecimalDigits(hostPort) {
				return nil, nil, fmt.Errorf("ports[%d].host_port is invalid", i)
			}
			portNumber, err := strconv.Atoi(hostPort)
			if err != nil || portNumber < 1 || portNumber > 65535 {
				return nil, nil, fmt.Errorf("ports[%d].host_port is invalid", i)
			}
		}

		var hostIP netip.Addr
		if portBinding.HostIP != "" {
			parsedIP, err := netip.ParseAddr(portBinding.HostIP)
			if err != nil {
				return nil, nil, fmt.Errorf("ports[%d].host_ip is invalid", i)
			}
			hostIP = parsedIP
		}

		exposed[parsedPort] = struct{}{}
		bindings[parsedPort] = append(bindings[parsedPort], network.PortBinding{
			HostIP:   hostIP,
			HostPort: hostPort,
		})
	}

	return exposed, bindings, nil
}

func isDecimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func buildMounts(mounts []VolumeMount) ([]mount.Mount, error) {
	if len(mounts) == 0 {
		return nil, nil
	}

	result := make([]mount.Mount, 0, len(mounts))
	for i, volumeMount := range mounts {
		target := volumeMount.Target
		if target == "" || !strings.HasPrefix(target, "/") {
			return nil, fmt.Errorf("mounts[%d].target must be an absolute container path", i)
		}
		if strings.TrimSpace(target) != target || strings.ContainsAny(target, "\x00\r\n\t ") {
			return nil, fmt.Errorf("mounts[%d].target is invalid", i)
		}
		source := volumeMount.Source
		if source == "" {
			return nil, fmt.Errorf("mounts[%d].source is required", i)
		}
		if strings.TrimSpace(source) != source || strings.ContainsAny(source, "\x00\r\n\t ") {
			return nil, fmt.Errorf("mounts[%d].source is invalid", i)
		}

		mountType := strings.ToLower(volumeMount.Type)
		switch mountType {
		case "":
			if strings.HasPrefix(source, "/") {
				mountType = string(mount.TypeBind)
			} else {
				mountType = string(mount.TypeVolume)
			}
		case string(mount.TypeBind):
			if !strings.HasPrefix(source, "/") {
				return nil, fmt.Errorf("mounts[%d].source must be an absolute host path for bind mounts", i)
			}
		case string(mount.TypeVolume):
			if strings.Contains(source, "/") {
				return nil, fmt.Errorf("mounts[%d].source must be a volume name", i)
			}
		default:
			return nil, fmt.Errorf("mounts[%d].type must be bind or volume", i)
		}

		result = append(result, mount.Mount{
			Type:     mount.Type(mountType),
			Source:   source,
			Target:   target,
			ReadOnly: volumeMount.ReadOnly,
		})
	}
	return result, nil
}

func buildRestartPolicy(policy RestartPolicy) (container.RestartPolicy, error) {
	name := policy.Name
	if name == "" {
		name = string(container.RestartPolicyDisabled)
	}
	if policy.MaximumRetryCount < 0 {
		return container.RestartPolicy{}, errors.New("restart policy maximum retry count must not be negative")
	}

	var mode container.RestartPolicyMode
	switch name {
	case string(container.RestartPolicyDisabled):
		mode = container.RestartPolicyDisabled
	case string(container.RestartPolicyAlways):
		mode = container.RestartPolicyAlways
	case string(container.RestartPolicyOnFailure):
		mode = container.RestartPolicyOnFailure
	case string(container.RestartPolicyUnlessStopped):
		mode = container.RestartPolicyUnlessStopped
	default:
		return container.RestartPolicy{}, errors.New("restart policy name must be no, always, on-failure, or unless-stopped")
	}

	if mode != container.RestartPolicyOnFailure && policy.MaximumRetryCount != 0 {
		return container.RestartPolicy{}, errors.New("maximum retry count is only valid for on-failure restart policy")
	}
	return container.RestartPolicy{
		Name:              mode,
		MaximumRetryCount: policy.MaximumRetryCount,
	}, nil
}
