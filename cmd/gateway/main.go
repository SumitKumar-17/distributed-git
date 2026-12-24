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

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/gateway"
)

func main() {
	listen := flag.String("listen", ":8000", "listen address")
	coord := flag.String("coordinator", os.Getenv("DGIT_COORDINATOR"), "coordinator base URL")
	lim := gateway.DefaultLimits()
	flag.Int64Var(&lim.MaxBodyBytes, "max-body", lim.MaxBodyBytes, "maximum request body in bytes (413 above; 0 = unlimited)")
	flag.Int64Var(&lim.SpoolMemBytes, "spool-mem", lim.SpoolMemBytes, "request body bytes kept in memory before spooling to disk")
	flag.StringVar(&lim.SpoolDir, "spool-dir", "", "directory for spooled large bodies (default: system temp dir)")
	flag.IntVar(&lim.MaxInflight, "max-inflight", lim.MaxInflight, "maximum concurrent requests (503 above; 0 = unlimited)")
	flag.DurationVar(&lim.BodyTimeout, "body-timeout", lim.BodyTimeout, "time a client may take to send a request body")
	flag.DurationVar(&lim.UpstreamTimeout, "upstream-timeout", lim.UpstreamTimeout, "time to wait for a node's response headers per attempt")
	flag.DurationVar(&lim.RequestTimeout, "request-timeout", lim.RequestTimeout, "total time for the upstream phase of a request")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if *coord == "" {
		log.Error("coordinator URL required (flag or DGIT_COORDINATOR)")
		os.Exit(1)
	}
	pol, err := auth.OSEnv()
	if err != nil {
		log.Error("auth configuration", "err", err)
		os.Exit(1)
	}
	pol.Describe(log, "gateway")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	src := &gateway.CoordinatorSource{URL: *coord}
	go src.Run(ctx, time.Second)
	gw := gateway.New(src, log)
	gw.Limits = lim
	gw.Auth = pol
	srv := &http.Server{Addr: *listen, Handler: gw, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
	log.Info("gateway listening", "addr", *listen)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
