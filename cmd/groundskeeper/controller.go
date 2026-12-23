package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/4n3w/groundskeeper/internal/controller"
)

func runController(args []string) error {
	fs := flag.NewFlagSet("controller", flag.ExitOnError)
	interval := fs.Duration("interval", 30*time.Second, "how often to look at the policies and move the run on")
	addr := fs.String("metrics-addr", ":9742", `where to serve /metrics and /healthz ("" for none)`)
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig to use outside the cluster (in it, the pod's service account)")
	namespace := fs.String("namespace", os.Getenv("POD_NAMESPACE"), "the controller's namespace, for its Lease (POD_NAMESPACE)")
	eventNS := fs.String("event-namespace", "default", "where to write the runs' Events")
	elect := fs.Bool("leader-elect", true, "hold a Lease, so only one controller acts at a time")
	once := fs.Bool("once", false, "one pass and exit, without a Lease")
	_ = fs.Parse(args)

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	rc, err := restConfig(*kubeconfig)
	if err != nil {
		return err
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return err
	}
	core, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return err
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	c := &controller.Controller{
		Dynamic: dyn, Core: core, Log: log, Metrics: controller.NewMetrics(reg),
		HTTP: &http.Client{Timeout: 10 * time.Second}, Interval: *interval, EventNamespace: *eventNS, Now: time.Now,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Info("starting", "version", version, "interval", interval.String())
	if *once {
		return c.Tick(ctx)
	}
	if *addr != "" {
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
		srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("metrics server", "error", err)
				stop()
			}
		}()
		defer srv.Close()
	}
	if !*elect {
		c.Run(ctx)
		return nil
	}
	if *namespace == "" {
		return errors.New("--namespace (or POD_NAMESPACE) is required for the Lease; --leader-elect=false skips it")
	}
	id, _ := os.Hostname()
	lock := &resourcelock.LeaseLock{
		LeaseMeta:  metav1.ObjectMeta{Name: "groundskeeper-controller", Namespace: *namespace},
		Client:     core.CoordinationV1(),
		LockConfig: resourcelock.ResourceLockConfig{Identity: id},
	}
	leaderelection.RunOrDie(ctx, leaderelection.LeaderElectionConfig{
		Lock: lock, ReleaseOnCancel: true,
		LeaseDuration: 30 * time.Second, RenewDeadline: 20 * time.Second, RetryPeriod: 5 * time.Second,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(ctx context.Context) { c.Run(ctx) },
			OnStoppedLeading: func() { log.Info("lost the Lease"); stop() },
		},
	})
	return nil
}
