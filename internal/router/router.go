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

func NewWithAuth(
	users *service.UserService,
	tokens *security.TokenManager,
) http.Handler {
	r := chi.NewRouter()

	authHandler := handler.NewAuthHandler(users, tokens)
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(60 * time.Second))

	r.Route("/api/v1", func(r chi.Router) {

		r.Get("/health", handler.Health)

		// Public routes
		r.Post("/auth/login", authHandler.Login)

		// Protected control plane routes
		r.Group(func(r chi.Router) {
			r.Use(authmiddleware.RequireBearer(tokens))

			r.Get("/projects", handler.NotImplemented)
			r.Get("/nodes", handler.NotImplemented)
			r.Get("/deployments", handler.NotImplemented)
		})

		// Agent routes
		r.Route("/agent", func(r chi.Router) {
			r.Use(authmiddleware.RequireAgentToken)

			r.Post("/heartbeat", handler.NotImplemented)
		})
	})

	frontend := ui.Handler()

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/v1" ||
			strings.HasPrefix(req.URL.Path, "/api/v1/") {
			http.NotFound(w, req)
			return
		}

		frontend.ServeHTTP(w, req)
	})

	return r
}

func New() http.Handler {
	return NewWithAuth(
		nil,
		security.NewTokenManager(24*time.Hour),
	)
}
