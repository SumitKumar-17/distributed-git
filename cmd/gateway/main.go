// Command gateway is the stateless Git smart HTTP front door.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/gateway"
)

func main() {
	listen := flag.String("listen", ":8000", "listen address")
	coord := flag.String("coordinator", os.Getenv("DGIT_COORDINATOR"), "coordinator base URL")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *coord == "" {
		log.Error("coordinator URL required (flag or DGIT_COORDINATOR)")
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	src := &gateway.CoordinatorSource{URL: *coord}
	go src.Run(ctx, time.Second)
	srv := &http.Server{Addr: *listen, Handler: gateway.New(src, log)}
	go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
	log.Info("gateway listening", "addr", *listen)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
