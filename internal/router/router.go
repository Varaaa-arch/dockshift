package router

import (
	"net/http"
	"strings"
	"time"

	"dockshift/internal/handler"
	authmiddleware "dockshift/internal/middleware"
	"dockshift/internal/security"
	"dockshift/internal/service"
	"dockshift/internal/ui"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func New() http.Handler {
	return NewWithAuth(
		nil,
		security.NewTokenManager(24*time.Hour),
	)
}

func NewWithAuth(
	users *service.UserService,
	tokens *security.TokenManager,
) http.Handler {
	return NewWithServices(
		users,
		tokens,
		nil,
		nil,
	)
}

func NewWithServices(
	users *service.UserService,
	tokens *security.TokenManager,
	pairings *service.PairingService,
	nodes *service.NodeService,
	taskServices ...*service.AgentTaskService,
) http.Handler {
	var taskService *service.AgentTaskService
	if len(taskServices) > 0 {
		taskService = taskServices[0]
	}

	return newRouter(
		users,
		tokens,
		pairings,
		nodes,
		taskService,
		nil,
		nil,
	)
}

// NewWithDeploymentState wires all agent services, including lease-fenced
// deployment state reporting.
func NewWithDeploymentState(
	users *service.UserService,
	tokens *security.TokenManager,
	pairings *service.PairingService,
	nodes *service.NodeService,
	tasks *service.AgentTaskService,
	states *service.DeploymentStateService,
) http.Handler {
	return newRouter(
		users,
		tokens,
		pairings,
		nodes,
		tasks,
		states,
		nil,
	)
}

// NewWithObservability wires all services including Phase 3.7 deployment
// log ingestion and admin read APIs.
func NewWithObservability(
	users *service.UserService,
	tokens *security.TokenManager,
	pairings *service.PairingService,
	nodes *service.NodeService,
	tasks *service.AgentTaskService,
	states *service.DeploymentStateService,
	logs *service.DeploymentLogService,
) http.Handler {
	return newRouter(
		users,
		tokens,
		pairings,
		nodes,
		tasks,
		states,
		logs,
	)
}

func newRouter(
	users *service.UserService,
	tokens *security.TokenManager,
	pairings *service.PairingService,
	nodes *service.NodeService,
	taskService *service.AgentTaskService,
	stateService *service.DeploymentStateService,
	logService *service.DeploymentLogService,
) http.Handler {
	r := chi.NewRouter()

	authHandler := handler.NewAuthHandler(users, tokens)
	pairingHandler := handler.NewPairingHandler(pairings)
	heartbeatHandler := handler.NewHeartbeatHandler(nodes)
	agentTaskHandler := handler.NewAgentTaskHandler(taskService)
	deploymentStateHandler := handler.NewDeploymentStateHandler(
		stateService,
	)
	deploymentLogHandler := handler.NewDeploymentLogHandler(logService)

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(60 * time.Second))

	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/health", handler.Health)

		r.Post("/auth/login", authHandler.Login)

		r.Group(func(r chi.Router) {
			r.Use(authmiddleware.RequireBearer(tokens))

			r.Post(
				"/nodes/pairing",
				pairingHandler.Create,
			)

			r.Get("/projects", handler.NotImplemented)
			r.Get("/nodes", handler.NotImplemented)
			r.Get("/deployments", handler.NotImplemented)

			// Phase 3.7 admin read APIs.
			r.Get(
				"/deployments/{deployment_id}",
				deploymentLogHandler.GetDeployment,
			)
			r.Get(
				"/deployments/{deployment_id}/logs",
				deploymentLogHandler.GetDeploymentLogs,
			)
			r.Get(
				"/projects/{project_id}/deployments",
				deploymentLogHandler.GetProjectDeployments,
			)
		})

		r.Route("/agent", func(r chi.Router) {
			r.Post("/pair", pairingHandler.Pair)

			r.Group(func(r chi.Router) {
				r.Use(authmiddleware.RequireAgentToken(nodes))

				r.Post(
					"/heartbeat",
					heartbeatHandler.Handle,
				)
				r.Post(
					"/tasks/poll",
					agentTaskHandler.Poll,
				)
				r.Post(
					"/tasks/{task_id}/renew",
					agentTaskHandler.Renew,
				)
				r.Post(
					"/deployments/{deployment_id}/state",
					deploymentStateHandler.ReportState,
				)
				// Phase 3.7 agent log ingestion.
				r.Post(
					"/deployments/{deployment_id}/logs",
					deploymentLogHandler.IngestLogs,
				)
			})
		})
	})

	frontend := ui.Handler()

	r.NotFound(func(
		w http.ResponseWriter,
		req *http.Request,
	) {
		if req.URL.Path == "/api/v1" ||
			strings.HasPrefix(req.URL.Path, "/api/v1/") {
			http.NotFound(w, req)
			return
		}

		frontend.ServeHTTP(w, req)
	})

	return r
}
