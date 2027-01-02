package integration_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
)

func newTestEncryptor(t *testing.T) *security.Encryptor {
	t.Helper()

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("generate encryption key: %v", err)
	}
	encryptor, err := security.NewEncryptor(
		base64.StdEncoding.EncodeToString(key),
	)
	if err != nil {
		t.Fatalf("NewEncryptor() error = %v", err)
	}
	return encryptor
}

func validContainerConfigProject(
	id string,
	nodeID string,
	name string,
) repository.Project {
	return repository.Project{
		ID:                    id,
		NodeID:                nodeID,
		Name:                  name,
		ImageRepo:             "ghcr.io/example/" + name,
		DefaultTag:            "v1",
		ContainerPort:         8080,
		Domain:                name + ".example.com",
		HealthcheckPath:       "/health",
		HealthcheckTimeoutSec: 30,
		PortsJSON: `[
			{"container_port":9000,"host_port":19000,"host_ip":"127.0.0.1"}
		]`,
		VolumesJSON: `[
			{"type":"bind","source":"/srv/data","target":"/data","read_only":true}
		]`,
		CPULimitNano:     250_000_000,
		MemoryLimitBytes: 64 * 1024 * 1024,
	}
}

func createEncryptedEnvVar(
	t *testing.T,
	repo *repository.EnvVarRepository,
	encryptor *security.Encryptor,
	id string,
	projectID string,
	key string,
	value string,
	isSecret bool,
) string {
	t.Helper()

	encrypted, err := encryptor.Encrypt(value)
	if err != nil {
		t.Fatalf("encrypt env var %s: %v", key, err)
	}
	if err := repo.Create(context.Background(), repository.EnvVar{
		ID:             id,
		ProjectID:      projectID,
		KeyName:        key,
		ValueEncrypted: encrypted,
		IsSecret:       isSecret,
	}); err != nil {
		t.Fatalf("create env var %s: %v", key, err)
	}
	return encrypted
}

func TestProjectServiceContainerConfigPersistenceAndValidation(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()
	createTestNode(t, db, "node-1")
	projectRepo := repository.NewProjectRepository(db)
	projectService := service.NewProjectService(projectRepo)

	valid := validContainerConfigProject("project-config", "node-1", "config-app")
	if err := projectService.Create(ctx, valid); err != nil {
		t.Fatalf("Create(valid) error = %v", err)
	}

	stored, err := projectService.FindByID(ctx, valid.ID)
	if err != nil {
		t.Fatalf("FindByID(valid) error = %v", err)
	}
	if stored.ImageRepo != valid.ImageRepo ||
		stored.CPULimitNano != valid.CPULimitNano ||
		stored.MemoryLimitBytes != valid.MemoryLimitBytes {
		t.Errorf("stored project config = %+v", stored)
	}
	storedPorts, err := containerconfig.ParsePortsJSON(stored.PortsJSON)
	if err != nil {
		t.Fatalf("stored ports_json invalid: %v (%q)", err, stored.PortsJSON)
	}
	wantPorts := []containerconfig.PortMapping{{
		ContainerPort: 9000,
		HostPort:      19000,
		HostIP:        "127.0.0.1",
	}}
	if !reflect.DeepEqual(storedPorts, wantPorts) {
		t.Errorf("stored ports = %+v, want %+v", storedPorts, wantPorts)
	}
	storedVolumes, err := containerconfig.ParseVolumesJSON(stored.VolumesJSON)
	if err != nil {
		t.Fatalf("stored volumes_json invalid: %v (%q)", err, stored.VolumesJSON)
	}
	wantVolumes := []containerconfig.VolumeMapping{{
		Type:     "bind",
		Source:   "/srv/data",
		Target:   "/data",
		ReadOnly: true,
	}}
	if !reflect.DeepEqual(storedVolumes, wantVolumes) {
		t.Errorf("stored volumes = %+v, want %+v", storedVolumes, wantVolumes)
	}

	defaults := validContainerConfigProject("project-defaults", "node-1", "default-app")
	defaults.PortsJSON = ""
	defaults.VolumesJSON = ""
	defaults.CPULimitNano = 0
	defaults.MemoryLimitBytes = 0
	if err := projectService.Create(ctx, defaults); err != nil {
		t.Fatalf("Create(defaults) error = %v", err)
	}
	storedDefaults, err := projectService.FindByID(ctx, defaults.ID)
	if err != nil {
		t.Fatalf("FindByID(defaults) error = %v", err)
	}
	if storedDefaults.PortsJSON != "[]" || storedDefaults.VolumesJSON != "[]" {
		t.Errorf(
			"default JSON columns = (%q, %q), want canonical empty arrays",
			storedDefaults.PortsJSON,
			storedDefaults.VolumesJSON,
		)
	}
	if storedDefaults.CPULimitNano != 0 || storedDefaults.MemoryLimitBytes != 0 {
		t.Errorf(
			"default limits = (%d, %d), want (0, 0)",
			storedDefaults.CPULimitNano,
			storedDefaults.MemoryLimitBytes,
		)
	}

	invalidCases := []struct {
		name   string
		mutate func(*repository.Project)
	}{
		{
			name:   "invalid image repo with tag",
			mutate: func(p *repository.Project) { p.ImageRepo = "ghcr.io/example/app:v1" },
		},
		{
			name:   "invalid image repo URL",
			mutate: func(p *repository.Project) { p.ImageRepo = "https://ghcr.io/example/app" },
		},
		{
			name:   "negative cpu limit",
			mutate: func(p *repository.Project) { p.CPULimitNano = -1 },
		},
		{
			name:   "cpu limit too large",
			mutate: func(p *repository.Project) { p.CPULimitNano = containerconfig.MaxNanoCPUs + 1 },
		},
		{
			name:   "memory limit below minimum",
			mutate: func(p *repository.Project) { p.MemoryLimitBytes = containerconfig.MinMemoryLimitBytes - 1 },
		},
		{
			name:   "memory limit too large",
			mutate: func(p *repository.Project) { p.MemoryLimitBytes = containerconfig.MaxMemoryLimitBytes + 1 },
		},
		{
			name:   "malformed ports json",
			mutate: func(p *repository.Project) { p.PortsJSON = `{` },
		},
		{
			name:   "invalid port mapping",
			mutate: func(p *repository.Project) { p.PortsJSON = `[{"container_port":0,"host_port":0,"host_ip":""}]` },
		},
		{
			name:   "ports json unknown field",
			mutate: func(p *repository.Project) { p.PortsJSON = `[{"container_port":80,"extra":true}]` },
		},
		{
			name:   "invalid volume target",
			mutate: func(p *repository.Project) { p.VolumesJSON = `[{"type":"bind","source":"/data","target":"relative"}]` },
		},
		{
			name:   "volumes json unknown field",
			mutate: func(p *repository.Project) { p.VolumesJSON = `[{"source":"/data","target":"/data","extra":true}]` },
		},
	}

	for _, tt := range invalidCases {
		t.Run(tt.name, func(t *testing.T) {
			project := validContainerConfigProject(
				"project-invalid",
				"node-1",
				"invalid-app",
			)
			tt.mutate(&project)
			err := projectService.Create(ctx, project)
			if err == nil {
				t.Fatal("Create() accepted invalid project container config")
			}
			if !errors.Is(err, containerconfig.ErrInvalidConfig) {
				t.Errorf("Create() error = %v, want ErrInvalidConfig", err)
			}
		})
	}
	if _, err := projectRepo.FindByID(ctx, "project-invalid"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("invalid project rows were persisted: FindByID error = %v", err)
	}

	// Repository-level create also validates JSON/limits and canonicalizes
	// empty JSON without requiring the service layer.
	repositoryDefaults := validContainerConfigProject("repo-defaults", "node-1", "repo-default-app")
	repositoryDefaults.PortsJSON = ""
	repositoryDefaults.VolumesJSON = ""
	if err := projectRepo.Create(ctx, repositoryDefaults); err != nil {
		t.Fatalf("repository Create(defaults) error = %v", err)
	}
	storedRepositoryDefaults, err := projectRepo.FindByID(ctx, repositoryDefaults.ID)
	if err != nil {
		t.Fatalf("repository FindByID(defaults) error = %v", err)
	}
	if storedRepositoryDefaults.PortsJSON != "[]" ||
		storedRepositoryDefaults.VolumesJSON != "[]" {
		t.Errorf("repository default columns = %+v", storedRepositoryDefaults)
	}

	invalidRepository := validContainerConfigProject("repo-invalid", "node-1", "repo-invalid-app")
	invalidRepository.PortsJSON = `{`
	if err := projectRepo.Create(ctx, invalidRepository); !errors.Is(err, containerconfig.ErrInvalidConfig) {
		t.Errorf("repository Create(invalid) error = %v, want ErrInvalidConfig", err)
	}
	if _, err := projectRepo.FindByID(ctx, "repo-invalid"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("invalid repository row was persisted: %v", err)
	}
}

func assertTaskStillUnclaimed(
	t *testing.T,
	env *agentTaskTestEnv,
	taskID string,
	deploymentID string,
) {
	t.Helper()

	taskRecord, err := env.tasks.FindByID(env.ctx, taskID)
	if err != nil {
		t.Fatalf("find task %s: %v", taskID, err)
	}
	if taskRecord.Status != "pending" || taskRecord.Attempt != 0 {
		t.Errorf("task after failed claim = %+v, want pending attempt 0", taskRecord)
	}
	if taskRecord.LeaseToken.Valid || taskRecord.LeaseExpiresAt.Valid {
		t.Errorf("task after failed claim retains lease: %+v", taskRecord)
	}

	deploymentRecord := mustFindDeployment(t, env, deploymentID)
	if deploymentRecord.State != deployment.StateQueued ||
		deploymentRecord.StateVersion != 0 {
		t.Errorf("deployment after failed claim = %+v, want queued v0", deploymentRecord)
	}
}

func TestAgentTaskPollContainerConfigEnvDecryption(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	encryptor := newTestEncryptor(t)
	envRepo := repository.NewEnvVarRepository(env.db)

	project := validContainerConfigProject("project-config", "node-1", "config-app")
	if err := env.projects.Create(env.ctx, project); err != nil {
		t.Fatalf("create project config: %v", err)
	}

	createEncryptedEnvVar(
		t, envRepo, encryptor, "env-z", project.ID,
		"Z_SECRET", "secret-z-value", true,
	)
	createEncryptedEnvVar(
		t, envRepo, encryptor, "env-a", project.ID,
		"A_PUBLIC", "plain-a-value", false,
	)

	taskService := service.NewAgentTaskService(
		env.tasks,
		env.deployments,
		env.projects,
		service.WithAgentTaskClock(env.clock.Now),
		service.WithAgentTaskEnvConfig(envRepo, encryptor),
	)
	createTaskFixture(
		t,
		env,
		"task-config",
		"deploy-config",
		project.ID,
		"node-1",
		"2026-01-01 00:00:01",
	)

	assignment, err := taskService.Poll(env.ctx, "node-1")
	if err != nil {
		t.Fatalf("Poll() error = %v", err)
	}
	if assignment == nil {
		t.Fatal("Poll() returned nil assignment")
	}
	if assignment.TaskID != "task-config" ||
		assignment.DeploymentID != "deploy-config" ||
		assignment.ProjectID != project.ID ||
		assignment.ImageTag != "v1" ||
		assignment.DeploymentState != deployment.StateQueued ||
		assignment.DeploymentStateVersion != 0 {
		t.Errorf("unexpected assignment metadata: %+v", assignment)
	}

	config := assignment.Config
	if config.ImageRepo != project.ImageRepo ||
		config.CPULimitNano != project.CPULimitNano ||
		config.MemoryLimitBytes != project.MemoryLimitBytes {
		t.Errorf("assignment config = %+v", config)
	}
	wantPorts := []containerconfig.PortMapping{{
		ContainerPort: 9000,
		HostPort:      19000,
		HostIP:        "127.0.0.1",
	}}
	if !reflect.DeepEqual(config.Ports, wantPorts) {
		t.Errorf("assignment ports = %+v, want %+v", config.Ports, wantPorts)
	}
	wantVolumes := []containerconfig.VolumeMapping{{
		Type:     "bind",
		Source:   "/srv/data",
		Target:   "/data",
		ReadOnly: true,
	}}
	if !reflect.DeepEqual(config.Volumes, wantVolumes) {
		t.Errorf("assignment volumes = %+v, want %+v", config.Volumes, wantVolumes)
	}
	wantEnv := []containerconfig.EnvVar{
		{Key: "A_PUBLIC", Value: "plain-a-value"},
		{Key: "Z_SECRET", Value: "secret-z-value"},
	}
	if !reflect.DeepEqual(config.Env, wantEnv) {
		t.Errorf("assignment env = %+v, want sorted decrypted env %+v", config.Env, wantEnv)
	}
	if strings.Contains(config.String(), "secret-z-value") ||
		strings.Contains(fmt.Sprintf("%s", config), "plain-a-value") {
		t.Errorf("config String() leaked environment value: %q", config.String())
	}
	if strings.Contains(config.Env[1].String(), "secret-z-value") {
		t.Errorf("EnvVar String() leaked value: %q", config.Env[1].String())
	}
}

func TestAgentTaskPollConfigErrorsRollBackClaim(t *testing.T) {
	t.Run("invalid stored project ports json", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		if _, err := env.db.ExecContext(
			env.ctx,
			`UPDATE projects SET ports_json = ? WHERE id = ?`,
			"not-json",
			"project-1",
		); err != nil {
			t.Fatalf("corrupt project ports_json: %v", err)
		}
		createTaskFixture(
			t,
			env,
			"task-invalid-config",
			"deploy-invalid-config",
			"project-1",
			"node-1",
			"2026-01-01 00:00:01",
		)

		assignment, err := env.taskService.Poll(env.ctx, "node-1")
		if err == nil {
			t.Fatal("Poll() accepted invalid stored project config")
		}
		if assignment != nil {
			t.Errorf("Poll() returned assignment on error: %+v", assignment)
		}
		if !strings.Contains(err.Error(), "ports configuration") {
			t.Errorf("Poll() error = %v, want ports configuration error", err)
		}
		assertTaskStillUnclaimed(t, env, "task-invalid-config", "deploy-invalid-config")
	})

	t.Run("environment decryption failure", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		encryptor := newTestEncryptor(t)
		envRepo := repository.NewEnvVarRepository(env.db)
		const badCiphertext = "v1:not-valid-ciphertext"
		if err := envRepo.Create(env.ctx, repository.EnvVar{
			ID:             "env-broken",
			ProjectID:      "project-1",
			KeyName:        "BROKEN_SECRET",
			ValueEncrypted: badCiphertext,
			IsSecret:       true,
		}); err != nil {
			t.Fatalf("create broken env var: %v", err)
		}
		taskService := service.NewAgentTaskService(
			env.tasks,
			env.deployments,
			env.projects,
			service.WithAgentTaskClock(env.clock.Now),
			service.WithAgentTaskEnvConfig(envRepo, encryptor),
		)
		createTaskFixture(
			t,
			env,
			"task-decrypt",
			"deploy-decrypt",
			"project-1",
			"node-1",
			"2026-01-01 00:00:01",
		)

		assignment, err := taskService.Poll(env.ctx, "node-1")
		if err == nil {
			t.Fatal("Poll() accepted undecryptable environment variable")
		}
		if assignment != nil {
			t.Errorf("Poll() returned assignment on error: %+v", assignment)
		}
		if !strings.Contains(err.Error(), `decrypt environment variable "BROKEN_SECRET"`) {
			t.Errorf("Poll() error = %v, want env decryption context", err)
		}
		if strings.Contains(err.Error(), badCiphertext) {
			t.Errorf("Poll() error leaked ciphertext: %v", err)
		}
		assertTaskStillUnclaimed(t, env, "task-decrypt", "deploy-decrypt")
	})

	t.Run("incomplete environment configuration", func(t *testing.T) {
		env := newAgentTaskTestEnv(t)
		envRepo := repository.NewEnvVarRepository(env.db)
		taskService := service.NewAgentTaskService(
			env.tasks,
			env.deployments,
			env.projects,
			service.WithAgentTaskClock(env.clock.Now),
			service.WithAgentTaskEnvConfig(envRepo, nil),
		)
		createTaskFixture(
			t,
			env,
			"task-incomplete",
			"deploy-incomplete",
			"project-1",
			"node-1",
			"2026-01-01 00:00:01",
		)

		assignment, err := taskService.Poll(env.ctx, "node-1")
		if err == nil {
			t.Fatal("Poll() accepted incomplete env configuration wiring")
		}
		if assignment != nil {
			t.Errorf("Poll() returned assignment on error: %+v", assignment)
		}
		if !strings.Contains(err.Error(), "environment configuration is incomplete") {
			t.Errorf("Poll() error = %v, want incomplete config error", err)
		}
		assertTaskStillUnclaimed(t, env, "task-incomplete", "deploy-incomplete")
	})
}

type containerConfigHTTPEnv struct {
	*agentTaskHTTPEnv
	encryptor *security.Encryptor
	envVars   *repository.EnvVarRepository
}

func setupContainerConfigHTTPServer(
	t *testing.T,
) *containerConfigHTTPEnv {
	t.Helper()

	env := newAgentTaskTestEnv(t)
	encryptor := newTestEncryptor(t)
	envVars := repository.NewEnvVarRepository(env.db)
	taskService := service.NewAgentTaskService(
		env.tasks,
		env.deployments,
		env.projects,
		service.WithAgentTaskClock(env.clock.Now),
		service.WithAgentTaskEnvConfig(envVars, encryptor),
	)
	env.taskService = taskService

	tokens := make(map[string]string, 2)
	for _, nodeID := range []string{"node-1", "node-2"} {
		raw, err := security.GenerateAgentToken()
		if err != nil {
			t.Fatalf("generate agent token: %v", err)
		}
		hash, err := security.HashAgentToken(raw)
		if err != nil {
			t.Fatalf("hash agent token: %v", err)
		}
		if _, err := env.db.ExecContext(
			env.ctx,
			`UPDATE nodes SET agent_token_hash = ? WHERE id = ?`,
			hash,
			nodeID,
		); err != nil {
			t.Fatalf("set node %s token hash: %v", nodeID, err)
		}
		tokens[nodeID] = raw
	}

	nodes := service.NewNodeService(repository.NewNodeRepository(env.db))
	server := httptest.NewServer(
		router.NewWithDeploymentState(
			nil,
			security.NewTokenManager(24*time.Hour),
			nil,
			nodes,
			taskService,
			env.stateService,
		),
	)
	t.Cleanup(server.Close)

	return &containerConfigHTTPEnv{
		agentTaskHTTPEnv: &agentTaskHTTPEnv{
			agentTaskTestEnv: env,
			server:           server,
			tokens:           tokens,
		},
		encryptor: encryptor,
		envVars:   envVars,
	}
}

func TestAgentTaskHTTPPollDeliversConfigWithEnvValues(t *testing.T) {
	env := setupContainerConfigHTTPServer(t)

	project := validContainerConfigProject("project-http-config", "node-1", "http-config-app")
	if err := service.NewProjectService(env.projects).Create(env.ctx, project); err != nil {
		t.Fatalf("create project: %v", err)
	}
	encryptedZ := createEncryptedEnvVar(
		t, env.envVars, env.encryptor, "env-http-z", project.ID,
		"Z_SECRET", "secret-z-value", true,
	)
	_ = createEncryptedEnvVar(
		t, env.envVars, env.encryptor, "env-http-a", project.ID,
		"A_PUBLIC", "plain-a-value", false,
	)

	createTaskFixture(
		t,
		env.agentTaskTestEnv,
		"task-http-config",
		"deploy-http-config",
		project.ID,
		"node-1",
		"2026-01-01 00:00:01",
	)

	status, headers, body := env.doPost(
		t,
		"/api/v1/agent/tasks/poll",
		"",
		env.tokens["node-1"],
	)
	if status != http.StatusOK {
		t.Fatalf("poll status = %d, want 200; body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("poll Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	if !strings.Contains(headers.Get("Content-Type"), "application/json") {
		t.Errorf("poll Content-Type = %q", headers.Get("Content-Type"))
	}
	if strings.Contains(fmt.Sprint(headers), "secret-z-value") {
		t.Errorf("poll headers leaked env secret: %v", headers)
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode poll payload: %v", err)
	}
	for _, forbidden := range []string{"env", "env_vars", "environment"} {
		if _, ok := payload[forbidden]; ok {
			t.Errorf("poll payload unexpectedly contains top-level %q", forbidden)
		}
	}

	configPayload, ok := payload["config"].(map[string]any)
	if !ok {
		t.Fatalf("poll config = %#v, want object", payload["config"])
	}
	if configPayload["image_repo"] != project.ImageRepo ||
		configPayload["cpu_limit_nano"] != float64(project.CPULimitNano) ||
		configPayload["memory_limit_bytes"] != float64(project.MemoryLimitBytes) {
		t.Errorf("poll config scalar fields = %+v", configPayload)
	}

	ports, ok := configPayload["ports"].([]any)
	if !ok || len(ports) != 1 {
		t.Fatalf("poll config ports = %#v, want one mapping", configPayload["ports"])
	}
	port, _ := ports[0].(map[string]any)
	if port["container_port"] != float64(9000) ||
		port["host_port"] != float64(19000) ||
		port["host_ip"] != "127.0.0.1" {
		t.Errorf("poll config port = %v", port)
	}

	volumes, ok := configPayload["volumes"].([]any)
	if !ok || len(volumes) != 1 {
		t.Fatalf("poll config volumes = %#v, want one mount", configPayload["volumes"])
	}
	volume, _ := volumes[0].(map[string]any)
	if volume["type"] != "bind" ||
		volume["source"] != "/srv/data" ||
		volume["target"] != "/data" ||
		volume["read_only"] != true {
		t.Errorf("poll config volume = %v", volume)
	}

	envPayload, ok := configPayload["env"].([]any)
	if !ok || len(envPayload) != 2 {
		t.Fatalf("poll config env = %#v, want two entries", configPayload["env"])
	}
	first, _ := envPayload[0].(map[string]any)
	second, _ := envPayload[1].(map[string]any)
	if first["key"] != "A_PUBLIC" || first["value"] != "plain-a-value" {
		t.Errorf("poll config env[0] = %v", first)
	}
	if second["key"] != "Z_SECRET" || second["value"] != "secret-z-value" {
		t.Errorf("poll config env[1] = %v", second)
	}
	if strings.Contains(string(body), encryptedZ) {
		t.Errorf("poll response contained encrypted ciphertext instead of decrypted value")
	}
}

func TestDeploymentStateServiceContainerIdentityPersistenceAndReplay(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	oldName, err := containerconfig.ContainerName("project-1", "deploy-old-active")
	if err != nil {
		t.Fatalf("ContainerName(old) error = %v", err)
	}
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:            "deploy-old-active",
		ProjectID:     "project-1",
		ImageTag:      "v0",
		Kind:          deployment.KindDeploy,
		State:         deployment.StateActive,
		ContainerID:   sqlNullString("old-active-container"),
		ContainerName: sqlNullString(oldName),
	})
	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		"deploy-old-active",
	); err != nil {
		t.Fatalf("set old active deployment: %v", err)
	}
	oldBefore := mustFindDeployment(t, env, "deploy-old-active")

	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-identity",
		"deploy-identity",
		"project-1",
		"node-1",
	)
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
	)

	expectedName, err := containerconfig.ContainerName("project-1", "deploy-identity")
	if err != nil {
		t.Fatalf("ContainerName(new) error = %v", err)
	}
	const containerID = "container-identity-1"

	env.clock.Advance(time.Minute)
	result, err := env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    "deploy-identity",
			TaskID:          assignment.TaskID,
			NodeID:          "node-1",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StateStarting,
			ExpectedVersion: 2,
			ContainerID:     containerID,
			ContainerName:   expectedName,
		},
	)
	if err != nil {
		t.Fatalf("identity report error = %v", err)
	}
	if result.Changed || result.Replay ||
		result.State != deployment.StateStarting ||
		result.StateVersion != 2 ||
		result.ContainerID != containerID ||
		result.ContainerName != expectedName {
		t.Errorf("identity report result = %+v", result)
	}

	stored := mustFindDeployment(t, env, "deploy-identity")
	if stored.State != deployment.StateStarting ||
		stored.StateVersion != 2 ||
		stored.ContainerID.String != containerID ||
		!stored.ContainerID.Valid ||
		stored.ContainerName.String != expectedName ||
		!stored.ContainerName.Valid {
		t.Errorf("stored deployment after identity report = %+v", stored)
	}
	events := mustListDeploymentEvents(t, env, "deploy-identity")
	if len(events) != 2 {
		t.Fatalf("event count after identity report = %d, want 2", len(events))
	}

	leaseAfterIdentity := mustFindTask(t, env, assignment.TaskID).LeaseExpiresAt.String
	wantLease := env.clock.Now().Add(2 * time.Minute).Format(taskTimestampTestLayout)
	if leaseAfterIdentity != wantLease {
		t.Errorf("lease expiry after identity report = %q, want %q", leaseAfterIdentity, wantLease)
	}

	// Repeating the same identity report is idempotent and renews the lease
	// without incrementing the state version or adding events.
	env.clock.Advance(time.Minute)
	repeated, err := env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    "deploy-identity",
			TaskID:          assignment.TaskID,
			NodeID:          "node-1",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StateStarting,
			ExpectedVersion: 2,
			ContainerID:     containerID,
			ContainerName:   expectedName,
		},
	)
	if err != nil {
		t.Fatalf("repeated identity report error = %v", err)
	}
	if repeated.Changed || repeated.Replay ||
		repeated.StateVersion != 2 ||
		repeated.ContainerID != containerID ||
		repeated.ContainerName != expectedName {
		t.Errorf("repeated identity report result = %+v", repeated)
	}
	if got := len(mustListDeploymentEvents(t, env, "deploy-identity")); got != 2 {
		t.Errorf("event count after repeated report = %d, want 2", got)
	}
	leaseAfterRepeat := mustFindTask(t, env, assignment.TaskID).LeaseExpiresAt.String
	wantRepeatLease := env.clock.Now().Add(2 * time.Minute).Format(taskTimestampTestLayout)
	if leaseAfterRepeat != wantRepeatLease {
		t.Errorf("lease expiry after repeated report = %q, want %q", leaseAfterRepeat, wantRepeatLease)
	}

	// Replaying the already applied starting transition returns the stored
	// receipt, attaches persisted container identity, and does not renew the
	// lease.
	env.clock.Advance(time.Minute)
	leaseBeforeReplay := mustFindTask(t, env, assignment.TaskID).LeaseExpiresAt.String
	replayed, err := env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    "deploy-identity",
			TaskID:          assignment.TaskID,
			NodeID:          "node-1",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StateStarting,
			ExpectedVersion: 1,
		},
	)
	if err != nil {
		t.Fatalf("replay starting report error = %v", err)
	}
	if !replayed.Replay ||
		replayed.Changed ||
		replayed.StateVersion != 2 ||
		replayed.State != deployment.StateStarting ||
		replayed.ContainerID != containerID ||
		replayed.ContainerName != expectedName {
		t.Errorf("replayed starting report = %+v", replayed)
	}
	if leaseAfterReplay := mustFindTask(t, env, assignment.TaskID).LeaseExpiresAt.String; leaseAfterReplay != leaseBeforeReplay {
		t.Errorf(
			"replay changed lease expiry from %q to %q",
			leaseBeforeReplay,
			leaseAfterReplay,
		)
	}

	// A conflicting identity report is rejected and leaves persisted state
	// unchanged.
	_, err = env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    "deploy-identity",
			TaskID:          assignment.TaskID,
			NodeID:          "node-1",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StateStarting,
			ExpectedVersion: 2,
			ContainerID:     "container-other",
			ContainerName:   expectedName,
		},
	)
	if !errors.Is(err, service.ErrDeploymentReportConflict) {
		t.Errorf("conflicting identity report error = %v, want ErrDeploymentReportConflict", err)
	}
	stored = mustFindDeployment(t, env, "deploy-identity")
	if stored.ContainerID.String != containerID ||
		stored.ContainerName.String != expectedName {
		t.Errorf("conflicting report mutated persisted identity: %+v", stored)
	}

	invalidIdentityReports := []struct {
		name          string
		state         deployment.State
		containerID   string
		containerName string
		wantField     string
	}{
		{
			name:          "identity on non-starting state",
			state:         deployment.StatePulling,
			containerID:   containerID,
			containerName: expectedName,
			wantField:     "container_id",
		},
		{
			name:          "missing container name",
			state:         deployment.StateStarting,
			containerID:   containerID,
			containerName: "",
			wantField:     "container_name",
		},
		{
			name:          "missing container id",
			state:         deployment.StateStarting,
			containerID:   "",
			containerName: expectedName,
			wantField:     "container_id",
		},
		{
			name:          "wrong deterministic container name",
			state:         deployment.StateStarting,
			containerID:   containerID,
			containerName: "dockshift-wrong-name",
			wantField:     "container_name",
		},
		{
			name:          "invalid container id",
			state:         deployment.StateStarting,
			containerID:   "bad/id",
			containerName: expectedName,
			wantField:     "container_id",
		},
	}
	for _, tt := range invalidIdentityReports {
		t.Run(tt.name, func(t *testing.T) {
			_, err := env.stateService.ReportState(
				env.ctx,
				service.DeploymentStateReportInput{
					DeploymentID:    "deploy-identity",
					TaskID:          assignment.TaskID,
					NodeID:          "node-1",
					LeaseToken:      assignment.LeaseToken,
					State:           tt.state,
					ExpectedVersion: 2,
					ContainerID:     tt.containerID,
					ContainerName:   tt.containerName,
				},
			)
			if !errors.Is(err, service.ErrInvalidDeploymentStateReport) {
				t.Fatalf("ReportState() error = %v, want ErrInvalidDeploymentStateReport", err)
			}
			var invalidErr *service.InvalidDeploymentStateReportError
			if !errors.As(err, &invalidErr) || invalidErr.Field != tt.wantField {
				t.Errorf("ReportState() error = %v, want field %q", err, tt.wantField)
			}
		})
	}

	storedAfterInvalid := mustFindDeployment(t, env, "deploy-identity")
	if storedAfterInvalid.State != deployment.StateStarting ||
		storedAfterInvalid.StateVersion != 2 ||
		storedAfterInvalid.ContainerID.String != containerID ||
		storedAfterInvalid.ContainerName.String != expectedName {
		t.Errorf("invalid identity reports mutated deployment: %+v", storedAfterInvalid)
	}
	if got := len(mustListDeploymentEvents(t, env, "deploy-identity")); got != 2 {
		t.Errorf("invalid identity reports changed event count to %d", got)
	}

	oldAfter := mustFindDeployment(t, env, "deploy-old-active")
	if !reflect.DeepEqual(oldBefore, oldAfter) {
		t.Errorf("old active deployment changed:\nbefore=%+v\nafter=%+v", oldBefore, oldAfter)
	}
	project := mustFindProject(t, env, "project-1")
	if !project.ActiveDeploymentID.Valid ||
		project.ActiveDeploymentID.String != "deploy-old-active" {
		t.Errorf("project active deployment changed to %+v", project.ActiveDeploymentID)
	}
}

func TestStartingDeploymentLeaseExpiryRequeuesSafelyAfterIdentityReport(t *testing.T) {
	env := newAgentTaskTestEnv(t)

	oldName, err := containerconfig.ContainerName(
		"project-1",
		"deploy-old-active",
	)
	if err != nil {
		t.Fatalf("ContainerName(old) error = %v", err)
	}
	createTestDeployment(t, env.deployments, repository.Deployment{
		ID:            "deploy-old-active",
		ProjectID:     "project-1",
		ImageTag:      "v0",
		Kind:          deployment.KindDeploy,
		State:         deployment.StateActive,
		ContainerID:   sqlNullString("old-active-container"),
		ContainerName: sqlNullString(oldName),
	})
	if err := env.deployments.SetActiveDeployment(
		env.ctx,
		"project-1",
		"deploy-old-active",
	); err != nil {
		t.Fatalf("set old active deployment: %v", err)
	}
	oldBefore := mustFindDeployment(t, env, "deploy-old-active")

	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-lease-expiry",
		"deploy-lease-expiry",
		"project-1",
		"node-1",
	)
	driveLeasedDeploymentStates(
		t,
		env,
		assignment,
		"node-1",
		deployment.StatePulling,
		deployment.StateStarting,
	)

	expectedName, err := containerconfig.ContainerName(
		"project-1",
		"deploy-lease-expiry",
	)
	if err != nil {
		t.Fatalf("ContainerName(new) error = %v", err)
	}
	const containerID = "container-lease-expiry-1"
	identityInput := service.DeploymentStateReportInput{
		DeploymentID:    assignment.DeploymentID,
		TaskID:          assignment.TaskID,
		NodeID:          "node-1",
		LeaseToken:      assignment.LeaseToken,
		State:           deployment.StateStarting,
		ExpectedVersion: 2,
		ContainerID:     containerID,
		ContainerName:   expectedName,
	}
	identityResult, err := env.stateService.ReportState(
		env.ctx,
		identityInput,
	)
	if err != nil {
		t.Fatalf("identity report error = %v", err)
	}
	if identityResult.Changed ||
		identityResult.Replay ||
		identityResult.State != deployment.StateStarting ||
		identityResult.StateVersion != 2 ||
		identityResult.ContainerID != containerID ||
		identityResult.ContainerName != expectedName {
		t.Errorf("identity report result = %+v", identityResult)
	}
	afterStart := mustFindDeployment(t, env, assignment.DeploymentID)
	if afterStart.State != deployment.StateStarting ||
		afterStart.StateVersion != 2 ||
		afterStart.ContainerID.String != containerID ||
		afterStart.ContainerName.String != expectedName {
		t.Fatalf("deployment after identity report = %+v", afterStart)
	}
	if got := len(mustListDeploymentEvents(t, env, assignment.DeploymentID)); got != 2 {
		t.Fatalf("event count after identity report = %d, want 2", got)
	}

	env.clock.Advance(2*time.Minute + time.Second)
	if _, err := env.taskService.Renew(
		env.ctx,
		assignment.TaskID,
		"node-1",
		assignment.LeaseToken,
	); !errors.Is(err, repository.ErrLeaseExpired) {
		t.Fatalf("expired renew error = %v, want ErrLeaseExpired", err)
	}
	if _, err := env.stateService.ReportState(
		env.ctx,
		identityInput,
	); !errors.Is(err, repository.ErrLeaseExpired) {
		t.Fatalf("expired identity report error = %v, want ErrLeaseExpired", err)
	}

	recovery, err := env.taskService.RecoverExpiredLeases(env.ctx)
	if err != nil {
		t.Fatalf("recover expired leases: %v", err)
	}
	if len(recovery.Requeued) != 1 || len(recovery.Failed) != 0 {
		t.Fatalf("recovery = %+v, want one requeued task", recovery)
	}
	afterRequeue := mustFindDeployment(t, env, assignment.DeploymentID)
	if !reflect.DeepEqual(afterStart, afterRequeue) {
		t.Errorf(
			"lease requeue mutated starting deployment:\nbefore=%+v\nafter=%+v",
			afterStart,
			afterRequeue,
		)
	}
	requeuedTask := mustFindTask(t, env, assignment.TaskID)
	if requeuedTask.Status != "pending" ||
		requeuedTask.Attempt != 1 ||
		requeuedTask.LeaseToken.Valid ||
		requeuedTask.LeaseExpiresAt.Valid {
		t.Errorf("requeued task = %+v", requeuedTask)
	}

	reclaimed, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || reclaimed == nil {
		t.Fatalf("reclaim task = %+v, %v", reclaimed, err)
	}
	if reclaimed.TaskID != assignment.TaskID ||
		reclaimed.DeploymentID != assignment.DeploymentID ||
		reclaimed.Attempt != 2 ||
		reclaimed.LeaseToken == assignment.LeaseToken ||
		reclaimed.DeploymentState != deployment.StateStarting ||
		reclaimed.DeploymentStateVersion != 2 {
		t.Errorf("reclaimed assignment = %+v", reclaimed)
	}
	if len(reclaimed.Config.Ports) != 1 ||
		reclaimed.Config.Ports[0].ContainerPort != 8080 ||
		reclaimed.Config.Ports[0].HostPort != 0 {
		t.Errorf("reclaimed config ports = %+v", reclaimed.Config.Ports)
	}

	identityInput.LeaseToken = assignment.LeaseToken
	if _, err := env.stateService.ReportState(
		env.ctx,
		identityInput,
	); !errors.Is(err, repository.ErrInvalidLease) {
		t.Errorf("stale token report error = %v, want ErrInvalidLease", err)
	}

	repeatedInput := identityInput
	repeatedInput.LeaseToken = reclaimed.LeaseToken
	repeated, err := env.stateService.ReportState(env.ctx, repeatedInput)
	if err != nil {
		t.Fatalf("same-state identity report on reclaimed lease error = %v", err)
	}
	if repeated.Changed ||
		repeated.Replay ||
		repeated.State != deployment.StateStarting ||
		repeated.StateVersion != 2 ||
		repeated.ContainerID != containerID ||
		repeated.ContainerName != expectedName {
		t.Errorf("same-state identity report = %+v", repeated)
	}
	if got := len(mustListDeploymentEvents(t, env, assignment.DeploymentID)); got != 2 {
		t.Errorf("event count after reclaimed identity report = %d, want 2", got)
	}

	// Attempt 2 expires and requeues; attempt 3 expires and exhausts.
	env.clock.Advance(2*time.Minute + time.Second)
	recovery, err = env.taskService.RecoverExpiredLeases(env.ctx)
	if err != nil {
		t.Fatalf("recover second expired lease: %v", err)
	}
	if len(recovery.Requeued) != 1 || len(recovery.Failed) != 0 {
		t.Fatalf("second recovery = %+v, want one requeued task", recovery)
	}
	lastAttempt, err := env.taskService.Poll(env.ctx, "node-1")
	if err != nil || lastAttempt == nil || lastAttempt.Attempt != 3 {
		t.Fatalf("last attempt poll = %+v, %v", lastAttempt, err)
	}

	env.clock.Advance(2*time.Minute + time.Second)
	recovery, err = env.taskService.RecoverExpiredLeases(env.ctx)
	if err != nil {
		t.Fatalf("recover exhausted lease: %v", err)
	}
	if len(recovery.Requeued) != 0 || len(recovery.Failed) != 1 {
		t.Fatalf("exhausted recovery = %+v, want one failed task", recovery)
	}
	failedTask := mustFindTask(t, env, assignment.TaskID)
	if failedTask.Status != "failed" ||
		failedTask.Attempt != 3 ||
		failedTask.LeaseToken.Valid ||
		failedTask.LeaseExpiresAt.Valid {
		t.Errorf("failed task = %+v", failedTask)
	}
	failedDeployment := mustFindDeployment(t, env, assignment.DeploymentID)
	if failedDeployment.State != deployment.StateFailed ||
		failedDeployment.StateVersion != 3 ||
		failedDeployment.ContainerID.String != containerID ||
		failedDeployment.ContainerName.String != expectedName ||
		!failedDeployment.ErrorMessage.Valid ||
		!strings.Contains(failedDeployment.ErrorMessage.String, "max attempts") ||
		!failedDeployment.FinishedAt.Valid {
		t.Errorf("failed deployment = %+v", failedDeployment)
	}
	// Lease exhaustion uses the Phase 3 repository failure path, which
	// updates deployment state atomically with the task but does not write
	// an additional deployment_events row.
	if got := len(mustListDeploymentEvents(t, env, assignment.DeploymentID)); got != 2 {
		t.Errorf("event count after exhaustion = %d, want 2", got)
	}

	oldAfter := mustFindDeployment(t, env, "deploy-old-active")
	if !reflect.DeepEqual(oldBefore, oldAfter) {
		t.Errorf("old active deployment changed:\nbefore=%+v\nafter=%+v", oldBefore, oldAfter)
	}
	projectAfter := mustFindProject(t, env, "project-1")
	if !projectAfter.ActiveDeploymentID.Valid ||
		projectAfter.ActiveDeploymentID.String != "deploy-old-active" {
		t.Errorf("project active deployment changed to %+v", projectAfter.ActiveDeploymentID)
	}
}

func TestDeploymentStateServicePersistsIdentityOnStartingTransition(t *testing.T) {
	env := newAgentTaskTestEnv(t)
	assignment := createLeasedDeploymentTask(
		t,
		env,
		"task-transition-identity",
		"deploy-transition-identity",
		"project-2",
		"node-2",
	)
	mustReportDeploymentState(
		t,
		env,
		assignment.DeploymentID,
		assignment.TaskID,
		"node-2",
		assignment.LeaseToken,
		deployment.StatePulling,
		0,
		"",
	)

	expectedName, err := containerconfig.ContainerName(
		"project-2",
		"deploy-transition-identity",
	)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}
	result, err := env.stateService.ReportState(
		env.ctx,
		service.DeploymentStateReportInput{
			DeploymentID:    assignment.DeploymentID,
			TaskID:          assignment.TaskID,
			NodeID:          "node-2",
			LeaseToken:      assignment.LeaseToken,
			State:           deployment.StateStarting,
			ExpectedVersion: 1,
			ContainerID:     "container-transition-1",
			ContainerName:   expectedName,
		},
	)
	if err != nil {
		t.Fatalf("starting transition with identity error = %v", err)
	}
	if !result.Changed ||
		result.Replay ||
		result.StateVersion != 2 ||
		result.ContainerID != "container-transition-1" ||
		result.ContainerName != expectedName {
		t.Errorf("starting transition result = %+v", result)
	}
	stored := mustFindDeployment(t, env, assignment.DeploymentID)
	if stored.ContainerID.String != "container-transition-1" ||
		stored.ContainerName.String != expectedName {
		t.Errorf("persisted identity = %+v", stored)
	}
	events := mustListDeploymentEvents(t, env, assignment.DeploymentID)
	if len(events) != 2 || events[1].ToState != deployment.StateStarting {
		t.Errorf("events after starting transition = %+v", events)
	}
}

func TestDeploymentRepositoryIdentityConflict(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()
	createTestNode(t, db, "node-1")
	createTestProject(t, db, "project-1", "node-1", "app-1")
	deployments := repository.NewDeploymentRepository(db)
	createTestDeployment(t, deployments, repository.Deployment{
		ID:        "deploy-repo-identity",
		ProjectID: "project-1",
		ImageTag:  "v1",
		Kind:      deployment.KindDeploy,
		State:     deployment.StateQueued,
	})

	if _, _, err := deployments.ApplyStateTransition(
		ctx,
		repository.DeploymentTransitionParams{
			ID:              "deploy-repo-identity",
			NextState:       deployment.StatePulling,
			Source:          deployment.SourceAgent,
			ExpectedVersion: 0,
		},
	); err != nil {
		t.Fatalf("transition to pulling: %v", err)
	}
	if _, _, err := deployments.ApplyStateTransition(
		ctx,
		repository.DeploymentTransitionParams{
			ID:              "deploy-repo-identity",
			NextState:       deployment.StateStarting,
			Source:          deployment.SourceAgent,
			ExpectedVersion: 1,
			ContainerID:     "container-first",
			ContainerName:   "dockshift-project-1-deploy-repo-identity-first",
		},
	); err != nil {
		t.Fatalf("transition to starting with identity: %v", err)
	}

	_, _, err := deployments.ApplyStateTransition(
		ctx,
		repository.DeploymentTransitionParams{
			ID:              "deploy-repo-identity",
			NextState:       deployment.StateStarting,
			Source:          deployment.SourceAgent,
			ExpectedVersion: 2,
			ContainerID:     "container-second",
			ContainerName:   "dockshift-project-1-deploy-repo-identity-first",
		},
	)
	if !errors.Is(err, repository.ErrDeploymentIdentityConflict) {
		t.Fatalf("conflicting identity error = %v, want ErrDeploymentIdentityConflict", err)
	}
	stored, err := deployments.FindByID(ctx, "deploy-repo-identity")
	if err != nil {
		t.Fatalf("find deployment: %v", err)
	}
	if stored.ContainerID.String != "container-first" ||
		stored.StateVersion != 2 {
		t.Errorf("conflicting repository update mutated deployment: %+v", stored)
	}
}

func TestProjectServiceHealthcheckConfigPersistenceAndLegacyCompatibility(t *testing.T) {
	db := setupDatabase(t)
	ctx := context.Background()
	createTestNode(t, db, "node-1")
	projectRepo := repository.NewProjectRepository(db)
	projectService := service.NewProjectService(projectRepo)

	// explicit disabled healthcheck
	disabled := validContainerConfigProject("project-hc-disabled", "node-1", "hc-disabled")
	disabled.HealthcheckJSON = `{"enabled":false,"type":"","timeout_seconds":0,"interval_seconds":0,"failure_threshold":0,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":0}`
	if err := projectService.Create(ctx, disabled); err != nil {
		t.Fatalf("Create(disabled): %v", err)
	}
	stored, err := projectService.FindByID(ctx, disabled.ID)
	if err != nil {
		t.Fatalf("FindByID: %v", err)
	}
	hc, err := containerconfig.ParseHealthcheckJSON(stored.HealthcheckJSON)
	if err != nil {
		t.Fatalf("ParseHealthcheckJSON: %v", err)
	}
	if hc.Enabled {
		t.Fatalf("expected disabled, got %+v", hc)
	}

	// explicit TCP healthcheck
	tcp := validContainerConfigProject("project-hc-tcp", "node-1", "hc-tcp")
	tcp.HealthcheckJSON = `{"enabled":true,"type":"tcp","timeout_seconds":5,"interval_seconds":2,"failure_threshold":4,"http_path":"","http_port":0,"http_expected_status":0,"tcp_port":5432}`
	if err := projectService.Create(ctx, tcp); err != nil {
		t.Fatalf("Create(tcp): %v", err)
	}
	stored, err = projectService.FindByID(ctx, tcp.ID)
	if err != nil {
		t.Fatalf("FindByID tcp: %v", err)
	}
	hc, err = containerconfig.ParseHealthcheckJSON(stored.HealthcheckJSON)
	if err != nil {
		t.Fatalf("ParseHealthcheckJSON tcp: %v", err)
	}
	if hc.Type != containerconfig.HealthcheckTypeTCP || hc.TCPPort != 5432 || hc.FailureThreshold != 4 {
		t.Fatalf("unexpected tcp hc: %+v", hc)
	}

	// invalid healthcheck JSON rejected
	bad := validContainerConfigProject("project-hc-bad", "node-1", "hc-bad")
	bad.HealthcheckJSON = `{"enabled":true,"type":"http","timeout_seconds":1,"interval_seconds":1,"failure_threshold":1,"http_path":"missing-slash","http_port":80,"http_expected_status":200,"tcp_port":0}`
	err = projectService.Create(ctx, bad)
	if err == nil {
		t.Fatal("expected invalid healthcheck error")
	}
	if !errors.Is(err, service.ErrInvalidHealthcheck) {
		t.Fatalf("error = %v, want ErrInvalidHealthcheck", err)
	}

	// legacy project without healthcheck_json remains valid and derives config
	legacy := validContainerConfigProject("project-hc-legacy", "node-1", "hc-legacy")
	legacy.HealthcheckJSON = ""
	legacy.HealthcheckPath = "/health"
	legacy.HealthcheckTimeoutSec = 30
	if err := projectService.Create(ctx, legacy); err != nil {
		t.Fatalf("Create(legacy): %v", err)
	}
	stored, err = projectService.FindByID(ctx, legacy.ID)
	if err != nil {
		t.Fatalf("FindByID legacy: %v", err)
	}
	resolved, err := containerconfig.ResolveProjectHealthcheck(stored.HealthcheckJSON, stored.HealthcheckPath, stored.HealthcheckTimeoutSec, stored.ContainerPort)
	if err != nil {
		t.Fatalf("ResolveProjectHealthcheck: %v", err)
	}
	if !resolved.Enabled || resolved.Type != containerconfig.HealthcheckTypeHTTP || resolved.HTTPPort != stored.ContainerPort {
		t.Fatalf("unexpected resolved legacy: %+v", resolved)
	}
}
