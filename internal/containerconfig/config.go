// Package containerconfig defines the validated, transport-neutral
// deployment container configuration shared by dockshift-server and
// dockshift-agent.
//
// Environment values are secret material: validation errors and String
// output never include them.
package containerconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"

	"github.com/distribution/reference"
)

const (
	// MinMemoryLimitBytes is the minimum memory limit accepted by the
	// Docker Engine on Linux (6 MiB). Zero means no limit.
	MinMemoryLimitBytes int64 = 6 * 1024 * 1024
	// MaxNanoCPUs bounds a single container's CPU limit to 1024 CPUs.
	MaxNanoCPUs int64 = 1024 * 1_000_000_000
	// MaxMemoryLimitBytes bounds a container's memory limit to 1 TiB.
	MaxMemoryLimitBytes int64 = 1 << 40

	// HealthcheckTypeHTTP probes an HTTP endpoint.
	HealthcheckTypeHTTP = "http"
	// HealthcheckTypeTCP probes a TCP port.
	HealthcheckTypeTCP = "tcp"

	// Defaults derived for legacy projects that only have the original
	// healthcheck_path and healthcheck_timeout_sec columns.
	DefaultHealthcheckIntervalSeconds    = 10
	DefaultHealthcheckFailureThreshold   = 3
	DefaultHealthcheckHTTPExpectedStatus = 200

	maxImageReferenceLength = 512
	maxIdentityFieldLength  = 64
	maxHTTPHealthcheckPath  = 2048
)

var (
	// ErrInvalidConfig identifies invalid container configuration input.
	ErrInvalidConfig = errors.New("invalid container configuration")

	envKeyPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	imageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

// ValidationError describes a rejected configuration field. It never
// includes environment values, credentials, or other secret material.
type ValidationError struct {
	Field  string
	Reason string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("%s: %s", ErrInvalidConfig, e.Reason)
	}
	return fmt.Sprintf("%s: %s: %s", ErrInvalidConfig, e.Field, e.Reason)
}

func (e *ValidationError) Unwrap() error {
	return ErrInvalidConfig
}

func invalid(field, format string, args ...any) error {
	return &ValidationError{
		Field:  field,
		Reason: fmt.Sprintf(format, args...),
	}
}

// EnvVar is a validated environment variable entry. Value may contain a
// secret and must never be logged or included in errors.
type EnvVar struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// String redacts the value.
func (e EnvVar) String() string {
	return fmt.Sprintf("EnvVar{Key:%q, Value:[REDACTED]}", e.Key)
}

// GoString redacts the value.
func (e EnvVar) GoString() string {
	return e.String()
}

// PortMapping describes a container port published to the host.
// HostPort 0 asks Docker to allocate a host port; HostIP is optional.
type PortMapping struct {
	ContainerPort int    `json:"container_port"`
	HostPort      int    `json:"host_port"`
	HostIP        string `json:"host_ip"`
}

// VolumeMapping describes a bind mount or named volume mount.
type VolumeMapping struct {
	Type     string `json:"type"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only"`
}

// Healthcheck describes the validated health check configuration for a
// project/deployment. When Enabled is false the remaining fields are
// ignored and no health check is scheduled. TimeoutSeconds,
// IntervalSeconds, and FailureThreshold are in seconds, seconds, and
// consecutive failures respectively.
type Healthcheck struct {
	Enabled            bool   `json:"enabled"`
	Type               string `json:"type"`
	TimeoutSeconds     int    `json:"timeout_seconds"`
	IntervalSeconds    int    `json:"interval_seconds"`
	FailureThreshold   int    `json:"failure_threshold"`
	HTTPPath           string `json:"http_path"`
	HTTPPort           int    `json:"http_port"`
	HTTPExpectedStatus int    `json:"http_expected_status"`
	TCPPort            int    `json:"tcp_port"`
}

// Config is the complete container configuration for a deployment
// execution. ImageTag is supplied separately by the deployment task.
type Config struct {
	ImageRepo        string          `json:"image_repo"`
	Env              []EnvVar        `json:"env"`
	Ports            []PortMapping   `json:"ports"`
	Volumes          []VolumeMapping `json:"volumes"`
	CPULimitNano     int64           `json:"cpu_limit_nano"`
	MemoryLimitBytes int64           `json:"memory_limit_bytes"`
	Healthcheck      Healthcheck     `json:"healthcheck"`
}

// String renders a log-safe representation; environment values are
// redacted.
func (c Config) String() string {
	return fmt.Sprintf(
		"Config{ImageRepo:%q, Env:[REDACTED:%d], Ports:%d, Volumes:%d, CPULimitNano:%d, MemoryLimitBytes:%d, Healthcheck:{Enabled:%t, Type:%q}}",
		c.ImageRepo,
		len(c.Env),
		len(c.Ports),
		len(c.Volumes),
		c.CPULimitNano,
		c.MemoryLimitBytes,
		c.Healthcheck.Enabled,
		c.Healthcheck.Type,
	)
}

// GoString renders a log-safe representation.
func (c Config) GoString() string {
	return c.String()
}

// ValidateConfig validates every component of a deployment container
// configuration. ImageTag validation is performed by ValidateImage.
func ValidateConfig(config Config) error {
	if err := ValidateImageRepo(config.ImageRepo); err != nil {
		return err
	}
	if len(config.Env) > 4096 {
		return invalid("env", "contains too many entries")
	}
	if err := ValidateEnv(config.Env); err != nil {
		return err
	}
	if len(config.Ports) > 1024 {
		return invalid("ports", "contains too many entries")
	}
	if err := ValidatePorts(config.Ports); err != nil {
		return err
	}
	if len(config.Volumes) > 1024 {
		return invalid("volumes", "contains too many entries")
	}
	if err := ValidateVolumes(config.Volumes); err != nil {
		return err
	}
	if err := ValidateLimits(config.CPULimitNano, config.MemoryLimitBytes); err != nil {
		return err
	}
	return ValidateHealthcheck(config.Healthcheck)
}

// ValidateHealthcheck validates a health check configuration. A disabled
// health check is always valid and all other fields are ignored. An
// enabled health check requires a supported type, positive timings and
// failure threshold, and the fields required by that probe type.
func ValidateHealthcheck(healthcheck Healthcheck) error {
	if !healthcheck.Enabled {
		return nil
	}

	switch healthcheck.Type {
	case HealthcheckTypeHTTP, HealthcheckTypeTCP:
	case "":
		return invalid("healthcheck.type", "is required")
	default:
		return invalid("healthcheck.type", "must be http or tcp")
	}

	if healthcheck.TimeoutSeconds < 1 {
		return invalid("healthcheck.timeout_seconds", "must be positive")
	}
	if healthcheck.IntervalSeconds < 1 {
		return invalid("healthcheck.interval_seconds", "must be positive")
	}
	if healthcheck.FailureThreshold < 1 {
		return invalid("healthcheck.failure_threshold", "must be positive")
	}

	switch healthcheck.Type {
	case HealthcheckTypeHTTP:
		if healthcheck.HTTPPath == "" {
			return invalid("healthcheck.http_path", "is required")
		}
		if !strings.HasPrefix(healthcheck.HTTPPath, "/") {
			return invalid("healthcheck.http_path", "must start with /")
		}
		if len(healthcheck.HTTPPath) > maxHTTPHealthcheckPath {
			return invalid("healthcheck.http_path", "is too long")
		}
		if strings.TrimSpace(healthcheck.HTTPPath) != healthcheck.HTTPPath {
			return invalid("healthcheck.http_path", "contains invalid characters")
		}
		for i := 0; i < len(healthcheck.HTTPPath); i++ {
			if healthcheck.HTTPPath[i] <= ' ' || healthcheck.HTTPPath[i] == 0x7f {
				return invalid("healthcheck.http_path", "contains invalid characters")
			}
		}
		if healthcheck.HTTPPort < 1 || healthcheck.HTTPPort > 65535 {
			return invalid("healthcheck.http_port", "must be between 1 and 65535")
		}
		if healthcheck.HTTPExpectedStatus < 100 ||
			healthcheck.HTTPExpectedStatus > 599 {
			return invalid(
				"healthcheck.http_expected_status",
				"must be between 100 and 599",
			)
		}
	case HealthcheckTypeTCP:
		if healthcheck.TCPPort < 1 || healthcheck.TCPPort > 65535 {
			return invalid("healthcheck.tcp_port", "must be between 1 and 65535")
		}
	}
	return nil
}

// ValidateEnv validates environment variable keys and values. Error
// messages reference the entry index and key name only, never the value.
func ValidateEnv(env []EnvVar) error {
	seen := make(map[string]struct{}, len(env))
	for i, entry := range env {
		if !envKeyPattern.MatchString(entry.Key) {
			return invalid(fmt.Sprintf("env[%d].key", i), "must match ^[A-Za-z_][A-Za-z0-9_]*$")
		}
		if _, ok := seen[entry.Key]; ok {
			return invalid(fmt.Sprintf("env[%d].key", i), "duplicate key %q", entry.Key)
		}
		seen[entry.Key] = struct{}{}
		if strings.ContainsAny(entry.Value, "\x00\r\n") {
			return invalid(fmt.Sprintf("env[%d].value", i), "must not contain control characters")
		}
	}
	return nil
}

// ValidatePorts validates published port mappings.
func ValidatePorts(ports []PortMapping) error {
	seen := make(map[int]struct{}, len(ports))
	for i, mapping := range ports {
		if mapping.ContainerPort < 1 || mapping.ContainerPort > 65535 {
			return invalid(fmt.Sprintf("ports[%d].container_port", i), "must be between 1 and 65535")
		}
		if mapping.HostPort < 0 || mapping.HostPort > 65535 {
			return invalid(fmt.Sprintf("ports[%d].host_port", i), "must be between 0 and 65535")
		}
		if _, ok := seen[mapping.ContainerPort]; ok {
			return invalid(fmt.Sprintf("ports[%d].container_port", i), "duplicate container port %d", mapping.ContainerPort)
		}
		seen[mapping.ContainerPort] = struct{}{}
		if mapping.HostIP != "" {
			if _, err := netip.ParseAddr(mapping.HostIP); err != nil {
				return invalid(fmt.Sprintf("ports[%d].host_ip", i), "must be a valid IP address")
			}
		}
	}
	return nil
}

// ValidateVolumes validates bind mounts and named volume mounts.
func ValidateVolumes(volumes []VolumeMapping) error {
	seenTargets := make(map[string]struct{}, len(volumes))
	for i, volume := range volumes {
		if volume.Target == "" || !strings.HasPrefix(volume.Target, "/") {
			return invalid(fmt.Sprintf("volumes[%d].target", i), "must be an absolute container path")
		}
		if strings.TrimSpace(volume.Target) != volume.Target ||
			strings.ContainsAny(volume.Target, "\x00\r\n\t ") {
			return invalid(fmt.Sprintf("volumes[%d].target", i), "contains invalid characters")
		}
		if _, ok := seenTargets[volume.Target]; ok {
			return invalid(fmt.Sprintf("volumes[%d].target", i), "duplicate target %q", volume.Target)
		}
		seenTargets[volume.Target] = struct{}{}
		if volume.Source == "" {
			return invalid(fmt.Sprintf("volumes[%d].source", i), "is required")
		}
		if strings.TrimSpace(volume.Source) != volume.Source ||
			strings.ContainsAny(volume.Source, "\x00\r\n\t ") {
			return invalid(fmt.Sprintf("volumes[%d].source", i), "contains invalid characters")
		}

		mountType := strings.ToLower(volume.Type)
		switch mountType {
		case "":
			// Infer in the Docker adapter from the source path.
		case "bind":
			if !strings.HasPrefix(volume.Source, "/") {
				return invalid(fmt.Sprintf("volumes[%d].source", i), "must be an absolute host path for bind mounts")
			}
		case "volume":
			if strings.Contains(volume.Source, "/") {
				return invalid(fmt.Sprintf("volumes[%d].source", i), "must be a volume name")
			}
		default:
			return invalid(fmt.Sprintf("volumes[%d].type", i), "must be bind or volume")
		}
	}
	return nil
}

// ValidateLimits validates basic CPU and memory limits. Zero means no
// limit.
func ValidateLimits(nanoCPUs, memoryBytes int64) error {
	if nanoCPUs < 0 {
		return invalid("cpu_limit_nano", "must not be negative")
	}
	if nanoCPUs > MaxNanoCPUs {
		return invalid("cpu_limit_nano", "is too large")
	}
	if memoryBytes < 0 {
		return invalid("memory_limit_bytes", "must not be negative")
	}
	if memoryBytes > 0 && memoryBytes < MinMemoryLimitBytes {
		return invalid("memory_limit_bytes", "must be at least %d bytes", MinMemoryLimitBytes)
	}
	if memoryBytes > MaxMemoryLimitBytes {
		return invalid("memory_limit_bytes", "is too large")
	}
	return nil
}

// ValidateImageRepo validates an image repository without a tag or
// digest. The deployment supplies the image tag separately.
func ValidateImageRepo(repo string) error {
	if repo == "" {
		return invalid("image_repo", "is required")
	}
	if len(repo) > maxImageReferenceLength {
		return invalid("image_repo", "is too long")
	}
	if strings.TrimSpace(repo) != repo ||
		strings.ContainsAny(repo, "\x00\r\n\t ") ||
		strings.Contains(repo, "://") {
		return invalid("image_repo", "must be a valid Docker image repository")
	}
	named, err := reference.ParseNormalizedNamed(repo)
	if err != nil {
		return invalid("image_repo", "must be a valid Docker image repository")
	}
	if _, tagged := named.(reference.Tagged); tagged {
		return invalid("image_repo", "must not include a tag")
	}
	if _, digested := named.(reference.Digested); digested {
		return invalid("image_repo", "must not include a digest")
	}
	return nil
}

// ValidateImage validates a composed repository:tag image reference.
func ValidateImage(image string) error {
	if image == "" {
		return invalid("image", "is required")
	}
	if len(image) > maxImageReferenceLength {
		return invalid("image", "is too long")
	}
	if strings.TrimSpace(image) != image ||
		strings.ContainsAny(image, "\x00\r\n\t ") ||
		strings.Contains(image, "://") {
		return invalid("image", "must be a valid Docker image reference")
	}
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return invalid("image", "must be a valid Docker image reference")
	}
	if _, tagged := named.(reference.Tagged); !tagged {
		return invalid("image", "must include an explicit tag")
	}
	if _, digested := named.(reference.Digested); digested {
		return invalid("image", "must not include a digest")
	}
	return nil
}

// ValidateImageTag validates an image tag.
func ValidateImageTag(tag string) error {
	if tag == "" {
		return invalid("image_tag", "is required")
	}
	if !imageTagPattern.MatchString(tag) {
		return invalid("image_tag", "must be a valid Docker image tag")
	}
	return nil
}

// ComposeImage validates and composes repo:tag.
func ComposeImage(repo, tag string) (string, error) {
	if err := ValidateImageRepo(repo); err != nil {
		return "", err
	}
	if err := ValidateImageTag(tag); err != nil {
		return "", err
	}
	image := repo + ":" + tag
	if err := ValidateImage(image); err != nil {
		return "", err
	}
	return image, nil
}

// ValidateIdentityFields validates the project and deployment ID fields
// used in Docker labels and deterministic container names.
func ValidateIdentityFields(projectID, deploymentID string) error {
	if err := validateIdentityField("project_id", projectID); err != nil {
		return err
	}
	return validateIdentityField("deployment_id", deploymentID)
}

func validateIdentityField(field, value string) error {
	if value == "" {
		return invalid(field, "is required")
	}
	if len(value) > maxIdentityFieldLength {
		return invalid(field, "is too long")
	}
	if !isAlphaNumeric(value[0]) {
		return invalid(field, "must start with an alphanumeric character")
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if !isAlphaNumeric(c) && c != '_' && c != '.' && c != '-' {
			return invalid(field, "contains invalid characters")
		}
	}
	return nil
}

func isAlphaNumeric(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9')
}

// ValidateContainerID validates a Docker container ID/reference reported
// by an agent. It accepts the safe identifier subset used for container
// names and Docker IDs without allowing paths or whitespace.
func ValidateContainerID(id string) error {
	if id == "" {
		return invalid("container_id", "is required")
	}
	if len(id) > 256 {
		return invalid("container_id", "is too long")
	}
	if !isAlphaNumeric(id[0]) {
		return invalid("container_id", "must start with an alphanumeric character")
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !isAlphaNumeric(c) && c != '_' && c != '.' && c != '-' {
			return invalid("container_id", "contains invalid characters")
		}
	}
	return nil
}

// ValidateReportedContainerIdentity validates a paired container ID and
// deterministic container name reported for a project/deployment.
func ValidateReportedContainerIdentity(
	projectID string,
	deploymentID string,
	containerID string,
	containerName string,
) error {
	if containerID == "" {
		return invalid("container_id", "is required when container_name is set")
	}
	if containerName == "" {
		return invalid("container_name", "is required when container_id is set")
	}
	if err := ValidateContainerID(containerID); err != nil {
		return err
	}
	expectedName, err := ContainerName(projectID, deploymentID)
	if err != nil {
		return err
	}
	if containerName != expectedName {
		return invalid("container_name", "does not match deployment identity")
	}
	return nil
}

// ContainerName derives the deterministic Docker container name for a
// deployment identity. dockshift-agent and dockshift-server use the same
// derivation so reported identity can be verified server-side.
func ContainerName(projectID, deploymentID string) (string, error) {
	if err := ValidateIdentityFields(projectID, deploymentID); err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(projectID + "\x00" + deploymentID))
	return fmt.Sprintf(
		"dockshift-%s-%s-%s",
		projectID,
		deploymentID,
		hex.EncodeToString(hash[:6]),
	), nil
}

// EffectivePorts returns configured ports, falling back to the legacy
// project container_port published as <container_port>/tcp when no
// explicit port mappings are configured. HostPort 0 asks Docker to
// allocate an available host port.
func EffectivePorts(ports []PortMapping, legacyContainerPort int) ([]PortMapping, error) {
	if len(ports) > 0 {
		if err := ValidatePorts(ports); err != nil {
			return nil, err
		}
		return append([]PortMapping(nil), ports...), nil
	}
	if legacyContainerPort < 1 || legacyContainerPort > 65535 {
		return nil, invalid("ports", "legacy container_port must be between 1 and 65535")
	}
	return []PortMapping{{
		ContainerPort: legacyContainerPort,
		HostPort:      0,
		HostIP:        "",
	}}, nil
}

// ParsePortsJSON parses and validates a projects.ports_json value.
func ParsePortsJSON(raw string) ([]PortMapping, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []PortMapping{}, nil
	}
	var ports []PortMapping
	if err := decodeStrictJSON(trimmed, &ports); err != nil {
		return nil, invalid("ports_json", "must be a JSON array of port mappings")
	}
	if ports == nil {
		ports = []PortMapping{}
	}
	if err := ValidatePorts(ports); err != nil {
		return nil, err
	}
	return ports, nil
}

// ParseVolumesJSON parses and validates a projects.volumes_json value.
func ParseVolumesJSON(raw string) ([]VolumeMapping, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []VolumeMapping{}, nil
	}
	var volumes []VolumeMapping
	if err := decodeStrictJSON(trimmed, &volumes); err != nil {
		return nil, invalid("volumes_json", "must be a JSON array of volume mappings")
	}
	if volumes == nil {
		volumes = []VolumeMapping{}
	}
	if err := ValidateVolumes(volumes); err != nil {
		return nil, err
	}
	return volumes, nil
}

// MarshalPortsJSON encodes port mappings as canonical JSON.
func MarshalPortsJSON(ports []PortMapping) (string, error) {
	if ports == nil {
		ports = []PortMapping{}
	}
	if err := ValidatePorts(ports); err != nil {
		return "", err
	}
	data, err := json.Marshal(ports)
	if err != nil {
		return "", invalid("ports_json", "could not be encoded")
	}
	return string(data), nil
}

// MarshalVolumesJSON encodes volume mappings as canonical JSON.
func MarshalVolumesJSON(volumes []VolumeMapping) (string, error) {
	if volumes == nil {
		volumes = []VolumeMapping{}
	}
	if err := ValidateVolumes(volumes); err != nil {
		return "", err
	}
	data, err := json.Marshal(volumes)
	if err != nil {
		return "", invalid("volumes_json", "could not be encoded")
	}
	return string(data), nil
}

// ParseHealthcheckJSON parses and validates a projects.healthcheck_json
// value. An empty string or null represents a disabled health check.
func ParseHealthcheckJSON(raw string) (Healthcheck, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Healthcheck{}, nil
	}
	var healthcheck Healthcheck
	if err := decodeStrictJSON(trimmed, &healthcheck); err != nil {
		return Healthcheck{}, invalid(
			"healthcheck_json",
			"must be a JSON object describing health check configuration",
		)
	}
	if err := ValidateHealthcheck(healthcheck); err != nil {
		return Healthcheck{}, err
	}
	return healthcheck, nil
}

// MarshalHealthcheckJSON encodes a health check configuration as canonical
// JSON. Disabled configurations are still encoded explicitly.
func MarshalHealthcheckJSON(healthcheck Healthcheck) (string, error) {
	if err := ValidateHealthcheck(healthcheck); err != nil {
		return "", err
	}
	data, err := json.Marshal(healthcheck)
	if err != nil {
		return "", invalid("healthcheck_json", "could not be encoded")
	}
	return string(data), nil
}

// ResolveProjectHealthcheck resolves the effective health check
// configuration for a stored project. A non-empty healthcheck_json is
// authoritative. Legacy projects with an empty healthcheck_json derive an
// enabled HTTP health check from healthcheck_path, healthcheck_timeout_sec,
// and container_port using conservative interval/retry/status defaults. A
// project with no explicit and no legacy health check fields resolves to a
// disabled health check.
func ResolveProjectHealthcheck(
	rawJSON string,
	legacyPath string,
	legacyTimeoutSec int,
	legacyContainerPort int,
) (Healthcheck, error) {
	if strings.TrimSpace(rawJSON) != "" {
		return ParseHealthcheckJSON(rawJSON)
	}
	if strings.TrimSpace(legacyPath) == "" && legacyTimeoutSec == 0 {
		return Healthcheck{}, nil
	}
	healthcheck := Healthcheck{
		Enabled:            true,
		Type:               HealthcheckTypeHTTP,
		TimeoutSeconds:     legacyTimeoutSec,
		IntervalSeconds:    DefaultHealthcheckIntervalSeconds,
		FailureThreshold:   DefaultHealthcheckFailureThreshold,
		HTTPPath:           legacyPath,
		HTTPPort:           legacyContainerPort,
		HTTPExpectedStatus: DefaultHealthcheckHTTPExpectedStatus,
	}
	if err := ValidateHealthcheck(healthcheck); err != nil {
		return Healthcheck{}, err
	}
	return healthcheck, nil
}

func decodeStrictJSON(raw string, destination any) error {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON")
		}
		return err
	}
	return nil
}
