package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dockshift/internal/repository"
	"dockshift/internal/router"
	"dockshift/internal/security"
	"dockshift/internal/service"
	"dockshift/internal/storage"
	"dockshift/migrations"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		os.Interrupt,
		syscall.SIGTERM,
	)
	defer stop()

	encryptor, err := loadEncryptionKey()
	if err != nil {
		return err
	}

	addr := getEnv("DOCKSHIFT_ADDR", ":8080")
	dbPath := getEnv("DOCKSHIFT_DB_PATH", "dockshift.db")

	db, err := storage.OpenSQLite(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()

	if err := storage.MigrateUp(ctx, db, migrations.Files); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}

	log.Println("database initialized")

	userRepo := repository.NewUserRepository(db)
	userService := service.NewUserService(userRepo)

	nodeRepo := repository.NewNodeRepository(db)
	nodeService := service.NewNodeService(nodeRepo)

	pairingRepo := repository.NewPairingRepository(db)
	pairingService := service.NewPairingService(pairingRepo)

	deploymentRepo := repository.NewDeploymentRepository(db)
	projectRepo := repository.NewProjectRepository(db)
	taskRepo := repository.NewAgentTaskRepository(db)
	eventRepo := repository.NewDeploymentEventRepository(db)
	logRepo := repository.NewDeploymentLogRepository(db)
	envRepo := repository.NewEnvVarRepository(db)
	taskService := service.NewAgentTaskService(
		taskRepo,
		deploymentRepo,
		projectRepo,
		service.WithAgentTaskEnvConfig(envRepo, encryptor),
	)
	stateService := service.NewDeploymentStateService(
		eventRepo,
		deploymentRepo,
		taskRepo,
		projectRepo,
	)
	logService := service.NewDeploymentLogService(
		logRepo,
		taskRepo,
		deploymentRepo,
		projectRepo,
	)

	recovered, err := taskService.RecoverExpiredLeases(ctx)
	if err != nil {
		return fmt.Errorf("recover expired agent task leases: %w", err)
	}
	if len(recovered.Requeued) > 0 || len(recovered.Failed) > 0 {
		log.Printf(
			"agent task recovery: requeued=%d failed=%d",
			len(recovered.Requeued),
			len(recovered.Failed),
		)
	}

	tokens := security.NewTokenManager(24 * time.Hour)

	adminEmail := os.Getenv("DOCKSHIFT_ADMIN_EMAIL")
	adminPassword := os.Getenv("DOCKSHIFT_ADMIN_PASSWORD")

	if adminEmail != "" || adminPassword != "" {
		if adminEmail == "" || adminPassword == "" {
			return errors.New(
				"both DOCKSHIFT_ADMIN_EMAIL and " +
					"DOCKSHIFT_ADMIN_PASSWORD are required",
			)
		}

		if err := userService.SeedAdmin(
			ctx,
			adminEmail,
			adminPassword,
		); err != nil {
			return fmt.Errorf("initialize admin: %w", err)
		}

		log.Println("admin seed completed")
	}

	server := &http.Server{
		Addr: addr,
		Handler: router.NewWithObservability(
			userService,
			tokens,
			pairingService,
			nodeService,
			taskService,
			stateService,
			logService,
		),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErr := make(chan error, 1)

	go func() {
		log.Printf("server listening on %s", addr)
		serverErr <- server.ListenAndServe()
	}()

	select {
	case err := <-serverErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("start server: %w", err)
		}

	case <-ctx.Done():
		log.Println("shutting down server")

		shutdownCtx, cancel := context.WithTimeout(
			context.Background(),
			10*time.Second,
		)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown server: %w", err)
		}

		log.Println("server stopped")
	}

	return nil
}

func getEnv(key, fallback string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}

	return value
}

func loadEncryptionKey() (*security.Encryptor, error) {
	key := os.Getenv("DOCKSHIFT_ENCRYPTION_KEY")

	if key == "" {
		return nil, errors.New(
			"DOCKSHIFT_ENCRYPTION_KEY is required",
		)
	}

	encryptor, err := security.NewEncryptor(key)
	if err != nil {
		return nil, fmt.Errorf(
			"invalid DOCKSHIFT_ENCRYPTION_KEY: %w",
			err,
		)
	}

	return encryptor, nil
}

func validateEncryptionKey() error {
	_, err := loadEncryptionKey()
	return err
}
