// Command clinic-followup-api runs the clinic follow-up task API service.
// It listens on :8102 by default and connects to PostgreSQL using parameters
// supplied via environment variables (see README). On startup it optionally
// applies embedded database migrations.
package main

import (
	"context"
	"embed"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"clinic-followup-api/internal/config"
	"clinic-followup-api/internal/httpapi"
	"clinic-followup-api/internal/service"
	"clinic-followup-api/internal/store/pg"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	log.Printf("starting clinic-followup-api: %s", cfg)

	db, err := pg.Open(cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	if cfg.AutoMigrate {
		schema, err := loadSchema()
		if err != nil {
			log.Fatalf("load migrations: %v", err)
		}
		store := pg.New(db)
		if err := store.Migrate(ctx, schema); err != nil {
			log.Fatalf("migrate: %v", err)
		}
		log.Printf("database migrations applied")
	}

	store := pg.New(db)
	svc := service.New(store, time.Now)
	h := httpapi.New(svc)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           h.Router(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("HTTP server listening on %s", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("shutdown signal received, draining...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown failed: %v", err)
	}
	log.Printf("server stopped")
}

func loadSchema() (string, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var b strings.Builder
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		data, err := migrationFS.ReadFile("migrations/" + e.Name())
		if err != nil {
			return "", err
		}
		b.WriteString("-- ")
		b.WriteString(e.Name())
		b.WriteString("\n")
		b.Write(data)
		b.WriteString("\n")
	}
	return b.String(), nil
}
