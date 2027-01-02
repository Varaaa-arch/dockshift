package agent

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/docker"
)

const dockerTestSecretValue = "super-secret-env-value"

func newDockerTestTask() Task {
	return Task{
		TaskID:                 "task-1",
		DeploymentID:           "deploy-1",
		ProjectID:              "project-1",
		Kind:                   string(deployment.KindDeploy),
		ImageTag:               "v1.2.3",
		Attempt:                1,
		DeploymentState:        string(deployment.StateQueued),
		DeploymentStateVersion: 0,
		Config: containerconfig.Config{
			ImageRepo: "ghcr.io/example/app",
			Env: []containerconfig.EnvVar{
				{Key: "API_TOKEN", Value: dockerTestSecretValue},
				{Key: "APP_ENV", Value: "production"},
			},
			Ports: []containerconfig.PortMapping{
				{ContainerPort: 8080, HostPort: 18080, HostIP: "127.0.0.1"},
				{ContainerPort: 9090, HostPort: 0, HostIP: ""},
			},
			Volumes: []containerconfig.VolumeMapping{
				{
					Type:     "bind",
					Source:   "/host/data",
					Target:   "/app/data",
					ReadOnly: true,
				},
				{
					Type:     "volume",
					Source:   "cache",
					Target:   "/app/cache",
					ReadOnly: false,
				},
			},
			CPULimitNano:     500_000_000,
			MemoryLimitBytes: 256 * 1024 * 1024,
		},
	}
}

type fakeContainerRuntime struct {
	mu sync.Mutex

	calls          []string
	pullRequests   []docker.PullImageRequest
	createRequests []docker.CreateContainerRequest
	startRefs      []string

	pullFn   func(context.Context, docker.PullImageRequest) error
	createFn func(
		context.Context,
		docker.CreateContainerRequest,
	) (docker.CreateContainerResult, error)
	startFn   func(context.Context, string) error
	inspectFn func(context.Context, string) (docker.ContainerInfo, error)
}

func (f *fakeContainerRuntime) InspectContainer(
	ctx context.Context,
	containerRef string,
) (docker.ContainerInfo, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "inspect")
	fn := f.inspectFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, containerRef)
	}
	return docker.ContainerInfo{
		ID:         containerRef,
		Name:       containerRef,
		NetworkIPs: map[string]string{"bridge": "172.18.0.2"},
	}, nil
}

func (f *fakeContainerRuntime) PullImage(
	ctx context.Context,
	request docker.PullImageRequest,
) error {
	f.mu.Lock()
	f.calls = append(f.calls, "pull")
	f.pullRequests = append(f.pullRequests, request)
	fn := f.pullFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, request)
	}
	return nil
}

func (f *fakeContainerRuntime) CreateContainer(
	ctx context.Context,
	request docker.CreateContainerRequest,
) (docker.CreateContainerResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "create")
	f.createRequests = append(f.createRequests, request)
	fn := f.createFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, request)
	}

	name, err := containerconfig.ContainerName(
		request.Identity.ProjectID,
		request.Identity.DeploymentID,
	)
	if err != nil {
		return docker.CreateContainerResult{}, err
	}
	return docker.CreateContainerResult{
		ID:       "container-for-" + request.Identity.DeploymentID,
		Name:     name,
		Identity: request.Identity,
	}, nil
}

func (f *fakeContainerRuntime) StartContainer(
	ctx context.Context,
	containerRef string,
) error {
	f.mu.Lock()
	f.calls = append(f.calls, "start")
	f.startRefs = append(f.startRefs, containerRef)
	fn := f.startFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, containerRef)
	}
	return nil
}

func (f *fakeContainerRuntime) callsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeContainerRuntime) pullSnapshot() []docker.PullImageRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]docker.PullImageRequest(nil), f.pullRequests...)
}

func (f *fakeContainerRuntime) createSnapshot() []docker.CreateContainerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]docker.CreateContainerRequest(nil), f.createRequests...)
}

func (f *fakeContainerRuntime) startSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.startRefs...)
}

type fakeTaskSession struct {
	taskID       string
	deploymentID string

	mu            sync.Mutex
	reports       []SessionStateReport
	currentState  string
	version       uint64
	containerID   string
	containerName string
	hook          func(
		context.Context,
		SessionStateReport,
	) (*StateReportResult, error)
}

func newFakeTaskSession(
	initialState string,
	initialVersion uint64,
	taskID string,
	deploymentID string,
) *fakeTaskSession {
	return &fakeTaskSession{
		taskID:       taskID,
		deploymentID: deploymentID,
		currentState: initialState,
		version:      initialVersion,
	}
}

func (s *fakeTaskSession) ReportState(
	ctx context.Context,
	report SessionStateReport,
) (*StateReportResult, error) {
	s.mu.Lock()
	s.reports = append(s.reports, report)
	hook := s.hook
	s.mu.Unlock()

	if hook != nil {
		return hook(ctx, report)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.currentState == string(deployment.StateFailed) {
		return nil, errors.New("deployment is already failed")
	}
	if report.ExpectedVersion != s.version {
		return nil, fmt.Errorf(
			"version conflict: expected %d, current %d",
			report.ExpectedVersion,
			s.version,
		)
	}
	if report.State != s.currentState {
		s.version++
		s.currentState = report.State
	}
	if report.ContainerID != "" || report.ContainerName != "" {
		if s.containerID != "" && s.containerID != report.ContainerID {
			return nil, errors.New("container identity conflict")
		}
		s.containerID = report.ContainerID
		s.containerName = report.ContainerName
	}

	return &StateReportResult{
		DeploymentID:  s.deploymentID,
		TaskID:        s.taskID,
		State:         report.State,
		StateVersion:  s.version,
		ContainerID:   s.containerID,
		ContainerName: s.containerName,
	}, nil
}

func (s *fakeTaskSession) IngestLogs(
	ctx context.Context,
	entries []LogEntry,
) (*LogIngestResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &LogIngestResult{
		DeploymentID: s.deploymentID,
		Accepted:     len(entries),
	}, nil
}

func (s *fakeTaskSession) reportsSnapshot() []SessionStateReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SessionStateReport(nil), s.reports...)
}

func (s *fakeTaskSession) stateSnapshot() (string, uint64, string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentState, s.version, s.containerID, s.containerName
}

func TestNewDockerTaskProcessorValidation(t *testing.T) {
	if _, err := NewDockerTaskProcessor(nil); !errors.Is(
		err,
		ErrTaskProcessorNotConfigured,
	) {
		t.Fatalf("NewDockerTaskProcessor(nil) error = %v", err)
	}

	var nilProcessor *DockerTaskProcessor
	session := newFakeTaskSession("queued", 0, "task-1", "deploy-1")
	if err := nilProcessor.ProcessTask(
		context.Background(),
		newDockerTestTask(),
		session,
	); !errors.Is(err, ErrTaskProcessorNotConfigured) {
		t.Fatalf("nil processor error = %v", err)
	}

	processor, err := NewDockerTaskProcessor(&fakeContainerRuntime{})
	if err != nil {
		t.Fatalf("NewDockerTaskProcessor() error = %v", err)
	}
	if err := processor.ProcessTask(
		context.Background(),
		newDockerTestTask(),
		nil,
	); !errors.Is(err, ErrTaskProcessorNotConfigured) {
		t.Fatalf("nil session error = %v", err)
	}
}

func TestDockerTaskProcessorValidTranslationAndExecution(t *testing.T) {
	runtime := &fakeContainerRuntime{}
	var logBuffer syncBuffer
	processor, err := NewDockerTaskProcessor(
		runtime,
		WithDockerTaskProcessorLogger(testLogger(&logBuffer)),
	)
	if err != nil {
		t.Fatalf("NewDockerTaskProcessor() error = %v", err)
	}

	task := newDockerTestTask()
	session := newFakeTaskSession(
		task.DeploymentState,
		task.DeploymentStateVersion,
		task.TaskID,
		task.DeploymentID,
	)

	if err := processor.ProcessTask(context.Background(), task, session); err != nil {
		t.Fatalf("ProcessTask() error = %v", err)
	}

	if got, want := runtime.callsSnapshot(), []string{"pull", "create", "start"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("runtime calls = %v, want %v", got, want)
	}

	expectedName, err := containerconfig.ContainerName(
		task.ProjectID,
		task.DeploymentID,
	)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}
	expectedID := "container-for-" + task.DeploymentID

	pulls := runtime.pullSnapshot()
	if len(pulls) != 1 || pulls[0].Image != "ghcr.io/example/app:v1.2.3" || pulls[0].Auth != nil {
		t.Fatalf("pull requests = %+v", pulls)
	}

	creates := runtime.createSnapshot()
	if len(creates) != 1 {
		t.Fatalf("create requests count = %d, want 1", len(creates))
	}
	create := creates[0]
	if create.Identity != (docker.ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-1"}) {
		t.Errorf("create identity = %+v", create.Identity)
	}
	if create.Image != "ghcr.io/example/app:v1.2.3" {
		t.Errorf("create image = %q", create.Image)
	}
	wantEnv := []string{
		"API_TOKEN=" + dockerTestSecretValue,
		"APP_ENV=production",
	}
	if !reflect.DeepEqual(create.Env, wantEnv) {
		t.Errorf("create env = %v, want %v", create.Env, wantEnv)
	}
	wantPorts := []docker.PortBinding{
		{ContainerPort: "8080/tcp", HostPort: "18080", HostIP: "127.0.0.1"},
		{ContainerPort: "9090/tcp", HostPort: "", HostIP: ""},
	}
	if !reflect.DeepEqual(create.Ports, wantPorts) {
		t.Errorf("create ports = %+v, want %+v", create.Ports, wantPorts)
	}
	wantMounts := []docker.VolumeMount{
		{Type: "bind", Source: "/host/data", Target: "/app/data", ReadOnly: true},
		{Type: "volume", Source: "cache", Target: "/app/cache", ReadOnly: false},
	}
	if !reflect.DeepEqual(create.Mounts, wantMounts) {
		t.Errorf("create mounts = %+v, want %+v", create.Mounts, wantMounts)
	}
	if create.CPULimitNano != task.Config.CPULimitNano ||
		create.MemoryLimitBytes != task.Config.MemoryLimitBytes {
		t.Errorf(
			"create limits = (%d, %d), want (%d, %d)",
			create.CPULimitNano,
			create.MemoryLimitBytes,
			task.Config.CPULimitNano,
			task.Config.MemoryLimitBytes,
		)
	}
	if len(create.Labels) != 0 {
		t.Errorf("create labels = %v, want none (adapter adds ownership labels)", create.Labels)
	}

	if got := runtime.startSnapshot(); !reflect.DeepEqual(got, []string{expectedID}) {
		t.Errorf("start refs = %v, want [%s]", got, expectedID)
	}

	reports := session.reportsSnapshot()
	if len(reports) != 5 {
		t.Fatalf("reports count = %d, want 5: %+v", len(reports), reports)
	}
	wantStates := []string{"pulling", "starting", "starting", "healthcheck", "healthy"}
	for i, want := range wantStates {
		if reports[i].State != want {
			t.Fatalf("report[%d].State=%q want %q (all=%+v)", i, reports[i].State, want, reports)
		}
	}
	if reports[2].ContainerID != expectedID || reports[2].ContainerName != expectedName {
		t.Fatalf("identity report = %+v", reports[2])
	}
	for _, report := range reports {
		switch report.State {
		case string(deployment.StateActive), string(deployment.StateFailed):
			t.Errorf("unexpected state report %q", report.State)
		}
	}

	state, _, containerID, containerName := session.stateSnapshot()
	if state != string(deployment.StateHealthy) || containerID != expectedID || containerName != expectedName {
		t.Errorf("final session state = (%q, %q, %q)", state, containerID, containerName)
	}

	rendered := fmt.Sprintf(
		"%v %v",
		create.String(),
		containerconfig.EnvVar{Key: "API_TOKEN", Value: dockerTestSecretValue},
	)
	if strings.Contains(rendered, dockerTestSecretValue) {
		t.Errorf("log-safe rendering leaked secret: %q", rendered)
	}
	if strings.Contains(logBuffer.String(), dockerTestSecretValue) {
		t.Errorf("processor log leaked secret: %q", logBuffer.String())
	}
	if !strings.Contains(logBuffer.String(), task.TaskID) ||
		!strings.Contains(logBuffer.String(), task.DeploymentID) ||
		!strings.Contains(logBuffer.String(), expectedID) {
		t.Errorf("processor log missing execution identity: %q", logBuffer.String())
	}
}

func TestDockerTaskProcessorRejectsInvalidInputBeforeDockerOperations(t *testing.T) {
	secretWithControl := dockerTestSecretValue + "\n"

	tests := []struct {
		name   string
		mutate func(*Task)
	}{
		{
			name:   "missing task id",
			mutate: func(task *Task) { task.TaskID = "" },
		},
		{
			name:   "missing deployment id",
			mutate: func(task *Task) { task.DeploymentID = "" },
		},
		{
			name:   "missing project id",
			mutate: func(task *Task) { task.ProjectID = "" },
		},
		{
			name:   "invalid deployment id",
			mutate: func(task *Task) { task.DeploymentID = "deploy/one" },
		},
		{
			name:   "invalid kind",
			mutate: func(task *Task) { task.Kind = "destroy" },
		},
		{
			name:   "invalid image repo",
			mutate: func(task *Task) { task.Config.ImageRepo = "https://example.com/app" },
		},
		{
			name:   "image repo includes tag",
			mutate: func(task *Task) { task.Config.ImageRepo = "ghcr.io/example/app:v1" },
		},
		{
			name:   "invalid image tag",
			mutate: func(task *Task) { task.ImageTag = "bad tag" },
		},
		{
			name: "invalid env key",
			mutate: func(task *Task) {
				task.Config.Env = []containerconfig.EnvVar{{Key: "BAD KEY", Value: "x"}}
			},
		},
		{
			name: "duplicate env key",
			mutate: func(task *Task) {
				task.Config.Env = []containerconfig.EnvVar{
					{Key: "A", Value: "1"},
					{Key: "A", Value: "2"},
				}
			},
		},
		{
			name: "env control character",
			mutate: func(task *Task) {
				task.Config.Env = []containerconfig.EnvVar{
					{Key: "API_TOKEN", Value: secretWithControl},
				}
			},
		},
		{
			name: "invalid port",
			mutate: func(task *Task) {
				task.Config.Ports = []containerconfig.PortMapping{{ContainerPort: 0}}
			},
		},
		{
			name: "duplicate container port",
			mutate: func(task *Task) {
				task.Config.Ports = []containerconfig.PortMapping{
					{ContainerPort: 8080},
					{ContainerPort: 8080, HostPort: 8081},
				}
			},
		},
		{
			name: "invalid volume",
			mutate: func(task *Task) {
				task.Config.Volumes = []containerconfig.VolumeMapping{
					{Source: "/host", Target: "relative"},
				}
			},
		},
		{
			name: "duplicate volume target",
			mutate: func(task *Task) {
				task.Config.Volumes = []containerconfig.VolumeMapping{
					{Source: "/a", Target: "/data"},
					{Source: "/b", Target: "/data"},
				}
			},
		},
		{
			name: "memory limit too small",
			mutate: func(task *Task) {
				task.Config.MemoryLimitBytes = containerconfig.MinMemoryLimitBytes - 1
			},
		},
		{
			name: "cpu limit too large",
			mutate: func(task *Task) {
				task.Config.CPULimitNano = containerconfig.MaxNanoCPUs + 1
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runtime := &fakeContainerRuntime{}
			processor, err := NewDockerTaskProcessor(runtime)
			if err != nil {
				t.Fatalf("NewDockerTaskProcessor() error = %v", err)
			}
			task := newDockerTestTask()
			tt.mutate(&task)
			session := newFakeTaskSession(
				string(deployment.StateQueued),
				0,
				task.TaskID,
				task.DeploymentID,
			)

			err = processor.ProcessTask(context.Background(), task, session)
			if err == nil {
				t.Fatal("ProcessTask() accepted invalid input")
			}
			if calls := runtime.callsSnapshot(); len(calls) != 0 {
				t.Errorf("Docker runtime calls = %v, want none", calls)
			}

			reports := session.reportsSnapshot()
			if len(reports) != 1 {
				t.Fatalf("reports = %+v, want one failed report", reports)
			}
			if reports[0].State != string(deployment.StateFailed) {
				t.Errorf("report state = %q, want failed", reports[0].State)
			}
			if strings.TrimSpace(reports[0].ErrorMessage) == "" {
				t.Error("failed report error_message is empty")
			}
			if strings.Contains(reports[0].ErrorMessage, dockerTestSecretValue) {
				t.Errorf("failed report leaked secret: %q", reports[0].ErrorMessage)
			}
			if strings.Contains(err.Error(), dockerTestSecretValue) {
				t.Errorf("returned error leaked secret: %v", err)
			}
		})
	}
}

func TestDockerTaskProcessorRejectsUnsupportedStatesWithoutReporting(t *testing.T) {
	for _, state := range []string{
		string(deployment.StateHealthy),
		string(deployment.StateActive),
		string(deployment.StateFailed),
		string(deployment.StateRolledBack),
		"unknown",
	} {
		t.Run(state, func(t *testing.T) {
			runtime := &fakeContainerRuntime{}
			processor, err := NewDockerTaskProcessor(runtime)
			if err != nil {
				t.Fatalf("NewDockerTaskProcessor() error = %v", err)
			}
			task := newDockerTestTask()
			task.DeploymentState = state
			session := newFakeTaskSession(state, 2, task.TaskID, task.DeploymentID)

			err = processor.ProcessTask(context.Background(), task, session)
			if err == nil {
				t.Fatal("ProcessTask() accepted unsupported deployment state")
			}
			if calls := runtime.callsSnapshot(); len(calls) != 0 {
				t.Errorf("Docker runtime calls = %v, want none", calls)
			}
			if reports := session.reportsSnapshot(); len(reports) != 0 {
				t.Errorf("reports = %+v, want none", reports)
			}
		})
	}
}

func TestDockerTaskProcessorOperationFailuresReportFailedAndRedact(t *testing.T) {
	tests := []struct {
		name        string
		fail        string
		wantCalls   []string
		wantReports []string
	}{
		{
			name:        "pull failure",
			fail:        "pull",
			wantCalls:   []string{"pull"},
			wantReports: []string{"pulling", "failed"},
		},
		{
			name:        "create failure",
			fail:        "create",
			wantCalls:   []string{"pull", "create"},
			wantReports: []string{"pulling", "failed"},
		},
		{
			name:        "start failure",
			fail:        "start",
			wantCalls:   []string{"pull", "create", "start"},
			wantReports: []string{"pulling", "starting", "failed"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemonErr := errors.New("daemon failed with " + dockerTestSecretValue)
			runtime := &fakeContainerRuntime{}
			switch tt.fail {
			case "pull":
				runtime.pullFn = func(context.Context, docker.PullImageRequest) error {
					return daemonErr
				}
			case "create":
				runtime.createFn = func(
					context.Context,
					docker.CreateContainerRequest,
				) (docker.CreateContainerResult, error) {
					return docker.CreateContainerResult{}, daemonErr
				}
			case "start":
				runtime.startFn = func(context.Context, string) error {
					return daemonErr
				}
			}
			processor, err := NewDockerTaskProcessor(runtime)
			if err != nil {
				t.Fatalf("NewDockerTaskProcessor() error = %v", err)
			}
			task := newDockerTestTask()
			session := newFakeTaskSession(
				string(deployment.StateQueued),
				0,
				task.TaskID,
				task.DeploymentID,
			)

			err = processor.ProcessTask(context.Background(), task, session)
			if err == nil {
				t.Fatal("ProcessTask() returned nil error")
			}
			if strings.Contains(err.Error(), dockerTestSecretValue) {
				t.Errorf("returned error leaked secret: %v", err)
			}
			if !strings.Contains(err.Error(), "[REDACTED]") {
				t.Errorf("returned error missing redaction marker: %v", err)
			}

			if got := runtime.callsSnapshot(); !reflect.DeepEqual(got, tt.wantCalls) {
				t.Errorf("runtime calls = %v, want %v", got, tt.wantCalls)
			}

			reports := session.reportsSnapshot()
			if len(reports) != len(tt.wantReports) {
				t.Fatalf(
					"reports = %+v, want states %v",
					reports,
					tt.wantReports,
				)
			}
			for i, wantState := range tt.wantReports {
				if reports[i].State != wantState {
					t.Errorf("report[%d].State = %q, want %q", i, reports[i].State, wantState)
				}
				if reports[i].ContainerID != "" || reports[i].ContainerName != "" {
					t.Errorf("report[%d] unexpectedly carries identity: %+v", i, reports[i])
				}
			}
			last := reports[len(reports)-1]
			if strings.TrimSpace(last.ErrorMessage) == "" {
				t.Error("failed report has empty error_message")
			}
			if strings.Contains(last.ErrorMessage, dockerTestSecretValue) {
				t.Errorf("failed report leaked secret: %q", last.ErrorMessage)
			}
			if len(last.ErrorMessage) > maxProcessorErrorMessageBytes {
				t.Errorf("failed report message length = %d", len(last.ErrorMessage))
			}
		})
	}
}

func TestDockerTaskProcessorValidatesCreateResultBeforeStart(t *testing.T) {
	expectedName, err := containerconfig.ContainerName("project-1", "deploy-1")
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}

	tests := []struct {
		name   string
		result docker.CreateContainerResult
	}{
		{
			name: "empty id",
			result: docker.CreateContainerResult{
				Name:     expectedName,
				Identity: docker.ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-1"},
			},
		},
		{
			name: "unexpected name",
			result: docker.CreateContainerResult{
				ID:       "container-1",
				Name:     "dockshift-other",
				Identity: docker.ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-1"},
			},
		},
		{
			name: "unexpected identity",
			result: docker.CreateContainerResult{
				ID:       "container-1",
				Name:     expectedName,
				Identity: docker.ContainerIdentity{ProjectID: "project-1", DeploymentID: "deploy-other"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runtime := &fakeContainerRuntime{
				createFn: func(
					context.Context,
					docker.CreateContainerRequest,
				) (docker.CreateContainerResult, error) {
					return tt.result, nil
				},
			}
			processor, err := NewDockerTaskProcessor(runtime)
			if err != nil {
				t.Fatalf("NewDockerTaskProcessor() error = %v", err)
			}
			task := newDockerTestTask()
			session := newFakeTaskSession(
				string(deployment.StateQueued),
				0,
				task.TaskID,
				task.DeploymentID,
			)

			err = processor.ProcessTask(context.Background(), task, session)
			if err == nil {
				t.Fatal("ProcessTask() returned nil error")
			}
			if got, want := runtime.callsSnapshot(), []string{"pull", "create"}; !reflect.DeepEqual(got, want) {
				t.Errorf("runtime calls = %v, want %v", got, want)
			}
			reports := session.reportsSnapshot()
			if len(reports) != 2 {
				t.Fatalf("reports = %+v, want pulling, failed", reports)
			}
			if reports[1].State != string(deployment.StateFailed) {
				t.Errorf("last report state = %q, want failed", reports[1].State)
			}
			if reports[1].ExpectedVersion != 1 {
				t.Errorf("failed report expected version = %d, want 1", reports[1].ExpectedVersion)
			}
			for _, report := range reports {
				if report.ContainerID != "" || report.ContainerName != "" {
					t.Errorf("report unexpectedly carries identity: %+v", report)
				}
			}
		})
	}
}

func TestDockerTaskProcessorSessionReportErrors(t *testing.T) {
	t.Run("pulling report failure prevents docker operations", func(t *testing.T) {
		runtime := &fakeContainerRuntime{}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
		session.hook = func(
			context.Context,
			SessionStateReport,
		) (*StateReportResult, error) {
			return nil, errors.New("server failed with " + dockerTestSecretValue)
		}

		err = processor.ProcessTask(context.Background(), task, session)
		if err == nil {
			t.Fatal("ProcessTask() returned nil error")
		}
		if strings.Contains(err.Error(), dockerTestSecretValue) {
			t.Errorf("returned error leaked secret: %v", err)
		}
		if calls := runtime.callsSnapshot(); len(calls) != 0 {
			t.Errorf("runtime calls = %v, want none", calls)
		}
		if reports := session.reportsSnapshot(); len(reports) != 1 ||
			reports[0].State != string(deployment.StatePulling) {
			t.Errorf("reports = %+v, want only pulling", reports)
		}
	})

	t.Run("starting report failure prevents start", func(t *testing.T) {
		runtime := &fakeContainerRuntime{}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
		session.hook = func(
			_ context.Context,
			report SessionStateReport,
		) (*StateReportResult, error) {
			if report.State == string(deployment.StateStarting) &&
				report.ExpectedVersion == 1 {
				return nil, errors.New("starting report rejected")
			}
			return &StateReportResult{
				DeploymentID: task.DeploymentID,
				TaskID:       task.TaskID,
				State:        report.State,
				StateVersion: report.ExpectedVersion + 1,
			}, nil
		}

		err = processor.ProcessTask(context.Background(), task, session)
		if err == nil {
			t.Fatal("ProcessTask() returned nil error")
		}
		if got, want := runtime.callsSnapshot(), []string{"pull", "create"}; !reflect.DeepEqual(got, want) {
			t.Errorf("runtime calls = %v, want %v", got, want)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 2 ||
			reports[0].State != string(deployment.StatePulling) ||
			reports[1].State != string(deployment.StateStarting) {
			t.Errorf("reports = %+v", reports)
		}
	})

	t.Run("identity report failure returns error without reporting failed", func(t *testing.T) {
		runtime := &fakeContainerRuntime{}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
		session.hook = func(
			_ context.Context,
			report SessionStateReport,
		) (*StateReportResult, error) {
			if report.ContainerID != "" {
				return nil, errors.New("identity report failed: " + dockerTestSecretValue)
			}
			version := report.ExpectedVersion + 1
			return &StateReportResult{
				DeploymentID: task.DeploymentID,
				TaskID:       task.TaskID,
				State:        report.State,
				StateVersion: version,
			}, nil
		}

		err = processor.ProcessTask(context.Background(), task, session)
		if err == nil {
			t.Fatal("ProcessTask() returned nil error")
		}
		if strings.Contains(err.Error(), dockerTestSecretValue) {
			t.Errorf("returned error leaked secret: %v", err)
		}
		if got, want := runtime.callsSnapshot(), []string{"pull", "create", "start"}; !reflect.DeepEqual(got, want) {
			t.Errorf("runtime calls = %v, want %v", got, want)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 3 || reports[2].ContainerID == "" {
			t.Fatalf("reports = %+v, want final identity report", reports)
		}
		for _, report := range reports {
			if report.State == string(deployment.StateFailed) {
				t.Errorf("unexpected failed report after successful start: %+v", report)
			}
		}
	})

	t.Run("nil state report result is unexpected response", func(t *testing.T) {
		runtime := &fakeContainerRuntime{}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
		session.hook = func(
			context.Context,
			SessionStateReport,
		) (*StateReportResult, error) {
			return nil, nil
		}

		err = processor.ProcessTask(context.Background(), task, session)
		if !errors.Is(err, ErrUnexpectedResponse) {
			t.Fatalf("ProcessTask() error = %v, want ErrUnexpectedResponse", err)
		}
		if calls := runtime.callsSnapshot(); len(calls) != 0 {
			t.Errorf("runtime calls = %v, want none", calls)
		}
	})
}

func TestDockerTaskProcessorFailReportErrorIsJoined(t *testing.T) {
	operationErr := errors.New("pull failed: " + dockerTestSecretValue)
	runtime := &fakeContainerRuntime{
		pullFn: func(context.Context, docker.PullImageRequest) error {
			return operationErr
		},
	}
	processor, err := NewDockerTaskProcessor(runtime)
	if err != nil {
		t.Fatal(err)
	}
	task := newDockerTestTask()
	session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
	session.hook = func(
		_ context.Context,
		report SessionStateReport,
	) (*StateReportResult, error) {
		if report.State == string(deployment.StateFailed) {
			return nil, errors.New("failed-state report rejected: " + dockerTestSecretValue)
		}
		return &StateReportResult{
			DeploymentID: task.DeploymentID,
			TaskID:       task.TaskID,
			State:        report.State,
			StateVersion: report.ExpectedVersion + 1,
		}, nil
	}

	err = processor.ProcessTask(context.Background(), task, session)
	if err == nil {
		t.Fatal("ProcessTask() returned nil error")
	}
	if strings.Contains(err.Error(), dockerTestSecretValue) {
		t.Errorf("returned error leaked secret: %v", err)
	}
	if !strings.Contains(err.Error(), "report failed state") {
		t.Errorf("returned error = %v, want joined report error", err)
	}
	if !errors.Is(err, operationErr) {
		t.Errorf("returned error does not wrap operation error: %v", err)
	}
}

func TestDockerTaskProcessorRetryWhileStartingIsIdempotent(t *testing.T) {
	runtime := &fakeContainerRuntime{}
	createCalls := 0
	runtime.createFn = func(
		ctx context.Context,
		request docker.CreateContainerRequest,
	) (docker.CreateContainerResult, error) {
		createCalls++
		name, err := containerconfig.ContainerName(
			request.Identity.ProjectID,
			request.Identity.DeploymentID,
		)
		if err != nil {
			return docker.CreateContainerResult{}, err
		}
		return docker.CreateContainerResult{
			ID:       "container-existing-1",
			Name:     name,
			Identity: request.Identity,
			Reused:   createCalls > 1,
		}, nil
	}
	processor, err := NewDockerTaskProcessor(runtime)
	if err != nil {
		t.Fatal(err)
	}

	task := newDockerTestTask()
	firstSession := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
	if err := processor.ProcessTask(context.Background(), task, firstSession); err != nil {
		t.Fatalf("first ProcessTask() error = %v", err)
	}
	state, _, containerID, containerName := firstSession.stateSnapshot()
	if state != string(deployment.StateHealthy) || containerID != "container-existing-1" {
		t.Fatalf("first session state = (%q, %q, %q)", state, containerID, containerName)
	}

	retryTask := newDockerTestTask()
	retryTask.Attempt = 2
	retryTask.DeploymentState = string(deployment.StateStarting)
	retryTask.DeploymentStateVersion = 2
	retrySession := newFakeTaskSession("starting", 2, retryTask.TaskID, retryTask.DeploymentID)
	if err := processor.ProcessTask(context.Background(), retryTask, retrySession); err != nil {
		t.Fatalf("retry ProcessTask() error = %v", err)
	}

	if got, want := runtime.callsSnapshot(), []string{
		"pull", "create", "start",
		"pull", "create", "start",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("runtime calls = %v, want %v", got, want)
	}
	if got := runtime.startSnapshot(); !reflect.DeepEqual(got, []string{"container-existing-1", "container-existing-1"}) {
		t.Errorf("start refs = %v", got)
	}
	if createCalls != 2 {
		t.Errorf("create calls = %d, want 2", createCalls)
	}

	reports := retrySession.reportsSnapshot()
	if len(reports) != 3 {
		t.Fatalf("retry reports = %+v, want identity+healthcheck+healthy", reports)
	}
	if reports[0].State != string(deployment.StateStarting) || reports[0].ContainerID != "container-existing-1" || reports[0].ContainerName != containerName {
		t.Errorf("identity report = %+v", reports[0])
	}
	if reports[1].State != string(deployment.StateHealthcheck) || reports[2].State != string(deployment.StateHealthy) {
		t.Errorf("retry reports = %+v", reports)
	}
}

func TestDockerTaskProcessorRetryFromPullingRenewsPullingAndContinues(t *testing.T) {
	runtime := &fakeContainerRuntime{}
	processor, err := NewDockerTaskProcessor(runtime)
	if err != nil {
		t.Fatal(err)
	}
	task := newDockerTestTask()
	task.DeploymentState = string(deployment.StatePulling)
	task.DeploymentStateVersion = 1
	session := newFakeTaskSession("pulling", 1, task.TaskID, task.DeploymentID)

	if err := processor.ProcessTask(context.Background(), task, session); err != nil {
		t.Fatalf("ProcessTask() error = %v", err)
	}

	reports := session.reportsSnapshot()
	if len(reports) != 5 {
		t.Fatalf("reports = %+v, want pulling,starting,identity,healthcheck,healthy", reports)
	}
	if reports[0].State != string(deployment.StatePulling) || reports[0].ExpectedVersion != 1 {
		t.Errorf("first report = %+v", reports[0])
	}
	if reports[1].State != string(deployment.StateStarting) || reports[1].ExpectedVersion != 1 {
		t.Errorf("second report = %+v", reports[1])
	}
	if reports[3].State != string(deployment.StateHealthcheck) || reports[4].State != string(deployment.StateHealthy) {
		t.Errorf("tail reports = %+v", reports[3:])
	}
}

func TestDockerTaskProcessorCancellationAndTimeout(t *testing.T) {
	t.Run("cancellation during pull reports no failed state", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runtime := &fakeContainerRuntime{
			pullFn: func(ctx context.Context, _ docker.PullImageRequest) error {
				cancel()
				return ctx.Err()
			},
		}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)

		err = processor.ProcessTask(ctx, task, session)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ProcessTask() error = %v, want context.Canceled", err)
		}
		if got, want := runtime.callsSnapshot(), []string{"pull"}; !reflect.DeepEqual(got, want) {
			t.Errorf("runtime calls = %v, want %v", got, want)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 1 || reports[0].State != string(deployment.StatePulling) {
			t.Errorf("reports = %+v, want only pulling", reports)
		}
	})

	t.Run("cancellation before processing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		runtime := &fakeContainerRuntime{}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)

		err = processor.ProcessTask(ctx, task, session)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ProcessTask() error = %v, want context.Canceled", err)
		}
		if calls := runtime.callsSnapshot(); len(calls) != 0 {
			t.Errorf("runtime calls = %v, want none", calls)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 1 || reports[0].State != string(deployment.StatePulling) {
			t.Errorf("reports = %+v, want only attempted pulling report", reports)
		}
	})

	t.Run("timeout during pull", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		defer cancel()
		runtime := &fakeContainerRuntime{
			pullFn: func(ctx context.Context, _ docker.PullImageRequest) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)

		err = processor.ProcessTask(ctx, task, session)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ProcessTask() error = %v, want context.DeadlineExceeded", err)
		}
		if got, want := runtime.callsSnapshot(), []string{"pull"}; !reflect.DeepEqual(got, want) {
			t.Errorf("runtime calls = %v, want %v", got, want)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 1 || reports[0].State != string(deployment.StatePulling) {
			t.Errorf("reports = %+v, want only pulling", reports)
		}
	})

	t.Run("operation timeout error while context alive reports failed", func(t *testing.T) {
		runtime := &fakeContainerRuntime{
			pullFn: func(context.Context, docker.PullImageRequest) error {
				return fmt.Errorf("pull timed out: %w", context.DeadlineExceeded)
			},
		}
		processor, err := NewDockerTaskProcessor(runtime)
		if err != nil {
			t.Fatal(err)
		}
		task := newDockerTestTask()
		session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)

		err = processor.ProcessTask(context.Background(), task, session)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("ProcessTask() error = %v, want DeadlineExceeded", err)
		}
		reports := session.reportsSnapshot()
		if len(reports) != 2 ||
			reports[0].State != string(deployment.StatePulling) ||
			reports[1].State != string(deployment.StateFailed) {
			t.Errorf("reports = %+v, want pulling, failed", reports)
		}
	})
}

func TestDockerTaskProcessorDoesNotExposeStopOrRemove(t *testing.T) {
	var runtime ContainerRuntime = &fakeContainerRuntime{}
	// ContainerRuntime intentionally has no StopContainer or
	// RemoveContainer method; this compile-time assertion documents that
	// the processor cannot stop or remove existing containers.
	if _, ok := any(runtime).(interface {
		StopContainer(context.Context, string, *int) error
	}); ok {
		t.Fatal("ContainerRuntime unexpectedly exposes StopContainer")
	}
	if _, ok := any(runtime).(interface {
		RemoveContainer(context.Context, string) error
	}); ok {
		t.Fatal("ContainerRuntime unexpectedly exposes RemoveContainer")
	}
}
