package docker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

// RegistryAuth contains optional registry credentials for an image pull.
// Secret fields are redacted by String/GoString and are sent to the Docker
// daemon only in the encoded X-Registry-Auth header; they are never logged
// or included in returned errors.
type RegistryAuth struct {
	Username      string
	Password      string
	ServerAddress string
	IdentityToken string
	RegistryToken string
}

func (a RegistryAuth) String() string {
	return fmt.Sprintf(
		"RegistryAuth{ServerAddress:%q, Username:%q, Password:%q, IdentityToken:%q, RegistryToken:%q}",
		a.ServerAddress,
		a.Username,
		"[REDACTED]",
		"[REDACTED]",
		"[REDACTED]",
	)
}

func (a RegistryAuth) GoString() string {
	return a.String()
}

// PullImageRequest describes an image pull operation.
type PullImageRequest struct {
	Image string
	Auth  *RegistryAuth
}

func (r PullImageRequest) String() string {
	auth := "<nil>"
	if r.Auth != nil {
		auth = r.Auth.String()
	}
	return fmt.Sprintf("PullImageRequest{Image:%q, Auth:%s}", r.Image, auth)
}

// PullImage pulls an image from a registry through the Docker daemon,
// waits for the pull stream to finish, and always closes the response
// stream. Registry authentication is optional.
func (a *Adapter) PullImage(ctx context.Context, request PullImageRequest) error {
	if err := a.ready("pull"); err != nil {
		return err
	}
	if err := validatePullImageRequest(request); err != nil {
		return err
	}

	encodedAuth, err := encodeRegistryAuth(request.Auth)
	if err != nil {
		return err
	}

	opCtx, cancel := a.operationContext(ctx, a.cfg.PullTimeout)
	defer cancel()

	response, err := a.engine.ImagePull(opCtx, request.Image, client.ImagePullOptions{
		RegistryAuth: encodedAuth,
	})
	if err != nil {
		if response != nil {
			_ = response.Close()
		}
		return classifyError(opCtx, "pull", ErrImagePullFailed, err)
	}
	if response == nil {
		return newError(
			"pull",
			ErrImagePullFailed,
			errors.New("docker daemon returned an empty image pull response"),
		)
	}

	var closeOnce sync.Once
	var closeErr error
	closeResponse := func() error {
		closeOnce.Do(func() {
			closeErr = response.Close()
		})
		return closeErr
	}
	stopCancel := context.AfterFunc(opCtx, func() {
		_ = closeResponse()
	})
	defer stopCancel()

	waitErr := response.Wait(opCtx)
	stopCancel()
	responseCloseErr := closeResponse()

	if waitErr != nil {
		return classifyError(opCtx, "pull", ErrImagePullFailed, waitErr)
	}
	if responseCloseErr != nil {
		return classifyError(opCtx, "pull", ErrImagePullFailed, responseCloseErr)
	}
	return nil
}

// ValidatePullImageRequest validates a pull request without contacting
// the Docker daemon.
func ValidatePullImageRequest(request PullImageRequest) error {
	return validatePullImageRequest(request)
}

func validatePullImageRequest(request PullImageRequest) error {
	if err := validateImageReference(request.Image); err != nil {
		return invalidRequest("pull", "image: %s", err.Error())
	}
	if request.Auth != nil {
		if err := validateRegistryAuth(*request.Auth); err != nil {
			return invalidRequest("pull", "registry auth: %s", err.Error())
		}
	}
	return nil
}

func validateRegistryAuth(auth RegistryAuth) error {
	if auth.Username == "" &&
		auth.Password == "" &&
		auth.ServerAddress == "" &&
		auth.IdentityToken == "" &&
		auth.RegistryToken == "" {
		return errors.New("must include at least one credential field")
	}
	if err := validateAuthField(auth.ServerAddress); err != nil {
		return fmt.Errorf("server address %s", err.Error())
	}
	if err := validateAuthField(auth.Username); err != nil {
		return fmt.Errorf("username %s", err.Error())
	}
	if err := validateNoControl("password", auth.Password); err != nil {
		return err
	}
	if err := validateNoControl("identity token", auth.IdentityToken); err != nil {
		return err
	}
	if err := validateNoControl("registry token", auth.RegistryToken); err != nil {
		return err
	}
	return nil
}

func validateAuthField(value string) error {
	if value == "" {
		return nil
	}
	return validateNoControl("value", value)
}

func validateNoControl(field, value string) error {
	if strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("%s must not contain control characters", field)
	}
	return nil
}

func encodeRegistryAuth(auth *RegistryAuth) (string, error) {
	if auth == nil {
		return "", nil
	}
	encoded, err := authconfig.Encode(registry.AuthConfig{
		Username:      auth.Username,
		Password:      auth.Password,
		ServerAddress: auth.ServerAddress,
		IdentityToken: auth.IdentityToken,
		RegistryToken: auth.RegistryToken,
	})
	if err != nil {
		return "", newError(
			"pull",
			ErrInvalidRequest,
			errors.New("failed to encode registry authentication"),
		)
	}
	return encoded, nil
}
