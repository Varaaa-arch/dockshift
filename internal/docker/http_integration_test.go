package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

type recordedRequest struct {
	method   string
	path     string
	rawQuery string
	auth     string
	body     []byte
}

type fakeDockerDaemon struct {
	mu sync.Mutex

	apiVersion string
	requests   []recordedRequest

	containers map[string]*container.InspectResponse
	nextID     int

	pullStatus int
	pullBody   string

	inspectStatus int
	createStatus  int
	startStatus   int
	stopStatus    int
	removeStatus  int
	logsStatus    int

	logsPayload []byte
}

func newFakeDockerDaemon(t *testing.T, apiVersion string) (*fakeDockerDaemon, *httptest.Server) {
	t.Helper()
	daemon := &fakeDockerDaemon{
		apiVersion:  apiVersion,
		containers:  make(map[string]*container.InspectResponse),
		logsPayload: append(logFrame(1, "2027-01-01T00:00:00Z out line\n"), logFrame(2, "2027-01-01T00:00:01Z err line\n")...),
	}
	server := httptest.NewServer(daemon)
	t.Cleanup(server.Close)
	return daemon, server
}

func (d *fakeDockerDaemon) AddContainer(inspect *container.InspectResponse) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.storeLocked(inspect)
}

func (d *fakeDockerDaemon) storeLocked(inspect *container.InspectResponse) {
	d.containers[inspect.ID] = inspect
	if name := strings.TrimPrefix(inspect.Name, "/"); name != "" {
		d.containers[name] = inspect
	}
}

func (d *fakeDockerDaemon) findLocked(ref string) *container.InspectResponse {
	if inspect, ok := d.containers[ref]; ok {
		return inspect
	}
	return d.containers[strings.TrimPrefix(ref, "/")]
}

func (d *fakeDockerDaemon) findByNameLocked(name string) *container.InspectResponse {
	return d.containers[strings.TrimPrefix(name, "/")]
}

func cloneInspect(inspect *container.InspectResponse) container.InspectResponse {
	out := *inspect
	if inspect.State != nil {
		state := *inspect.State
		out.State = &state
	}
	if inspect.Config != nil {
		config := *inspect.Config
		out.Config = &config
	}
	return out
}

func (d *fakeDockerDaemon) Requests() []recordedRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]recordedRequest, len(d.requests))
	copy(out, d.requests)
	return out
}

func (d *fakeDockerDaemon) CountRequests(method, pathSuffix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	count := 0
	for _, req := range d.requests {
		if req.method == method && strings.HasSuffix(req.path, pathSuffix) {
			count++
		}
	}
	return count
}

func (d *fakeDockerDaemon) FindRequest(method, pathSuffix string) (recordedRequest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, req := range d.requests {
		if req.method == method && strings.HasSuffix(req.path, pathSuffix) {
			return req, true
		}
	}
	return recordedRequest{}, false
}

func (d *fakeDockerDaemon) SetPull(status int, body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pullStatus = status
	d.pullBody = body
}

func (d *fakeDockerDaemon) SetInspectStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.inspectStatus = status
}

func (d *fakeDockerDaemon) SetCreateStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.createStatus = status
}

func (d *fakeDockerDaemon) SetStartStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.startStatus = status
}

func (d *fakeDockerDaemon) SetStopStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopStatus = status
}

func (d *fakeDockerDaemon) SetRemoveStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.removeStatus = status
}

func (d *fakeDockerDaemon) SetLogsStatus(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logsStatus = status
}

func (d *fakeDockerDaemon) HasContainer(ref string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.findLocked(ref) != nil
}

func (d *fakeDockerDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))

	d.mu.Lock()
	d.requests = append(d.requests, recordedRequest{
		method:   r.Method,
		path:     r.URL.Path,
		rawQuery: r.URL.RawQuery,
		auth:     r.Header.Get("X-Registry-Auth"),
		body:     body,
	})
	apiVersion := d.apiVersion
	versionPrefix := "/v" + apiVersion
	d.mu.Unlock()

	if r.URL.Path == "/_ping" {
		w.Header().Set("Api-Version", apiVersion)
		w.Header().Set("Ostype", "linux")
		w.Header().Set("Docker-Experimental", "false")
		w.WriteHeader(http.StatusOK)
		return
	}
	if !strings.HasPrefix(r.URL.Path, versionPrefix+"/") {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("unexpected unversioned path %s (want %s)", r.URL.Path, versionPrefix))
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, versionPrefix)

	switch {
	case rest == "/images/create" && r.Method == http.MethodPost:
		d.handlePull(w)
		return
	case rest == "/containers/create" && r.Method == http.MethodPost:
		d.handleCreate(w, r, body)
		return
	case strings.HasPrefix(rest, "/containers/"):
		tail := strings.TrimPrefix(rest, "/containers/")
		switch {
		case strings.HasSuffix(tail, "/json") && r.Method == http.MethodGet:
			d.handleInspect(w, strings.TrimSuffix(tail, "/json"))
			return
		case strings.HasSuffix(tail, "/start") && r.Method == http.MethodPost:
			d.handleStart(w, strings.TrimSuffix(tail, "/start"))
			return
		case strings.HasSuffix(tail, "/stop") && r.Method == http.MethodPost:
			d.handleStop(w, strings.TrimSuffix(tail, "/stop"))
			return
		case strings.HasSuffix(tail, "/logs") && r.Method == http.MethodGet:
			d.handleLogs(w, r, strings.TrimSuffix(tail, "/logs"))
			return
		case !strings.Contains(tail, "/") && r.Method == http.MethodDelete:
			d.handleRemove(w, tail)
			return
		}
	}

	writeJSONError(w, http.StatusNotFound, "route not found")
}

func (d *fakeDockerDaemon) handlePull(w http.ResponseWriter) {
	d.mu.Lock()
	status := d.pullStatus
	body := d.pullBody
	d.mu.Unlock()

	if status == 0 {
		status = http.StatusOK
	}
	if body == "" {
		body = "{\"status\":\"Pulling\"}\n{\"status\":\"Done\"}\n"
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status >= 200 && status < 300 {
		_, _ = io.WriteString(w, body)
		return
	}
	_, _ = io.WriteString(w, body)
}

func (d *fakeDockerDaemon) handleCreate(w http.ResponseWriter, r *http.Request, body []byte) {
	d.mu.Lock()
	status := d.createStatus
	d.mu.Unlock()
	if status != 0 {
		writeJSONError(w, status, "forced create failure")
		return
	}

	var request struct {
		Image        string
		Env          []string
		Labels       map[string]string
		ExposedPorts map[string]struct{}
		HostConfig   *container.HostConfig
	}
	if err := json.Unmarshal(body, &request); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid create JSON")
		return
	}

	name := r.URL.Query().Get("name")
	d.mu.Lock()
	defer d.mu.Unlock()
	if name != "" && d.findByNameLocked(name) != nil {
		writeJSONError(w, http.StatusConflict, "Conflict. The container name is already in use")
		return
	}

	d.nextID++
	id := fmt.Sprintf("cid-%d", d.nextID)
	var exposedPorts network.PortSet
	if len(request.ExposedPorts) > 0 {
		exposedPorts = make(network.PortSet, len(request.ExposedPorts))
		for rawPort := range request.ExposedPorts {
			parsedPort, err := network.ParsePort(rawPort)
			if err == nil {
				exposedPorts[parsedPort] = struct{}{}
			}
		}
	}
	inspect := &container.InspectResponse{
		ID:    id,
		Name:  "/" + name,
		Image: request.Image,
		State: &container.State{
			Status:  container.StateCreated,
			Running: false,
		},
		Config: &container.Config{
			Image:        request.Image,
			Env:          append([]string(nil), request.Env...),
			Labels:       cloneStringMap(request.Labels),
			ExposedPorts: exposedPorts,
			Tty:          false,
		},
		HostConfig: request.HostConfig,
	}
	d.storeLocked(inspect)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"Id":       id,
		"Warnings": []string{},
	})
}

func cloneStringMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = value
	}
	return out
}

func (d *fakeDockerDaemon) handleInspect(w http.ResponseWriter, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.inspectStatus != 0 {
		writeJSONError(w, d.inspectStatus, "forced inspect failure")
		return
	}
	inspect := d.findLocked(ref)
	if inspect == nil {
		writeJSONError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cloneInspect(inspect))
}

func (d *fakeDockerDaemon) handleStart(w http.ResponseWriter, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.startStatus != 0 {
		writeJSONError(w, d.startStatus, "forced start failure")
		return
	}
	inspect := d.findLocked(ref)
	if inspect == nil {
		writeJSONError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	if inspect.State == nil {
		inspect.State = &container.State{}
	}
	inspect.State.Status = container.StateRunning
	inspect.State.Running = true
	w.WriteHeader(http.StatusNoContent)
}

func (d *fakeDockerDaemon) handleStop(w http.ResponseWriter, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopStatus != 0 {
		writeJSONError(w, d.stopStatus, "forced stop failure")
		return
	}
	inspect := d.findLocked(ref)
	if inspect == nil {
		writeJSONError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	if inspect.State == nil {
		inspect.State = &container.State{}
	}
	if !inspect.State.Running {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	inspect.State.Running = false
	inspect.State.Status = container.StateExited
	w.WriteHeader(http.StatusNoContent)
}

func (d *fakeDockerDaemon) handleRemove(w http.ResponseWriter, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.removeStatus != 0 {
		writeJSONError(w, d.removeStatus, "forced remove failure")
		return
	}
	inspect := d.findLocked(ref)
	if inspect == nil {
		writeJSONError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	if inspect.State != nil && inspect.State.Running {
		writeJSONError(w, http.StatusConflict, "You cannot remove a running container")
		return
	}
	for key, value := range d.containers {
		if value == inspect {
			delete(d.containers, key)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *fakeDockerDaemon) handleLogs(w http.ResponseWriter, r *http.Request, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.logsStatus != 0 {
		writeJSONError(w, d.logsStatus, "forced logs failure")
		return
	}
	if d.findLocked(ref) == nil {
		writeJSONError(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(d.logsPayload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
}

func newRealSDKAdapter(t *testing.T, server *httptest.Server) *Adapter {
	t.Helper()
	adapter, err := New(context.Background(), Config{
		Host:           server.URL,
		RequestTimeout: 2 * time.Second,
		PullTimeout:    2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() against fake daemon error = %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	return adapter
}

func assertVersionedRequests(t *testing.T, daemon *fakeDockerDaemon, apiVersion string) {
	t.Helper()
	prefix := "/v" + apiVersion + "/"
	for _, req := range daemon.Requests() {
		if req.path == "/_ping" {
			continue
		}
		if !strings.HasPrefix(req.path, prefix) {
			t.Errorf("request %s %s was not negotiated to %s", req.method, req.path, prefix)
		}
	}
}

func TestRealSDKInitAndVersionNegotiationAgainstFakeHTTPDaemon(t *testing.T) {
	daemon, server := newFakeDockerDaemon(t, "1.47")
	adapter := newRealSDKAdapter(t, server)

	if daemon.CountRequests(http.MethodHead, "/_ping")+daemon.CountRequests(http.MethodGet, "/_ping") == 0 {
		t.Fatal("adapter initialization did not ping fake daemon")
	}

	_, err := adapter.InspectContainer(context.Background(), "missing-container")
	if !errors.Is(err, ErrContainerNotFound) {
		t.Fatalf("InspectContainer() error = %v, want ErrContainerNotFound", err)
	}
	if daemon.CountRequests(http.MethodGet, "/v1.47/containers/missing-container/json") != 1 {
		t.Fatalf("inspect not negotiated to v1.47: %+v", daemon.Requests())
	}
	assertVersionedRequests(t, daemon, "1.47")
}

func TestRealSDKDaemonUnavailable(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()

	_, err := New(context.Background(), Config{
		Host:           url,
		RequestTimeout: 500 * time.Millisecond,
		PullTimeout:    time.Second,
	})
	if !errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("New() error = %v, want ErrDaemonUnavailable", err)
	}

	missingSocket := "unix:///tmp/dockshift-docker-missing-" + fmt.Sprint(time.Now().UnixNano()) + ".sock"
	_, err = New(context.Background(), Config{
		Host:           missingSocket,
		RequestTimeout: 500 * time.Millisecond,
		PullTimeout:    time.Second,
	})
	if !errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("New(unix missing) error = %v, want ErrDaemonUnavailable", err)
	}
}

func TestRealSDKPullImageAgainstFakeHTTPDaemon(t *testing.T) {
	daemon, server := newFakeDockerDaemon(t, "1.47")
	adapter := newRealSDKAdapter(t, server)

	auth := &RegistryAuth{
		Username:      "robot",
		Password:      "super-secret-password",
		ServerAddress: "registry.example.com",
	}
	err := adapter.PullImage(context.Background(), PullImageRequest{
		Image: "registry.example.com/team/app:1.2.3",
		Auth:  auth,
	})
	if err != nil {
		t.Fatalf("PullImage() error = %v", err)
	}

	req, ok := daemon.FindRequest(http.MethodPost, "/v1.47/images/create")
	if !ok {
		t.Fatalf("pull request not found: %+v", daemon.Requests())
	}
	if !strings.Contains(req.rawQuery, "fromImage=registry.example.com%2Fteam%2Fapp") ||
		!strings.Contains(req.rawQuery, "tag=1.2.3") {
		t.Errorf("pull query = %q", req.rawQuery)
	}
	decoded, err := authconfig.Decode(req.auth)
	if err != nil {
		t.Fatalf("decode X-Registry-Auth: %v", err)
	}
	if decoded.Username != auth.Username || decoded.Password != auth.Password || decoded.ServerAddress != auth.ServerAddress {
		t.Fatalf("decoded auth = %+v", decoded)
	}
	assertVersionedRequests(t, daemon, "1.47")
}

func TestRealSDKPullImageErrorsAgainstFakeHTTPDaemon(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		body     string
		category error
	}{
		{
			name:     "http unauthorized",
			status:   http.StatusUnauthorized,
			body:     `{"message":"unauthorized: authentication required"}`,
			category: ErrRegistryAuthenticationFailed,
		},
		{
			name:     "http not found",
			status:   http.StatusNotFound,
			body:     `{"message":"No such image: missing:1"}`,
			category: ErrImageNotFound,
		},
		{
			name:     "http server error",
			status:   http.StatusInternalServerError,
			body:     `{"message":"daemon pull failed"}`,
			category: ErrImagePullFailed,
		},
		{
			name:     "json stream unauthorized",
			status:   http.StatusOK,
			body:     "{\"errorDetail\":{\"code\":401,\"message\":\"unauthorized: authentication required\"},\"error\":\"unauthorized: authentication required\"}\n",
			category: ErrRegistryAuthenticationFailed,
		},
		{
			name:     "json stream manifest unknown",
			status:   http.StatusOK,
			body:     "{\"errorDetail\":{\"code\":404,\"message\":\"manifest unknown\"},\"error\":\"manifest unknown\"}\n",
			category: ErrImageNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemon, server := newFakeDockerDaemon(t, "1.47")
			adapter := newRealSDKAdapter(t, server)
			daemon.SetPull(tt.status, tt.body)

			err := adapter.PullImage(context.Background(), PullImageRequest{
				Image: "nginx:1.25",
				Auth:  &RegistryAuth{Username: "robot", Password: "do-not-leak-password"},
			})
			if !errors.Is(err, tt.category) {
				t.Fatalf("PullImage() error = %v, want %v", err, tt.category)
			}
			if strings.Contains(err.Error(), "do-not-leak-password") {
				t.Fatalf("error leaked registry password: %v", err)
			}
		})
	}
}

func TestRealSDKLifecycleAgainstFakeHTTPDaemon(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}
	daemon, server := newFakeDockerDaemon(t, "1.47")
	adapter := newRealSDKAdapter(t, server)

	_, err := adapter.InspectContainer(context.Background(), "missing")
	if !errors.Is(err, ErrContainerNotFound) {
		t.Fatalf("InspectContainer(missing) error = %v", err)
	}

	createRequest := CreateContainerRequest{
		Identity: identity,
		Image:    "nginx:1.25",
		Env:      []string{"APP_ENV=production", "SECRET_TOKEN=do-not-log"},
		Ports:    []PortBinding{{ContainerPort: "80/tcp", HostPort: "8080"}},
		Mounts:   []VolumeMount{{Type: "volume", Source: "cache", Target: "/cache"}},
		Labels:   map[string]string{"app": "web"},
		RestartPolicy: RestartPolicy{
			Name:              "on-failure",
			MaximumRetryCount: 2,
		},
	}
	created, err := adapter.CreateContainer(context.Background(), createRequest)
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	if created.ID != "cid-1" || created.Reused {
		t.Fatalf("created = %+v", created)
	}
	createReq, ok := daemon.FindRequest(http.MethodPost, "/v1.47/containers/create")
	if !ok {
		t.Fatal("create request not recorded")
	}
	if !strings.Contains(createReq.rawQuery, "name="+deterministicContainerName(identity)) {
		t.Errorf("create query = %q", createReq.rawQuery)
	}
	var createBody struct {
		Image      string
		Env        []string
		Labels     map[string]string
		HostConfig struct {
			RestartPolicy container.RestartPolicy
		}
	}
	if err := json.Unmarshal(createReq.body, &createBody); err != nil {
		t.Fatalf("decode create body: %v", err)
	}
	if createBody.Image != "nginx:1.25" {
		t.Errorf("created image = %q", createBody.Image)
	}
	if createBody.Labels[LabelManaged] != "true" ||
		createBody.Labels[LabelManagedBy] != ManagedByValue ||
		createBody.Labels[LabelProjectID] != identity.ProjectID ||
		createBody.Labels[LabelDeploymentID] != identity.DeploymentID ||
		createBody.Labels["app"] != "web" {
		t.Errorf("created labels = %+v", createBody.Labels)
	}
	if createBody.HostConfig.RestartPolicy.Name != container.RestartPolicyOnFailure ||
		createBody.HostConfig.RestartPolicy.MaximumRetryCount != 2 {
		t.Errorf("created restart policy = %+v", createBody.HostConfig.RestartPolicy)
	}

	reused, err := adapter.CreateContainer(context.Background(), createRequest)
	if err != nil {
		t.Fatalf("CreateContainer(reuse) error = %v", err)
	}
	if !reused.Reused || reused.ID != "cid-1" {
		t.Fatalf("reused = %+v", reused)
	}
	if daemon.CountRequests(http.MethodPost, "/v1.47/containers/create") != 1 {
		t.Error("ContainerCreate called twice for reused identity")
	}

	incompatibleRequest := createRequest
	incompatibleRequest.Env = []string{"APP_ENV=staging", "SECRET_TOKEN=do-not-log"}
	if _, err := adapter.CreateContainer(context.Background(), incompatibleRequest); !errors.Is(err, ErrContainerConfigMismatch) {
		t.Fatalf("CreateContainer(incompatible) error = %v, want ErrContainerConfigMismatch", err)
	}
	if daemon.CountRequests(http.MethodPost, "/v1.47/containers/create") != 1 {
		t.Error("ContainerCreate called for incompatible existing identity")
	}

	info, err := adapter.InspectContainer(context.Background(), "cid-1")
	if err != nil {
		t.Fatalf("InspectContainer() error = %v", err)
	}
	if !info.Owned || info.ID != "cid-1" || info.Identity != identity {
		t.Fatalf("inspect info = %+v", info)
	}

	if err := adapter.StartContainer(context.Background(), "cid-1"); err != nil {
		t.Fatalf("StartContainer() error = %v", err)
	}
	if daemon.CountRequests(http.MethodPost, "/v1.47/containers/cid-1/start") != 1 {
		t.Fatal("start request not received")
	}

	logs, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{
		ContainerID: "cid-1",
		Tail:        "5",
		Timestamps:  true,
	})
	if err != nil {
		t.Fatalf("ContainerLogs() error = %v", err)
	}
	if logs.Stdout != "2027-01-01T00:00:00Z out line\n" ||
		logs.Stderr != "2027-01-01T00:00:01Z err line\n" {
		t.Fatalf("logs = %+v", logs)
	}
	logsReq, ok := daemon.FindRequest(http.MethodGet, "/v1.47/containers/cid-1/logs")
	if !ok {
		t.Fatal("logs request not recorded")
	}
	for _, want := range []string{"stdout=1", "stderr=1", "tail=5", "timestamps=1"} {
		if !strings.Contains(logsReq.rawQuery, want) {
			t.Errorf("logs query %q missing %q", logsReq.rawQuery, want)
		}
	}

	timeout := 7
	if err := adapter.StopContainer(context.Background(), "cid-1", &timeout); err != nil {
		t.Fatalf("StopContainer() error = %v", err)
	}
	stopReq, ok := daemon.FindRequest(http.MethodPost, "/v1.47/containers/cid-1/stop")
	if !ok {
		t.Fatal("stop request not recorded")
	}
	if !strings.Contains(stopReq.rawQuery, "t=7") {
		t.Errorf("stop query = %q", stopReq.rawQuery)
	}
	// Stopping an already stopped container (daemon returns 304) must succeed.
	if err := adapter.StopContainer(context.Background(), "cid-1", nil); err != nil {
		t.Fatalf("second StopContainer() error = %v", err)
	}
	if daemon.CountRequests(http.MethodPost, "/v1.47/containers/cid-1/stop") != 2 {
		t.Errorf("stop calls = %d, want 2", daemon.CountRequests(http.MethodPost, "/v1.47/containers/cid-1/stop"))
	}

	if err := adapter.RemoveContainer(context.Background(), "cid-1"); err != nil {
		t.Fatalf("RemoveContainer() error = %v", err)
	}
	if daemon.HasContainer("cid-1") {
		t.Fatal("container still present after remove")
	}
	if err := adapter.RemoveContainer(context.Background(), "cid-1"); err != nil {
		t.Fatalf("RemoveContainer(missing) error = %v, want nil", err)
	}

	assertVersionedRequests(t, daemon, "1.47")
}

func TestRealSDKNonOwnedProtectionAgainstFakeHTTPDaemon(t *testing.T) {
	daemon, server := newFakeDockerDaemon(t, "1.47")
	daemon.AddContainer(&container.InspectResponse{
		ID:     "foreign-1",
		Name:   "/foreign-container",
		Image:  "nginx:1.25",
		State:  &container.State{Status: container.StateRunning, Running: true},
		Config: &container.Config{Image: "nginx:1.25", Labels: map[string]string{"app": "foreign"}},
	})
	adapter := newRealSDKAdapter(t, server)

	if _, err := adapter.InspectContainer(context.Background(), "foreign-container"); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("InspectContainer(foreign) error = %v, want ErrContainerNotOwned", err)
	}
	if err := adapter.StartContainer(context.Background(), "foreign-container"); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("StartContainer(foreign) error = %v, want ErrContainerNotOwned", err)
	}
	if err := adapter.StopContainer(context.Background(), "foreign-container", nil); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("StopContainer(foreign) error = %v, want ErrContainerNotOwned", err)
	}
	if err := adapter.RemoveContainer(context.Background(), "foreign-container"); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("RemoveContainer(foreign) error = %v, want ErrContainerNotOwned", err)
	}
	if _, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: "foreign-container"}); !errors.Is(err, ErrContainerNotOwned) {
		t.Fatalf("ContainerLogs(foreign) error = %v, want ErrContainerNotOwned", err)
	}

	if daemon.CountRequests(http.MethodPost, "/start") != 0 ||
		daemon.CountRequests(http.MethodPost, "/stop") != 0 ||
		daemon.CountRequests(http.MethodDelete, "/containers/foreign-container") != 0 ||
		daemon.CountRequests(http.MethodGet, "/logs") != 0 {
		t.Fatalf("adapter issued destructive/log request for non-owned container: %+v", daemon.Requests())
	}
	if !daemon.HasContainer("foreign-container") {
		t.Fatal("non-owned container disappeared")
	}
}

func TestRealSDKErrorMappingAgainstFakeHTTPDaemon(t *testing.T) {
	identity := ContainerIdentity{ProjectID: "proj-1", DeploymentID: "dep-1"}

	t.Run("inspect server error", func(t *testing.T) {
		daemon, server := newFakeDockerDaemon(t, "1.47")
		adapter := newRealSDKAdapter(t, server)
		daemon.SetInspectStatus(http.StatusInternalServerError)

		_, err := adapter.InspectContainer(context.Background(), "cid")
		if !errors.Is(err, ErrContainerInspectFailed) {
			t.Fatalf("error = %v, want ErrContainerInspectFailed", err)
		}
	})

	t.Run("create conflict race", func(t *testing.T) {
		daemon, server := newFakeDockerDaemon(t, "1.47")
		name := deterministicContainerName(identity)
		daemon.AddContainer(&container.InspectResponse{
			ID:     "taken",
			Name:   "/" + name,
			Config: &container.Config{Labels: map[string]string{"app": "other"}},
		})
		// Hide the existing container from inspect so create hits the daemon conflict.
		daemon.SetInspectStatus(http.StatusNotFound)
		adapter := newRealSDKAdapter(t, server)

		_, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
			Identity: identity,
			Image:    "nginx:1.25",
		})
		if !errors.Is(err, ErrContainerAlreadyExists) {
			t.Fatalf("error = %v, want ErrContainerAlreadyExists", err)
		}
	})

	t.Run("start stop remove logs errors", func(t *testing.T) {
		daemon, server := newFakeDockerDaemon(t, "1.47")
		adapter := newRealSDKAdapter(t, server)
		created, err := adapter.CreateContainer(context.Background(), CreateContainerRequest{
			Identity: identity,
			Image:    "nginx:1.25",
		})
		if err != nil {
			t.Fatalf("CreateContainer() error = %v", err)
		}

		daemon.SetStartStatus(http.StatusInternalServerError)
		if err := adapter.StartContainer(context.Background(), created.ID); !errors.Is(err, ErrContainerStartFailed) {
			t.Fatalf("start error = %v, want ErrContainerStartFailed", err)
		}
		daemon.SetStartStatus(0)

		daemon.SetStopStatus(http.StatusInternalServerError)
		if err := adapter.StopContainer(context.Background(), created.ID, nil); !errors.Is(err, ErrContainerStopFailed) {
			t.Fatalf("stop error = %v, want ErrContainerStopFailed", err)
		}
		daemon.SetStopStatus(0)

		daemon.SetLogsStatus(http.StatusInternalServerError)
		if _, err := adapter.ContainerLogs(context.Background(), ContainerLogsRequest{ContainerID: created.ID}); !errors.Is(err, ErrContainerLogsFailed) {
			t.Fatalf("logs error = %v, want ErrContainerLogsFailed", err)
		}
		daemon.SetLogsStatus(0)

		daemon.SetRemoveStatus(http.StatusInternalServerError)
		if err := adapter.RemoveContainer(context.Background(), created.ID); !errors.Is(err, ErrContainerRemoveFailed) {
			t.Fatalf("remove error = %v, want ErrContainerRemoveFailed", err)
		}
		daemon.SetRemoveStatus(0)
	})
}

func TestRealSDKPullContextCancellation(t *testing.T) {
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.47")
			w.WriteHeader(http.StatusOK)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/images/create") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-release
			return
		}
		writeJSONError(w, http.StatusNotFound, "not found")
	}))
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		server.Close()
	})

	adapter := newRealSDKAdapter(t, server)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- adapter.PullImage(ctx, PullImageRequest{Image: "nginx:1.25"})
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, ErrOperationCanceled) {
			t.Fatalf("PullImage() error = %v, want ErrOperationCanceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("PullImage did not stop after cancellation")
	}
	once.Do(func() { close(release) })
}
