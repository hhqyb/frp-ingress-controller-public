package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"frp-ingress-controller/internal/controller"
	"frp-ingress-controller/internal/gateway"
	"frp-ingress-controller/internal/routing"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	netclient "k8s.io/client-go/kubernetes/typed/networking/v1"
	"k8s.io/client-go/rest"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Error("controller stopped", "error", err)
		os.Exit(1)
	}
}

type settings struct {
	className, domainSuffix string
	namespaces              []string
}

func parseSettings(class, suffix, namespaceList, watchAll string) (settings, error) {
	if class == "" {
		class = "frp"
	}
	if len(validation.IsDNS1123Subdomain(class)) != 0 {
		return settings{}, fmt.Errorf("INGRESS_CLASS must be a DNS subdomain")
	}
	if !routing.ValidDomainSuffix(suffix) {
		return settings{}, fmt.Errorf("DOMAIN_SUFFIX must be a lowercase DNS suffix such as k8s.example.com (no wildcard)")
	}
	switch watchAll {
	case "true":
		if namespaceList != "" {
			return settings{}, fmt.Errorf("WATCH_NAMESPACES must be empty when WATCH_ALL_NAMESPACES=true")
		}
		return settings{className: class, domainSuffix: suffix, namespaces: []string{metav1.NamespaceAll}}, nil
	case "", "false":
	default:
		return settings{}, fmt.Errorf("WATCH_ALL_NAMESPACES must be true or false")
	}
	var namespaces []string
	for ns := range strings.SplitSeq(namespaceList, ",") {
		ns = strings.TrimSpace(ns)
		if len(validation.IsDNS1123Label(ns)) != 0 {
			return settings{}, fmt.Errorf("WATCH_NAMESPACES must be a nonempty comma-separated list of namespace names")
		}
		namespaces = append(namespaces, ns)
	}
	slices.Sort(namespaces)
	return settings{className: class, domainSuffix: suffix, namespaces: slices.Compact(namespaces)}, nil
}

func run(parent context.Context, logger *slog.Logger) error {
	if os.Getenv("FRP_MANAGER") == "true" {
		return gateway.Run(parent, logger)
	}
	cfg, err := parseSettings(os.Getenv("INGRESS_CLASS"), os.Getenv("DOMAIN_SUFFIX"), os.Getenv("WATCH_NAMESPACES"), os.Getenv("WATCH_ALL_NAMESPACES"))
	if err != nil {
		return err
	}
	restConfig, err := rest.InClusterConfig()
	if err != nil {
		return fmt.Errorf("load in-cluster Kubernetes client configuration: %w", err)
	}
	restConfig.UserAgent = routing.ControllerName
	core, err := coreclient.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	networking, err := netclient.NewForConfig(restConfig)
	if err != nil {
		return err
	}
	proxy := routing.NewProxy(logger)
	c, err := controller.New(core, networking, cfg.namespaces, cfg.className, cfg.domainSuffix, proxy, logger)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	health := http.NewServeMux()
	health.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	health.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !c.Ready() || !gateway.Registered(os.Getenv("FRP_PROXY"), os.Getenv("HTTP_MODE")) {
			http.Error(w, "Kubernetes routes or FRP registration not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	dataServer := &http.Server{
		Addr: "127.0.0.1:8080", Handler: proxy, ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 64 << 10,
	}
	healthServer := &http.Server{
		Addr: ":8081", Handler: health, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 10 * time.Second,
	}
	dataListener, err := net.Listen("tcp", dataServer.Addr)
	if err != nil {
		return fmt.Errorf("listen for FRP: %w", err)
	}
	defer dataListener.Close()
	healthListener, err := net.Listen("tcp", healthServer.Addr)
	if err != nil {
		return fmt.Errorf("listen for health probes: %w", err)
	}
	defer healthListener.Close()

	// Without Chart configuration retain the standalone binary's HTTPS-only behavior.
	mode := os.Getenv("HTTP_MODE")
	var plain *http.Server
	switch mode {
	case "redirect", "proxy":
		plain = &http.Server{Addr: "127.0.0.1:8082", Handler: proxy.PlainHTTP(mode == "redirect"),
			ReadHeaderTimeout: dataServer.ReadHeaderTimeout, IdleTimeout: dataServer.IdleTimeout, MaxHeaderBytes: dataServer.MaxHeaderBytes}
	case "", "disabled":
		mode = "disabled"
	default:
		return fmt.Errorf("invalid HTTP_MODE %q", mode)
	}
	logger.Info("starting controller", "http_mode", mode, "class", cfg.className, "domain_suffix", cfg.domainSuffix, "namespaces", cfg.namespaces)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	errs := make(chan error, 3)
	if plain != nil {
		go func() { errs <- plain.ListenAndServe() }()
	}
	go func() { errs <- dataServer.Serve(dataListener) }()
	go func() { errs <- healthServer.Serve(healthListener) }()

	select {
	case <-ctx.Done():
	case err = <-errs:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	cancel()
	shutdown, finish := context.WithTimeout(context.Background(), 10*time.Second)
	defer finish()
	_ = healthServer.Close()
	if plain != nil && plain.Shutdown(shutdown) != nil {
		_ = plain.Close()
	}
	if dataServer.Shutdown(shutdown) != nil {
		_ = dataServer.Close()
	}
	<-done
	return err
}
