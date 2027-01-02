package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/client"

	"dockshift/internal/containerconfig"
	"dockshift/internal/deployment"
	"dockshift/internal/docker"
)

type fakeDockerEngine struct {
	mu sync.Mutex

	calls []string

	containersByID   map[string]*container.InspectResponse
	containersByName map[string]*container.InspectResponse
	nextID           int

	pullRefs    []string
	createOpts  []client.ContainerCreateOptions
	inspectRefs []string
	startIDs    []string
	stopIDs     []string
	removeIDs   []string
}

func newFakeDockerEngine() *fakeDockerEngine {
	return &fakeDockerEngine{
		containersByID:   make(map[string]*container.InspectResponse),
		containersByName: make(map[string]*container.InspectResponse),
	}
}

func (f *fakeDockerEngine) recordLocked(call string) {
	f.calls = append(f.calls, call)
}

func (f *fakeDockerEngine) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked(call)
}

func (f *fakeDockerEngine) addContainer(
	id string,
	name string,
	labels map[string]string,
	running bool,
) *container.InspectResponse {
	f.mu.Lock()
	defer f.mu.Unlock()

	name = strings.TrimPrefix(name, "/")
	status := container.StateCreated
	if running {
		status = container.StateRunning
	}
	response := &container.InspectResponse{
		ID:    id,
		Name:  "/" + name,
		Image: "ghcr.io/example/app:v1.2.3",
		State: &container.State{
			Status:  status,
			Running: running,
		},
		Config: &container.Config{
			Image:  "ghcr.io/example/app:v1.2.3",
			Labels: copyStringMap(labels),
			Env:    []string{"OLD_SECRET=must-not-leak"},
		},
	}
	f.containersByID[id] = response
	f.containersByName[name] = response
	return response
}

func copyStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func (f *fakeDockerEngine) lookupLocked(ref string) (*container.InspectResponse, bool) {
	ref = strings.TrimPrefix(ref, "/")
	if response, ok := f.containersByID[ref]; ok {
		return response, true
	}
	if response, ok := f.containersByName[ref]; ok {
		return response, true
	}
	return nil, false
}

func (f *fakeDockerEngine) Close() error {
	f.record("Close")
	return nil
}

func (f *fakeDockerEngine) Ping(
	context.Context,
	client.PingOptions,
) (client.PingResult, error) {
	f.record("Ping")
	return client.PingResult{APIVersion: "1.57"}, nil
}

func (f *fakeDockerEngine) ImagePull(
	_ context.Context,
	ref string,
	_ client.ImagePullOptions,
) (client.ImagePullResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ImagePull")
	f.pullRefs = append(f.pullRefs, ref)
	return &fakeDockerPullResponse{}, nil
}

func (f *fakeDockerEngine) ContainerCreate(
	_ context.Context,
	options client.ContainerCreateOptions,
) (client.ContainerCreateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ContainerCreate")
	f.createOpts = append(f.createOpts, options)

	if _, exists := f.containersByName[strings.TrimPrefix(options.Name, "/")]; exists {
		return client.ContainerCreateResult{}, cerrdefs.ErrAlreadyExists.WithMessage(
			"container name already in use",
		)
	}

	f.nextID++
	id := fmt.Sprintf("new-container-%d", f.nextID)
	config := &container.Config{}
	if options.Config != nil {
		configCopy := *options.Config
		configCopy.Labels = copyStringMap(options.Config.Labels)
		configCopy.Env = append([]string(nil), options.Config.Env...)
		config = &configCopy
	}
	var hostConfig *container.HostConfig
	if options.HostConfig != nil {
		hostCopy := *options.HostConfig
		hostConfig = &hostCopy
	}
	response := &container.InspectResponse{
		ID:    id,
		Name:  "/" + strings.TrimPrefix(options.Name, "/"),
		Image: config.Image,
		State: &container.State{
			Status:  container.StateCreated,
			Running: false,
		},
		Config:     config,
		HostConfig: hostConfig,
	}
	f.containersByID[id] = response
	f.containersByName[strings.TrimPrefix(options.Name, "/")] = response

	return client.ContainerCreateResult{ID: id}, nil
}

func (f *fakeDockerEngine) ContainerStart(
	_ context.Context,
	containerID string,
	_ client.ContainerStartOptions,
) (client.ContainerStartResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ContainerStart")
	f.startIDs = append(f.startIDs, containerID)

	response, ok := f.lookupLocked(containerID)
	if !ok {
		return client.ContainerStartResult{}, cerrdefs.ErrNotFound.WithMessage(
			"no such container",
		)
	}
	if response.State == nil {
		response.State = &container.State{}
	}
	response.State.Status = container.StateRunning
	response.State.Running = true
	return client.ContainerStartResult{}, nil
}

func (f *fakeDockerEngine) ContainerInspect(
	_ context.Context,
	containerID string,
	_ client.ContainerInspectOptions,
) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ContainerInspect")
	f.inspectRefs = append(f.inspectRefs, containerID)

	response, ok := f.lookupLocked(containerID)
	if !ok {
		return client.ContainerInspectResult{}, cerrdefs.ErrNotFound.WithMessage(
			"no such container",
		)
	}
	copyResponse := *response
	if response.State != nil {
		stateCopy := *response.State
		copyResponse.State = &stateCopy
	}
	if response.Config != nil {
		configCopy := *response.Config
		configCopy.Labels = copyStringMap(response.Config.Labels)
		configCopy.Env = append([]string(nil), response.Config.Env...)
		copyResponse.Config = &configCopy
	}
	return client.ContainerInspectResult{Container: copyResponse}, nil
}

func (f *fakeDockerEngine) ContainerStop(
	_ context.Context,
	containerID string,
	_ client.ContainerStopOptions,
) (client.ContainerStopResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ContainerStop")
	f.stopIDs = append(f.stopIDs, containerID)
	if response, ok := f.lookupLocked(containerID); ok && response.State != nil {
		response.State.Status = container.StateExited
		response.State.Running = false
	}
	return client.ContainerStopResult{}, nil
}

func (f *fakeDockerEngine) ContainerRemove(
	_ context.Context,
	containerID string,
	_ client.ContainerRemoveOptions,
) (client.ContainerRemoveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordLocked("ContainerRemove")
	f.removeIDs = append(f.removeIDs, containerID)
	if response, ok := f.lookupLocked(containerID); ok {
		delete(f.containersByID, response.ID)
		delete(f.containersByName, strings.TrimPrefix(response.Name, "/"))
	}
	return client.ContainerRemoveResult{}, nil
}

func (f *fakeDockerEngine) ContainerLogs(
	context.Context,
	string,
	client.ContainerLogsOptions,
) (client.ContainerLogsResult, error) {
	f.record("ContainerLogs")
	return nil, errors.New("unexpected ContainerLogs call")
}

func (f *fakeDockerEngine) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for _, candidate := range f.calls {
		if candidate == call {
			total++
		}
	}
	return total
}

func (f *fakeDockerEngine) snapshot() (
	pullRefs []string,
	createOpts []client.ContainerCreateOptions,
	inspectRefs []string,
	startIDs []string,
	stopIDs []string,
	removeIDs []string,
) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.pullRefs...),
		append([]client.ContainerCreateOptions(nil), f.createOpts...),
		append([]string(nil), f.inspectRefs...),
		append([]string(nil), f.startIDs...),
		append([]string(nil), f.stopIDs...),
		append([]string(nil), f.removeIDs...)
}

func (f *fakeDockerEngine) container(idOrName string) (
	*container.InspectResponse,
	bool,
) {
	f.mu.Lock()
	defer f.mu.Unlock()
	response, ok := f.lookupLocked(idOrName)
	if !ok {
		return nil, false
	}
	copyResponse := *response
	if response.State != nil {
		stateCopy := *response.State
		copyResponse.State = &stateCopy
	}
	return &copyResponse, true
}

type fakeDockerPullResponse struct{}

func (*fakeDockerPullResponse) Read([]byte) (int, error) {
	return 0, io.EOF
}

func (*fakeDockerPullResponse) Close() error {
	return nil
}

func (*fakeDockerPullResponse) JSONMessages(
	context.Context,
) iter.Seq2[jsonstream.Message, error] {
	return func(func(jsonstream.Message, error) bool) {}
}

func (*fakeDockerPullResponse) Wait(context.Context) error {
	return nil
}

func newTestDockerAdapter(
	t *testing.T,
	engine *fakeDockerEngine,
) *docker.Adapter {
	t.Helper()

	adapter, err := docker.NewWithEngine(
		context.Background(),
		docker.Config{
			Host:           "http://127.0.0.1:2375",
			RequestTimeout: time.Second,
			PullTimeout:    time.Second,
		},
		engine,
	)
	if err != nil {
		t.Fatalf("docker.NewWithEngine() error = %v", err)
	}
	t.Cleanup(func() {
		if err := adapter.Close(); err != nil {
			t.Errorf("adapter.Close() error = %v", err)
		}
	})
	return adapter
}

func ownedLabels(projectID, deploymentID string) map[string]string {
	return map[string]string{
		docker.LabelManaged:      "true",
		docker.LabelManagedBy:    docker.ManagedByValue,
		docker.LabelProjectID:    projectID,
		docker.LabelDeploymentID: deploymentID,
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestDockerTaskProcessorWithAdapterOwnershipAndActiveContainerSafety(
	t *testing.T,
) {
	const projectID = "project-1"
	const activeDeploymentID = "deploy-active"

	activeName, err := containerconfig.ContainerName(projectID, activeDeploymentID)
	if err != nil {
		t.Fatalf("ContainerName(active) error = %v", err)
	}
	newName, err := containerconfig.ContainerName(projectID, "deploy-1")
	if err != nil {
		t.Fatalf("ContainerName(new) error = %v", err)
	}

	engine := newFakeDockerEngine()
	engine.addContainer(
		"active-container-id",
		activeName,
		ownedLabels(projectID, activeDeploymentID),
		true,
	)
	adapter := newTestDockerAdapter(t, engine)
	processor, err := NewDockerTaskProcessor(adapter)
	if err != nil {
		t.Fatalf("NewDockerTaskProcessor() error = %v", err)
	}

	task := newDockerTestTask()
	firstSession := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
	if err := processor.ProcessTask(context.Background(), task, firstSession); err != nil {
		t.Fatalf("first ProcessTask() error = %v", err)
	}

	pullRefs, createOpts, inspectRefs, startIDs, stopIDs, removeIDs := engine.snapshot()
	if len(pullRefs) != 1 || pullRefs[0] != "ghcr.io/example/app:v1.2.3" {
		t.Errorf("pull refs = %v", pullRefs)
	}
	if len(createOpts) != 1 {
		t.Fatalf("create options count = %d, want 1", len(createOpts))
	}
	created := createOpts[0]
	if created.Name != newName {
		t.Errorf("create name = %q, want %q", created.Name, newName)
	}
	if created.Config == nil || created.Config.Image != "ghcr.io/example/app:v1.2.3" {
		t.Errorf("create config = %+v", created.Config)
	}
	wantEnv := []string{
		"API_TOKEN=" + dockerTestSecretValue,
		"APP_ENV=production",
	}
	if created.Config == nil ||
		len(created.Config.Env) != len(wantEnv) ||
		created.Config.Env[0] != wantEnv[0] ||
		created.Config.Env[1] != wantEnv[1] {
		t.Errorf("create env = %v, want %v", created.Config.Env, wantEnv)
	}
	if created.Config == nil {
		t.Fatal("create config is nil")
	}
	for key, wantValue := range ownedLabels(projectID, "deploy-1") {
		if got := created.Config.Labels[key]; got != wantValue {
			t.Errorf("create label %s = %q, want %q", key, got, wantValue)
		}
	}
	if created.HostConfig == nil {
		t.Fatal("create host config is nil")
	}
	if created.HostConfig.Resources.NanoCPUs != task.Config.CPULimitNano {
		t.Errorf(
			"NanoCPUs = %d, want %d",
			created.HostConfig.Resources.NanoCPUs,
			task.Config.CPULimitNano,
		)
	}
	if created.HostConfig.Resources.Memory != task.Config.MemoryLimitBytes {
		t.Errorf(
			"Memory = %d, want %d",
			created.HostConfig.Resources.Memory,
			task.Config.MemoryLimitBytes,
		)
	}
	if len(created.HostConfig.PortBindings) != 2 {
		t.Errorf("port bindings = %+v, want 2", created.HostConfig.PortBindings)
	}
	if len(created.HostConfig.Mounts) != 2 {
		t.Errorf("mounts = %+v, want 2", created.HostConfig.Mounts)
	}

	if len(startIDs) != 1 || startIDs[0] != "new-container-1" {
		t.Errorf("start IDs = %v, want [new-container-1]", startIDs)
	}
	if containsString(startIDs, "active-container-id") {
		t.Error("processor started the old active container")
	}
	if len(stopIDs) != 0 || len(removeIDs) != 0 {
		t.Errorf("stop IDs = %v, remove IDs = %v, want none", stopIDs, removeIDs)
	}
	if containsString(inspectRefs, "active-container-id") ||
		containsString(inspectRefs, activeName) {
		t.Errorf("processor inspected the old active container: %v", inspectRefs)
	}

	activeAfterFirst, ok := engine.container("active-container-id")
	if !ok {
		t.Fatal("old active container was removed")
	}
	if activeAfterFirst.State == nil || !activeAfterFirst.State.Running {
		t.Errorf("old active container is no longer running: %+v", activeAfterFirst.State)
	}

	state, version, containerID, containerName := firstSession.stateSnapshot()
	if state != string(deployment.StateStarting) ||
		version != 2 ||
		containerID != "new-container-1" ||
		containerName != newName {
		t.Fatalf(
			"first session state = (%q, %d, %q, %q)",
			state,
			version,
			containerID,
			containerName,
		)
	}

	// A retried task while deployment state is starting must reuse the
	// existing owned container without creating a duplicate.
	retryTask := newDockerTestTask()
	retryTask.Attempt = 2
	retryTask.DeploymentState = string(deployment.StateStarting)
	retryTask.DeploymentStateVersion = 2
	retrySession := newFakeTaskSession("starting", 2, retryTask.TaskID, retryTask.DeploymentID)
	if err := processor.ProcessTask(context.Background(), retryTask, retrySession); err != nil {
		t.Fatalf("retry ProcessTask() error = %v", err)
	}

	pullRefs, createOpts, inspectRefs, startIDs, stopIDs, removeIDs = engine.snapshot()
	if len(pullRefs) != 2 {
		t.Errorf("pull refs count = %d, want 2", len(pullRefs))
	}
	if len(createOpts) != 1 {
		t.Errorf("create count = %d, want 1 (retry must reuse existing container)", len(createOpts))
	}
	if len(startIDs) != 2 ||
		startIDs[0] != "new-container-1" ||
		startIDs[1] != "new-container-1" {
		t.Errorf("start IDs = %v, want both targeting new-container-1", startIDs)
	}
	if len(stopIDs) != 0 || len(removeIDs) != 0 {
		t.Errorf("stop IDs = %v, remove IDs = %v, want none", stopIDs, removeIDs)
	}
	if containsString(inspectRefs, "active-container-id") ||
		containsString(inspectRefs, activeName) {
		t.Errorf("retry inspected the old active container: %v", inspectRefs)
	}
	if containsString(inspectRefs, "new-container-1") == false {
		t.Errorf("retry did not inspect the deterministic/new container: %v", inspectRefs)
	}

	retryReports := retrySession.reportsSnapshot()
	if len(retryReports) != 1 {
		t.Fatalf("retry reports = %+v, want only identity report", retryReports)
	}
	if retryReports[0].ContainerID != "new-container-1" ||
		retryReports[0].ContainerName != newName ||
		retryReports[0].ExpectedVersion != 2 {
		t.Errorf("retry identity report = %+v", retryReports[0])
	}

	activeAfterRetry, ok := engine.container("active-container-id")
	if !ok {
		t.Fatal("old active container was removed after retry")
	}
	if activeAfterRetry.State == nil || !activeAfterRetry.State.Running {
		t.Errorf("old active container stopped after retry: %+v", activeAfterRetry.State)
	}
	startedContainer, ok := engine.container("new-container-1")
	if !ok {
		t.Fatal("new container missing")
	}
	if startedContainer.State == nil || !startedContainer.State.Running {
		t.Errorf("new container is not running: %+v", startedContainer.State)
	}
}

func TestDockerTaskProcessorWithAdapterRejectsIncompatibleOwnedReuse(
	t *testing.T,
) {
	engine := newFakeDockerEngine()
	adapter := newTestDockerAdapter(t, engine)

	task := newDockerTestTask()
	const previousSecret = "previous-secret-value"
	preparedExisting, err := adapter.CreateContainer(
		context.Background(),
		docker.CreateContainerRequest{
			Identity: docker.ContainerIdentity{
				ProjectID:    task.ProjectID,
				DeploymentID: task.DeploymentID,
			},
			Image: "ghcr.io/example/app:v1.2.3",
			Env:   []string{"API_TOKEN=" + previousSecret},
		},
	)
	if err != nil {
		t.Fatalf("seed CreateContainer() error = %v", err)
	}
	if preparedExisting.Reused {
		t.Fatal("seed container unexpectedly reused")
	}

	processor, err := NewDockerTaskProcessor(adapter)
	if err != nil {
		t.Fatalf("NewDockerTaskProcessor() error = %v", err)
	}
	session := newFakeTaskSession(
		"queued",
		0,
		task.TaskID,
		task.DeploymentID,
	)
	err = processor.ProcessTask(context.Background(), task, session)
	if err == nil {
		t.Fatal("ProcessTask() silently reused an incompatible owned container")
	}
	if !errors.Is(err, docker.ErrContainerConfigMismatch) {
		t.Fatalf(
			"ProcessTask() error = %v, want ErrContainerConfigMismatch",
			err,
		)
	}

	_, createOpts, inspectRefs, startIDs, stopIDs, removeIDs := engine.snapshot()
	if len(createOpts) != 1 {
		t.Errorf(
			"create count = %d, want 1 (only the seeded container)",
			len(createOpts),
		)
	}
	if len(startIDs) != 0 || len(stopIDs) != 0 || len(removeIDs) != 0 {
		t.Errorf(
			"start=%v stop=%v remove=%v, want no container mutations",
			startIDs,
			stopIDs,
			removeIDs,
		)
	}
	if !containsString(inspectRefs, determinedContainerNameForTest(t, task)) {
		t.Errorf("adapter did not inspect deterministic container name: %v", inspectRefs)
	}
	existing, ok := engine.container(preparedExisting.ID)
	if !ok {
		t.Fatal("incompatible owned container was removed")
	}
	if existing.State == nil || existing.State.Running {
		t.Errorf("incompatible owned container state changed: %+v", existing.State)
	}

	reports := session.reportsSnapshot()
	if len(reports) != 2 ||
		reports[0].State != string(deployment.StatePulling) ||
		reports[1].State != string(deployment.StateFailed) {
		t.Fatalf("reports = %+v, want pulling and failed", reports)
	}
	for _, secret := range []string{previousSecret, dockerTestSecretValue} {
		if strings.Contains(reports[1].ErrorMessage, secret) ||
			strings.Contains(err.Error(), secret) {
			t.Fatalf("incompatible reuse error leaked secret value")
		}
	}
}

func determinedContainerNameForTest(t *testing.T, task Task) string {
	t.Helper()
	name, err := containerconfig.ContainerName(
		task.ProjectID,
		task.DeploymentID,
	)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}
	return name
}

func TestDockerTaskProcessorWithAdapterRejectsNonOwnedContainers(
	t *testing.T,
) {
	const projectID = "project-1"
	const deploymentID = "deploy-1"
	newName, err := containerconfig.ContainerName(projectID, deploymentID)
	if err != nil {
		t.Fatalf("ContainerName() error = %v", err)
	}

	tests := []struct {
		name   string
		labels map[string]string
	}{
		{
			name:   "non-owned container",
			labels: map[string]string{"app": "someone-else"},
		},
		{
			name:   "missing managed label",
			labels: map[string]string{docker.LabelManagedBy: docker.ManagedByValue},
		},
		{
			name:   "different dockShift identity",
			labels: ownedLabels(projectID, "deploy-other"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine := newFakeDockerEngine()
			engine.addContainer(
				"existing-container-id",
				newName,
				tt.labels,
				true,
			)
			adapter := newTestDockerAdapter(t, engine)
			processor, err := NewDockerTaskProcessor(adapter)
			if err != nil {
				t.Fatalf("NewDockerTaskProcessor() error = %v", err)
			}

			task := newDockerTestTask()
			session := newFakeTaskSession("queued", 0, task.TaskID, task.DeploymentID)
			err = processor.ProcessTask(context.Background(), task, session)
			if err == nil {
				t.Fatal("ProcessTask() adopted a non-owned container")
			}
			if !errors.Is(err, docker.ErrContainerNotOwned) {
				t.Errorf("ProcessTask() error = %v, want ErrContainerNotOwned", err)
			}

			_, createOpts, inspectRefs, startIDs, stopIDs, removeIDs := engine.snapshot()
			if len(createOpts) != 0 {
				t.Errorf("create options = %+v, want none", createOpts)
			}
			if len(startIDs) != 0 {
				t.Errorf("start IDs = %v, want none", startIDs)
			}
			if len(stopIDs) != 0 || len(removeIDs) != 0 {
				t.Errorf("stop IDs = %v, remove IDs = %v, want none", stopIDs, removeIDs)
			}
			if containsString(inspectRefs, "existing-container-id") {
				t.Errorf("adapter started/reinspected existing container by ID: %v", inspectRefs)
			}

			existing, ok := engine.container("existing-container-id")
			if !ok {
				t.Fatal("non-owned container was removed")
			}
			if existing.State == nil || !existing.State.Running {
				t.Errorf("non-owned container was stopped: %+v", existing.State)
			}

			reports := session.reportsSnapshot()
			if len(reports) != 2 ||
				reports[0].State != string(deployment.StatePulling) ||
				reports[1].State != string(deployment.StateFailed) {
				t.Errorf("reports = %+v, want pulling, failed", reports)
			}
		})
	}
}
