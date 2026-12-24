// Command storage-node runs one Halyard repository node.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"time"

	"github.com/SumitKumar-17/distributed-git/internal/auth"
	"github.com/SumitKumar-17/distributed-git/internal/node"
	"github.com/SumitKumar-17/distributed-git/internal/replication"
	"github.com/SumitKumar-17/distributed-git/internal/scheduler"
	"github.com/SumitKumar-17/distributed-git/internal/storage"
)

func main() {
	name := flag.String("name", "n1", "node name")
	listen := flag.String("listen", ":8080", "HTTP listen address")
	advertise := flag.String("advertise", "", "advertised base URL (default http://localhost<listen>)")
	gossipListen := flag.String("gossip", ":9090", "UDP gossip listen address")
	gossipAdv := flag.String("gossip-advertise", "", "advertised gossip host:port")
	data := flag.String("data", "/data", "local data directory")
	coord := flag.String("coordinator", os.Getenv("DGIT_COORDINATOR"), "coordinator base URL")
	antiEntropy := flag.Duration("anti-entropy", 2*time.Second, "periodic verification interval")
	compactEvery := flag.Duration("compact-every", 10*time.Second, "compaction check interval")
	compactMin := flag.Int("compact-min-merge", 4, "adjacent same-tier WAL pointers that trigger a merge")
	retention := flag.Duration("gc-retention", time.Hour, "keep unreferenced WAL objects at least this long")
	evictIdle := flag.Duration("evict-idle", 30*time.Minute, "evict local repos idle this long (0 disables); they rematerialize on demand")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	pol, err := auth.OSEnv()
	if err != nil {
		log.Error("auth configuration", "err", err)
		os.Exit(1)
	}
	pol.Describe(log, "storage-node")

	st, err := storage.FromEnv(os.Getenv("DGIT_STORE"))
	if err != nil {
		log.Error("store", "err", err)
		os.Exit(1)
	}
	n, err := node.New(node.Config{Name: *name, Store: st, DataDir: *data, Log: log})
	if err != nil {
		log.Error("node", "err", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	g, err := replication.NewGossiper(*name, *gossipListen, n.HandleHint)
	if err != nil {
		log.Error("gossip", "err", err)
		os.Exit(1)
	}
	go g.Run(ctx)
	n.AttachGossip(ctx, g)
	go n.RunAntiEntropy(ctx, *antiEntropy)
	if *evictIdle > 0 {
		go n.RunEviction(ctx, *evictIdle, *evictIdle/4)
	}

	adv := *advertise
	if adv == "" {
		adv = "http://localhost" + *listen
	}
	if *coord != "" {
		go register(ctx, log, n, g, *coord, scheduler.NodeInfo{Name: *name, HTTPAddr: adv, Gossip: *gossipAdv})
	}
	var healthy atomic.Value // []string of healthy node names, refreshed by register
	healthy.Store([]string{*name})
	go n.RunCompaction(ctx, node.CompactionConfig{Every: *compactEvery, MinMerge: *compactMin, Retention: *retention,
		IsPrimary: func(repo string) bool {
			r := scheduler.Rank(repo, healthy.Load().([]string))
			return len(r) > 0 && r[0] == *name
		}})
	if *coord != "" {
		go refreshHealthy(ctx, *coord, &healthy)
	}
	srv := &http.Server{Addr: *listen, Handler: n.HandlerWith(pol), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); srv.Shutdown(context.Background()) }()
	log.Info("storage node listening", "name", *name, "addr", *listen, "gossip", g.Addr())
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

// register heartbeats to the coordinator once a second and refreshes the
// gossip peer set from it. A killed node stops heartbeating, which is how the
// rest of the system learns it is gone.
func register(ctx context.Context, log *slog.Logger, n *node.Node, g *replication.Gossiper, coord string, info scheduler.NodeInfo) {
	cl := &http.Client{Timeout: 2 * time.Second}
	base := strings.TrimRight(coord, "/")
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if !n.Disabled() {
			b, _ := json.Marshal(info)
			if resp, err := doService(cl, "POST", base+"/api/heartbeat", bytes.NewReader(b)); err == nil {
				if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
					log.Warn("heartbeat rejected by coordinator: check DGIT_SERVICE_TOKEN", "status", resp.StatusCode)
				}
				resp.Body.Close()
			} else {
				log.Warn("heartbeat failed", "err", err)
			}
			if resp, err := doService(cl, "GET", base+"/api/peers", nil); err == nil {
				var peers map[string]string
				if json.NewDecoder(resp.Body).Decode(&peers) == nil {
					g.SetPeers(peers)
				}
				resp.Body.Close()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func refreshHealthy(ctx context.Context, coord string, out *atomic.Value) {
	cl := &http.Client{Timeout: 2 * time.Second}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if resp, err := doService(cl, "GET", strings.TrimRight(coord, "/")+"/api/nodes", nil); err == nil {
			var ns []scheduler.NodeInfo
			if json.NewDecoder(resp.Body).Decode(&ns) == nil {
				var names []string
				for _, n := range ns {
					if n.Healthy {
						names = append(names, n.Name)
					}
				}
				if len(names) > 0 {
					out.Store(names)
				}
			}
			resp.Body.Close()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// doService sends a request to another Halyard service with the service
// credential (DGIT_SERVICE_TOKEN), if configured.
func doService(cl *http.Client, method, url string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	auth.SetService(req)
	return cl.Do(req)
}
