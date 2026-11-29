package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/egose/pg-manager/internal/auth"
	"github.com/egose/pg-manager/internal/config"
	"github.com/egose/pg-manager/internal/jobs"
	"github.com/egose/pg-manager/internal/kube"
	"github.com/egose/pg-manager/internal/metrics"
	"github.com/egose/pg-manager/internal/server"
	"github.com/egose/pg-manager/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pg-manager:", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	flags := flag.NewFlagSet("pg-manager", flag.ContinueOnError)
	showVersion := flags.Bool("version", false, "print version and exit")
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Printf("pg-manager %s %s\n", version.Version, version.Revision)
		return nil
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if cfg.EphemeralSecret {
		logger.Warn("using an ephemeral session secret; browser sessions will be invalid after restart")
	}
	kubernetesClients, err := kube.LoadAll(kube.LoadOptions{Kubeconfig: cfg.Kubeconfig, Context: cfg.KubeContext, Contexts: cfg.KubeContexts, InCluster: cfg.InCluster, Timeout: cfg.KubeTimeout})
	if err != nil {
		return err
	}
	contextNames := make([]string, 0, len(kubernetesClients))
	for _, client := range kubernetesClients {
		contextNames = append(contextNames, client.Context)
	}
	logger.Info("configured Kubernetes contexts", "contexts", contextNames)

	jobManager := jobs.NewManager(cfg.ActionTimeout)
	if cfg.JobStorePath != "" {
		store, err := jobs.NewFileStore(cfg.JobStorePath)
		if err != nil {
			return err
		}
		jobManager, err = jobs.NewPersistentManager(cfg.ActionTimeout, store)
		if err != nil {
			return err
		}
		logger.Info("restored persistent job history", "path", cfg.JobStorePath)
	}
	defer func() {
		if err := jobManager.Close(); err != nil {
			logger.Error("close job manager", "error", err)
		}
	}()

	handler, err := server.New(server.Options{
		Auth:       auth.NewManager(cfg.AdminUsername, cfg.AdminPassword, cfg.SessionSecret, cfg.SecureCookies),
		Kubernetes: kube.NewService(kubernetesClients...), Jobs: jobManager,
		Metrics: metrics.NewClient(cfg.PrometheusURL), PrometheusQuery: cfg.PrometheusQuery,
		PrometheusClusterQuery: cfg.PrometheusClusterQuery, Logger: logger,
	})
	if err != nil {
		return err
	}
	httpServer := &http.Server{
		Addr: cfg.ListenAddress, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErrors := make(chan error, 1)
	go func() {
		logger.Info("starting HTTP server", "address", cfg.ListenAddress, "version", version.Version)
		serveErrors <- httpServer.ListenAndServe()
	}()

	select {
	case err := <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Info("shutting down HTTP server")
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownContext); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	if err := jobManager.Close(); err != nil {
		return fmt.Errorf("close job manager: %w", err)
	}
	return nil
}
