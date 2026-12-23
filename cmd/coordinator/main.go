// Command coordinator runs the node registry and the dashboard read API.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/coordinator"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func main() {
	listen := flag.String("listen", ":7000", "listen address")
	ttl := flag.Duration("ttl", 3*time.Second, "heartbeat TTL before a node is unhealthy")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	st, err := storage.FromEnv(os.Getenv("DGIT_STORE"))
	if err != nil {
		log.Error("store", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := coordinator.New(scheduler.NewRegistry(*ttl), st)
	srv := &http.Server{Addr: *listen, Handler: c.Handler()}
	go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
	log.Info("coordinator listening", "addr", *listen)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
