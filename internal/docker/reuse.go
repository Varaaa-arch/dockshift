package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"sort"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
)

// containerConfigSnapshot captures the supported configuration fields of
// an inspected container for compatibility checks. Environment values are
// retained only in memory for comparison and are never formatted into
// errors, logs, or exported ContainerInfo values.
type containerConfigSnapshot struct {
	configPresent bool
	envValid      bool
	image         string
	env           map[string]string
	envEntryCount int
	exposedPorts  map[string]struct{}
	portBindings  map[string][]portBindingSnapshot
	mounts        []mountSnapshot
	labels        map[string]string
	restartPolicy container.RestartPolicy
	nanoCPUs      int64
	memoryBytes   int64
}

type portBindingSnapshot struct {
	hostIP   string
	hostPort string
}

type mountSnapshot struct {
	mountType string
	source    string
	target    string
	readOnly  bool
}

type configDigestPayload struct {
	Version          int                            `json:"version"`
	Image            string                         `json:"image"`
	EnvKeys          []string                       `json:"env_keys"`
	ExposedPorts     []string                       `json:"exposed_ports"`
	PortBindings     map[string][]digestPortBinding `json:"port_bindings"`
	Mounts           []digestMount                  `json:"mounts"`
	Labels           map[string]string              `json:"labels"`
	RestartPolicy    digestRestartPolicy            `json:"restart_policy"`
	CPULimitNano     int64                          `json:"cpu_limit_nano"`
	MemoryLimitBytes int64                          `json:"memory_limit_bytes"`
}

type digestPortBinding struct {
	HostIP   string `json:"host_ip"`
	HostPort string `json:"host_port"`
}

type digestMount struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

type digestRestartPolicy struct {
	Name              string `json:"name"`
	MaximumRetryCount int    `json:"maximum_retry_count"`
}

func computeConfigDigest(
	config *container.Config,
	hostConfig *container.HostConfig,
) (string, error) {
	if config == nil || hostConfig == nil {
		return "", ErrInvalidRequest
	}

	env, _ := parseEnvSnapshot(config.Env)
	labels := copyLabels(config.Labels)
	delete(labels, LabelConfigDigest)

	exposedPorts := canonicalExposedPorts(config.ExposedPorts)
	exposedKeys := make([]string, 0, len(exposedPorts))
	for port := range exposedPorts {
		exposedKeys = append(exposedKeys, port)
	}
	sort.Strings(exposedKeys)

	bindings := canonicalPortBindings(hostConfig.PortBindings)
	digestBindings := make(map[string][]digestPortBinding, len(bindings))
	for port, entries := range bindings {
		converted := make([]digestPortBinding, 0, len(entries))
		for _, entry := range entries {
			converted = append(converted, digestPortBinding{
				HostIP:   entry.hostIP,
				HostPort: entry.hostPort,
			})
		}
		digestBindings[port] = converted
	}
	if len(digestBindings) == 0 {
		digestBindings = nil
	}

	mounts := canonicalMounts(hostConfig.Mounts)
	digestMounts := make([]digestMount, 0, len(mounts))
	for _, item := range mounts {
		digestMounts = append(digestMounts, digestMount{
			Type:     item.mountType,
			Source:   item.source,
			Target:   item.target,
			ReadOnly: item.readOnly,
		})
	}
	if len(digestMounts) == 0 {
		digestMounts = nil
	}

	payload := configDigestPayload{
		Version:      1,
		Image:        config.Image,
		EnvKeys:      sortedEnvKeys(env),
		ExposedPorts: exposedKeys,
		PortBindings: digestBindings,
		Mounts:       digestMounts,
		Labels:       labels,
		RestartPolicy: digestRestartPolicy{
			Name:              normalizeRestartPolicyName(hostConfig.RestartPolicy.Name),
			MaximumRetryCount: hostConfig.RestartPolicy.MaximumRetryCount,
		},
		CPULimitNano:     hostConfig.NanoCPUs,
		MemoryLimitBytes: hostConfig.Memory,
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func containerConfigFromInspect(
	inspect container.InspectResponse,
) containerConfigSnapshot {
	snapshot := containerConfigSnapshot{
		configPresent: inspect.Config != nil,
	}

	if inspect.Config != nil {
		snapshot.image = inspect.Config.Image
		snapshot.env, snapshot.envValid = parseEnvSnapshot(inspect.Config.Env)
		snapshot.envEntryCount = len(inspect.Config.Env)
		snapshot.exposedPorts = canonicalExposedPorts(inspect.Config.ExposedPorts)
		snapshot.labels = copyLabels(inspect.Config.Labels)
	}

	if inspect.HostConfig != nil {
		snapshot.portBindings = canonicalPortBindings(inspect.HostConfig.PortBindings)
		snapshot.mounts = canonicalMounts(inspect.HostConfig.Mounts)
		snapshot.restartPolicy = inspect.HostConfig.RestartPolicy
		snapshot.nanoCPUs = inspect.HostConfig.NanoCPUs
		snapshot.memoryBytes = inspect.HostConfig.Memory
	}

	return snapshot
}

func desiredConfigSnapshot(prepared preparedCreate) containerConfigSnapshot {
	snapshot := containerConfigSnapshot{
		configPresent: true,
		image:         prepared.config.Image,
		envValid:      true,
		exposedPorts:  canonicalExposedPorts(prepared.config.ExposedPorts),
		labels:        copyLabels(prepared.config.Labels),
	}
	snapshot.env, snapshot.envValid = parseEnvSnapshot(prepared.config.Env)
	snapshot.envEntryCount = len(prepared.config.Env)

	if prepared.hostConfig != nil {
		snapshot.portBindings = canonicalPortBindings(prepared.hostConfig.PortBindings)
		snapshot.mounts = canonicalMounts(prepared.hostConfig.Mounts)
		snapshot.restartPolicy = prepared.hostConfig.RestartPolicy
		snapshot.nanoCPUs = prepared.hostConfig.NanoCPUs
		snapshot.memoryBytes = prepared.hostConfig.Memory
	}

	return snapshot
}

// incompatibleConfigField returns an empty string when the existing
// owned container matches the requested supported configuration, or a
// non-secret field/category name describing the first difference.
func incompatibleConfigField(
	prepared preparedCreate,
	actual containerConfigSnapshot,
) string {
	desired := desiredConfigSnapshot(prepared)
	if !actual.configPresent {
		return "container config"
	}
	if actual.image != desired.image {
		return "image"
	}
	if !actual.envValid {
		return "environment"
	}
	for key, want := range desired.env {
		got, ok := actual.env[key]
		if !ok || got != want {
			return "environment"
		}
	}
	for port := range desired.exposedPorts {
		if _, ok := actual.exposedPorts[port]; !ok {
			return "ports"
		}
	}
	if !portBindingsCompatible(desired.portBindings, actual.portBindings) {
		return "ports"
	}
	if !mountsEqual(desired.mounts, actual.mounts) {
		return "mounts"
	}
	if normalizeRestartPolicyName(actual.restartPolicy.Name) !=
		normalizeRestartPolicyName(desired.restartPolicy.Name) ||
		actual.restartPolicy.MaximumRetryCount !=
			desired.restartPolicy.MaximumRetryCount {
		return "restart policy"
	}
	if actual.nanoCPUs != desired.nanoCPUs ||
		actual.memoryBytes != desired.memoryBytes {
		return "resource limits"
	}

	for key, want := range desired.labels {
		if key == LabelConfigDigest {
			continue
		}
		got, ok := actual.labels[key]
		if !ok || got != want {
			return "labels"
		}
	}

	actualDigest, hasDigest := actual.labels[LabelConfigDigest]
	expectedDigest := desired.labels[LabelConfigDigest]
	if hasDigest {
		if actualDigest != expectedDigest {
			return "configuration fingerprint"
		}
		return ""
	}

	// Containers created before the configuration fingerprint label was
	// introduced can still be reused when every supported field matches
	// exactly. Extra entries cannot be attributed to image defaults in
	// that case, so fail closed instead of risking a silent mismatch.
	if actual.envEntryCount != desired.envEntryCount ||
		len(actual.env) != len(desired.env) {
		return "environment"
	}
	if len(actual.exposedPorts) != len(desired.exposedPorts) {
		return "ports"
	}
	for key := range actual.labels {
		if key == LabelConfigDigest {
			return "labels"
		}
		if _, ok := desired.labels[key]; !ok {
			return "labels"
		}
	}
	return ""
}

func parseEnvSnapshot(env []string) (map[string]string, bool) {
	result := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return result, false
		}
		result[key] = value
	}
	return result, true
}

func sortedEnvKeys(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func canonicalExposedPorts(ports network.PortSet) map[string]struct{} {
	if len(ports) == 0 {
		return nil
	}
	result := make(map[string]struct{}, len(ports))
	for port := range ports {
		if !port.IsValid() {
			result["invalid"] = struct{}{}
			continue
		}
		result[port.String()] = struct{}{}
	}
	return result
}

func canonicalPortBindings(
	bindings network.PortMap,
) map[string][]portBindingSnapshot {
	if len(bindings) == 0 {
		return nil
	}
	result := make(map[string][]portBindingSnapshot, len(bindings))
	for port, entries := range bindings {
		key := "invalid"
		if port.IsValid() {
			key = port.String()
		}
		converted := make([]portBindingSnapshot, 0, len(entries))
		for _, entry := range entries {
			converted = append(converted, portBindingSnapshot{
				hostIP:   normalizeHostIP(entry.HostIP),
				hostPort: entry.HostPort,
			})
		}
		sort.Slice(converted, func(i, j int) bool {
			if converted[i].hostIP != converted[j].hostIP {
				return converted[i].hostIP < converted[j].hostIP
			}
			return converted[i].hostPort < converted[j].hostPort
		})
		result[key] = converted
	}
	return result
}

func normalizeHostIP(addr netip.Addr) string {
	if !addr.IsValid() || addr.IsUnspecified() {
		return ""
	}
	return addr.String()
}

func canonicalMounts(mounts []mount.Mount) []mountSnapshot {
	if len(mounts) == 0 {
		return nil
	}
	result := make([]mountSnapshot, 0, len(mounts))
	for _, item := range mounts {
		result = append(result, mountSnapshot{
			mountType: string(item.Type),
			source:    item.Source,
			target:    item.Target,
			readOnly:  item.ReadOnly,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].target != result[j].target {
			return result[i].target < result[j].target
		}
		if result[i].source != result[j].source {
			return result[i].source < result[j].source
		}
		if result[i].mountType != result[j].mountType {
			return result[i].mountType < result[j].mountType
		}
		return !result[i].readOnly && result[j].readOnly
	})
	return result
}

func normalizeRestartPolicyName(name container.RestartPolicyMode) string {
	if name == "" {
		return string(container.RestartPolicyDisabled)
	}
	return string(name)
}

func portBindingsCompatible(
	desired map[string][]portBindingSnapshot,
	actual map[string][]portBindingSnapshot,
) bool {
	if len(desired) == 0 {
		return len(actual) == 0
	}
	if len(actual) != len(desired) {
		return false
	}
	for port, wanted := range desired {
		got := actual[port]
		if len(got) != len(wanted) {
			return false
		}
		used := make([]bool, len(got))
		for _, want := range wanted {
			matched := false
			for index, candidate := range got {
				if used[index] {
					continue
				}
				if candidate.hostIP != want.hostIP {
					continue
				}
				// An empty requested host port asks Docker to allocate
				// one, so the stored binding may already contain it.
				if want.hostPort != "" && candidate.hostPort != want.hostPort {
					continue
				}
				used[index] = true
				matched = true
				break
			}
			if !matched {
				return false
			}
		}
	}
	return true
}

func mountsEqual(desired, actual []mountSnapshot) bool {
	if len(desired) != len(actual) {
		return false
	}
	for index := range desired {
		if desired[index] != actual[index] {
			return false
		}
	}
	return true
}
