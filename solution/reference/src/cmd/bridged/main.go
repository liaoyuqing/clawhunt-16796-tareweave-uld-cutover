package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"

	"tareweave/internal/api"
)

func waitPing(ctx context.Context, db *sql.DB, label string) error {
	deadline := time.Now().Add(90 * time.Second)
	for {
		ctx2, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := db.PingContext(ctx2)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		log.Printf("%s not ready: %v", label, err)
		time.Sleep(1 * time.Second)
	}
}

func main() {
	pgDSN := os.Getenv("PG_DSN")
	if pgDSN == "" {
		log.Fatal("PG_DSN is required")
	}
	listen := os.Getenv("LISTEN")
	if listen == "" {
		listen = ":8083"
	}
	pg, err := sql.Open("pgx", pgDSN)
	if err != nil {
		log.Fatal(err)
	}
	defer pg.Close()
	pg.SetMaxOpenConns(16)
	pg.SetMaxIdleConns(8)
	if err := waitPing(context.Background(), pg, "postgres"); err != nil {
		log.Fatalf("postgres not ready: %v", err)
	}
	var legacy *sql.DB
	if dsn := os.Getenv("LEGACY_DSN"); dsn != "" {
		legacy, err = sql.Open("mysql", dsn)
		if err != nil {
			log.Fatal(err)
		}
		defer legacy.Close()
		legacy.SetMaxOpenConns(8)
		if err := waitPing(context.Background(), legacy, "mysql"); err != nil {
			log.Fatalf("mysql not ready: %v", err)
		}
	}
	mux := http.NewServeMux()
	api.RegisterBridge(mux, pg, legacy)
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	log.Printf("bridged listening on %s", listen)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
