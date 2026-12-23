// Command groundskeeper: unattended OS updates for small Kubernetes clusters. Two parts in one binary:
//
//	groundskeeper agent [flags]
//
// checks what the node has pending and reports it as the node's NodeUpdateStatus and on /metrics. With --once
// --print it checks once and prints the status as JSON, without Kubernetes: handy on a node, or to test.
//
//	groundskeeper controller [flags]
//
// runs the UpdatePolicies: opens their windows and takes the nodes through each run behind the gates. So far only
// dry runs, which change nothing on the nodes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/4n3w/groundskeeper/api/v1alpha1"
	"github.com/4n3w/groundskeeper/internal/agent"
	"github.com/4n3w/groundskeeper/internal/host"
)

var version = "dev"

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	cmd := ""
	if len(os.Args) >= 2 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "agent":
		err = runAgent(os.Args[2:])
	case "controller":
		err = runController(os.Args[2:])
	case "version", "--version":
		fmt.Println(version)
	default:
		fmt.Fprintln(os.Stderr, "usage: groundskeeper agent|controller [flags] (-h after either for its flags)")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "groundskeeper:", err)
		os.Exit(1)
	}
}

func runAgent(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	node := fs.String("node-name", os.Getenv("NODE_NAME"), "this node's name (NODE_NAME)")
	root := fs.String("host-root", "/host", `where the node's root filesystem is mounted ("/" to run on the node itself)`)
	interval := fs.Duration("interval", 15*time.Minute, "how often to check")
	timeout := fs.Duration("timeout", 5*time.Minute, "how long one check may take")
	addr := fs.String("metrics-addr", ":9741", `where to serve /metrics and /healthz ("" for none)`)
	perPackage := fs.Bool("package-metrics", true, "a groundskeeper_package_pending_info series per pending package")
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig to use outside the cluster (in it, the pod's service account)")
	noKube := fs.Bool("no-kube", false, "don't write the NodeUpdateStatus")
	once := fs.Bool("once", false, "check once and exit")
	printJSON := fs.Bool("print", false, "print each check's status as JSON on stdout")
	var flags list
	fs.Var(&flags, "reboot-required-file", "a file whose existence means a reboot is needed, in the host's root (repeatable; default /run/reboot-required)")
	_ = fs.Parse(args)
	if len(flags) == 0 {
		flags = list{"/run/reboot-required"}
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("node", *node)
	cfg := agent.Config{Host: host.Root(*root), RebootFlags: flags, Interval: *interval, Timeout: *timeout, Log: log}

	if *printJSON {
		cfg.Report = append(cfg.Report, func(_ context.Context, st v1alpha1.NodeUpdateStatusStatus) error {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(st)
		})
	}
	if !*noKube {
		if *node == "" {
			return errors.New("--node-name (or NODE_NAME) is required to write the NodeUpdateStatus; --no-kube skips that")
		}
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
		cfg.Report = append(cfg.Report, agent.StatusWriter{Node: *node, Dynamic: dyn, Core: core}.Report)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *addr != "" && !*once {
		reg := prometheus.NewRegistry()
		reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
		cfg.Report = append(cfg.Report, agent.NewMetrics(reg, *node, *perPackage).Report)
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

	log.Info("starting", "version", version, "hostRoot", *root, "interval", interval.String())
	if *once {
		cctx, cancel := context.WithTimeout(ctx, *timeout)
		defer cancel()
		st := agent.Check(cctx, cfg)
		for _, report := range cfg.Report {
			if err := report(ctx, st); err != nil {
				return err
			}
		}
		if st.Error != "" {
			return errors.New(st.Error)
		}
		return nil
	}
	agent.Run(ctx, cfg)
	return nil
}

func restConfig(kubeconfig string) (*rest.Config, error) {
	if kubeconfig != "" {
		return clientcmd.BuildConfigFromFlags("", kubeconfig)
	}
	return rest.InClusterConfig()
}
