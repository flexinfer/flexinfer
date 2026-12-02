package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/flexinfer/flexinfer/internal/proxy"
	"github.com/flexinfer/flexinfer/pkg/memlimit"
	"github.com/flexinfer/flexinfer/pkg/observability"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

// informerSyncTimeout bounds startup when the informers cannot sync (a Role
// missing watch); the proxy then falls back to direct API reads.
const informerSyncTimeout = 30 * time.Second

func main() {
	var port int
	var logLevel string
	flag.IntVar(&port, "port", 8080, "Port to listen on")
	flag.StringVar(&logLevel, "log-level", "info", "Log level (debug, info, warn, error)")
	flag.Parse()

	// Initialize structured logging
	var level slog.Level
	switch strings.ToLower(logLevel) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
	ctrl.SetLogger(zap.New(zap.UseDevMode(level == slog.LevelDebug)))

	// The proxy holds whole request bodies in memory: keep the collector
	// inside the container's limit (pkg/memlimit).
	if limit, ok := memlimit.Apply(); ok {
		slog.Info("soft memory limit set from the container's limit", "bytes", limit)
	}

	shutdownTracing, err := observability.InitTracing(context.Background(), "flexinfer-proxy")
	if err != nil {
		slog.Error("unable to initialize tracing", "error", err)
		os.Exit(1)
	}
	defer func() {
		if err := shutdownTracing(context.Background()); err != nil {
			slog.Error("failed to shutdown tracing", "error", err)
		}
	}()

	namespace := os.Getenv("POD_NAMESPACE")
	if namespace == "" {
		namespace = "default"
		slog.Warn("POD_NAMESPACE not set, using 'default' namespace (set POD_NAMESPACE env var in production)")
	}

	cfg, err := config.GetConfig()
	if err != nil {
		slog.Error("unable to get kubeconfig", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	k8sClient, err := client.New(cfg, client.Options{Scheme: proxy.Scheme})
	if err != nil {
		slog.Error("unable to create k8s client", "error", err)
		os.Exit(1)
	}
	// Serve the per-request Model/Service/LoRAAdapter reads from an informer
	// cache. Without it every request pays several API round trips. The
	// server starts after the sync, so /readyz is not served until then. The
	// cache lives for the process, not ctx: requests still draining after
	// SIGTERM keep reading from it.
	if cached, err := proxy.NewCachedReadClient(context.Background(), cfg, k8sClient, namespace, informerSyncTimeout); err != nil {
		slog.Error("informer cache unavailable, reading from the API server", "error", err)
	} else {
		k8sClient = cached
	}

	proxyCfg := proxy.ConfigFromEnv(k8sClient, namespace)

	// Name callers from their source pod when they send no
	// X-FlexInfer-Caller (E1, internal/proxy/caller_workload.go). Needs list
	// and watch on pods in every namespace; without them, or with
	// FLEXINFER_PROXY_CALLER_WORKLOAD=false, callers are named as before.
	if callerWorkloadEnabled() {
		cs, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			slog.Error("caller workload index unavailable", "error", err)
		} else if idx, err := proxy.NewPodCallerIndex(context.Background(), cs, k8sClient, informerSyncTimeout); err != nil {
			slog.Warn("caller workload index unavailable; callers are named by header and User-Agent only", "error", err)
		} else {
			proxyCfg.CallerIndex = idx
		}
	}
	if err := proxyCfg.Validate(); err != nil {
		slog.Error("invalid proxy configuration", "error", err)
		os.Exit(1)
	}

	p := proxy.New(proxyCfg)
	if err := p.Run(ctx, port); err != nil {
		slog.Error("server failed", "error", err)
		os.Exit(1)
	}
}

// callerWorkloadEnabled reads FLEXINFER_PROXY_CALLER_WORKLOAD (default on).
func callerWorkloadEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FLEXINFER_PROXY_CALLER_WORKLOAD"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}
