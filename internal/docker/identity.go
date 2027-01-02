package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

const (
	LabelManaged      = "dockshift.managed"
	LabelManagedBy    = "dockshift.managed-by"
	LabelProjectID    = "dockshift.project-id"
	LabelDeploymentID = "dockshift.deployment-id"
	// LabelConfigDigest records a SHA-256 digest of the supported,
	// non-secret container configuration and environment key names.
	// Environment values are never included in the label.
	LabelConfigDigest = "dockshift.config-sha256"

	ManagedByValue = "dockshift-agent"
)

// ContainerIdentity identifies a DockShift deployment workload on a node.
// Both IDs must match the adapter's safe identifier rules.
type ContainerIdentity struct {
	ProjectID    string
	DeploymentID string
}

func (i ContainerIdentity) String() string {
	return fmt.Sprintf(
		"ContainerIdentity{ProjectID:%q, DeploymentID:%q}",
		i.ProjectID,
		i.DeploymentID,
	)
}

// ContainerName derives a deterministic, collision-resistant Docker
// container name from the deployment identity. The name includes the
// project/deployment IDs for operator readability and a short hash so
// ambiguous ID combinations cannot collide.
func ContainerName(identity ContainerIdentity) (string, error) {
	if err := validateContainerIdentity(identity); err != nil {
		return "", invalidRequest("container-name", "%s", err.Error())
	}
	return deterministicContainerName(identity), nil
}

func deterministicContainerName(identity ContainerIdentity) string {
	hash := sha256.Sum256([]byte(identity.ProjectID + "\x00" + identity.DeploymentID))
	return fmt.Sprintf(
		"dockshift-%s-%s-%s",
		identity.ProjectID,
		identity.DeploymentID,
		hex.EncodeToString(hash[:6]),
	)
}

func ownershipLabels(identity ContainerIdentity) map[string]string {
	return map[string]string{
		LabelManaged:      "true",
		LabelManagedBy:    ManagedByValue,
		LabelProjectID:    identity.ProjectID,
		LabelDeploymentID: identity.DeploymentID,
	}
}

func ownedIdentity(labels map[string]string) (ContainerIdentity, bool) {
	if len(labels) == 0 {
		return ContainerIdentity{}, false
	}
	if labels[LabelManaged] != "true" || labels[LabelManagedBy] != ManagedByValue {
		return ContainerIdentity{}, false
	}

	identity := ContainerIdentity{
		ProjectID:    labels[LabelProjectID],
		DeploymentID: labels[LabelDeploymentID],
	}
	if err := validateContainerIdentity(identity); err != nil {
		return ContainerIdentity{}, false
	}
	return identity, true
}
