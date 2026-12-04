// Copyright Public Pool contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	apiextclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/Gin-G/public-pool-src/engine/agent/preflight"
	engineconfig "github.com/Gin-G/public-pool-src/engine/config"
	"github.com/Gin-G/public-pool-src/product/checks"
	productconfig "github.com/Gin-G/public-pool-src/product/config"
)

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// runPreflight implements `public-pool-agent preflight` (install/docs/preflight.md "CLI mode").
// Exit codes: 0 no blocking failure, 1 a blocking check did not pass, 2 usage or setup error.
func runPreflight(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		values, only, skip stringList
		kubeconfig         = fs.String("kubeconfig", "", "kubeconfig file (out of cluster)")
		kubeContext        = fs.String("context", "", "kubeconfig context (out of cluster)")
		namespace          = fs.String("namespace", "", "system namespace (default: namespaces.system, else public-pool; in cluster: the pod's namespace)")
		output             = fs.String("output", "text", "text or json")
		timeout            = fs.Duration("timeout", 0, "per-check timeout (default: preflight.timeout)")
		keep               = fs.Bool("keep-test-resources", false, "do not delete the scratch namespace")
		testImage          = fs.String("test-image", "", "image for test pods (default: preflight.testImage)")
		site               = fs.String("site", "", "site name (overrides engine.site.name)")
		hubURL             = fs.String("hub-url", "", "hub URL (overrides engine.site.hubURL)")
		ingressMode        = fs.String("ingress-mode", "", "overrides platform.ingress.mode")
		list               = fs.Bool("list", false, "list check IDs and exit")
		sessionRole        = fs.String("session-cluster-role", "", "ClusterRole bound in session namespaces (default: runtime.sessionClusterRole from the chart's config); enables the least-privilege check")
	)
	fs.Var(&values, "values", "chart values file; repeat to overlay, like helm -f")
	fs.Var(&only, "check", "run only this check (and what it depends on); repeatable")
	fs.Var(&skip, "skip", "skip this check (added to preflight.skip); repeatable")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *output != "text" && *output != "json" {
		fmt.Fprintln(stderr, "--output must be text or json")
		return 2
	}

	ev, err := engineconfig.Load(values...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	pv, err := productconfig.Load(values...)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *site != "" {
		ev.Engine.Site.Name = *site
	}
	if *hubURL != "" {
		ev.Engine.Site.HubURL = *hubURL
	}
	if *ingressMode != "" {
		ev.Platform.Ingress.Mode = *ingressMode
	}

	reg := buildRegistry(ev, pv)
	if *list {
		for _, id := range reg.IDs() {
			fmt.Fprintln(stdout, id)
		}
		return 0
	}

	cfg, target, err := restConfig(*kubeconfig, *kubeContext)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// Checks make short bursts of small calls (e.g. ~30 access reviews); the
	// client-go default of 5 QPS makes that needlessly slow.
	cfg.QPS, cfg.Burst = 50, 100
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	apiext, err := apiextclient.NewForConfig(cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}

	ns := firstNonEmpty(*namespace, os.Getenv("POD_NAMESPACE"), ev.Namespaces.System, "public-pool")
	perCheck := *timeout
	if perCheck == 0 {
		if perCheck, err = time.ParseDuration(ev.Preflight.Timeout); err != nil {
			fmt.Fprintf(stderr, "preflight.timeout: %v\n", err)
			return 2
		}
	}
	env := &preflight.Env{
		Kube:               kube,
		APIExtensions:      apiext,
		Values:             ev,
		SystemNamespace:    ns,
		TestImage:          firstNonEmpty(*testImage, ev.Preflight.TestImage),
		KeepTestResources:  *keep,
		SessionClusterRole: firstNonEmpty(*sessionRole, ev.Runtime.SessionClusterRole),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *output == "text" {
		fmt.Fprintf(stdout, "Public Pool preflight\n  cluster:   %s\n  site:      %s\n  namespace: %s\n\n", target, orDash(ev.SiteName()), ns)
	}
	rep, err := preflight.Run(ctx, reg, env, preflight.Options{
		Only:    only,
		Skip:    append(append([]string{}, ev.Preflight.Skip...), skip...),
		Timeout: perCheck,
	})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *output == "json" {
		err = rep.WriteJSON(stdout)
	} else {
		err = rep.WriteText(stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return rep.ExitCode()
}

// buildRegistry composes the engine checks with the product's (ADR-0001: only cmd/ may import both).
func buildRegistry(ev engineconfig.Values, pv productconfig.Values) *preflight.Registry {
	reg := preflight.NewRegistry()
	preflight.RegisterEngine(reg, ev, checks.Extensions(pv))
	checks.Register(reg, pv)
	return reg
}

// restConfig uses in-cluster config inside a pod. Out of cluster it requires an
// explicit --kubeconfig, --context, or KUBECONFIG, because preflight creates
// test resources and must never land on whatever context happens to be current.
func restConfig(kubeconfig, kubeContext string) (*rest.Config, string, error) {
	if kubeconfig == "" && kubeContext == "" {
		if cfg, err := rest.InClusterConfig(); err == nil {
			return cfg, cfg.Host + " (in cluster)", nil
		} else if !errors.Is(err, rest.ErrNotInCluster) {
			return nil, "", err
		}
		if os.Getenv("KUBECONFIG") == "" {
			return nil, "", errors.New("preflight creates test pods and a scratch namespace: name the cluster explicitly with --kubeconfig, --context, or KUBECONFIG")
		}
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubeContext})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, "", fmt.Errorf("kubeconfig: %w", err)
	}
	raw, _ := cc.RawConfig()
	name := kubeContext
	if name == "" {
		name = raw.CurrentContext
	}
	return cfg, fmt.Sprintf("%s (context %s)", cfg.Host, orDash(name)), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
