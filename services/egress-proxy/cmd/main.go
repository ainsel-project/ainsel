// Command egress-proxy is the agent egress proxy (issue #478): it tunnels an
// agent's HTTPS traffic to the hosts the agent's effective allow-list covers,
// and nothing else. See internal/proxy.
package main

import (
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/ainsel-project/ainsel/services/egress-proxy/internal/hubpolicy"
	"github.com/ainsel-project/ainsel/services/egress-proxy/internal/proxy"
)

// Version and Commit are set at build time.
var (
	Version = "dev"
	Commit  = "unknown"
)

// policyTTL is how long the proxy reuses an agent's policy before asking the
// hub again, and so the longest a policy change takes to reach a running task.
const policyTTL = 30 * time.Second

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":3128"
	}
	// "egress-proxy healthcheck" is the container's exec probe: the image has
	// no shell or HTTP client, and an exec probe needs no NetworkPolicy hole
	// for the kubelet.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck(addr))
	}
	hubURL := os.Getenv("HUB_URL")
	if hubURL == "" {
		slog.Error("HUB_URL is required")
		os.Exit(1)
	}
	policies := hubpolicy.New(hubURL, &http.Client{Timeout: 5 * time.Second}, policyTTL)
	srv := &http.Server{
		Addr:              addr,
		Handler:           &proxy.Proxy{Policies: policies},
		ReadHeaderTimeout: 10 * time.Second,
	}
	slog.Info("starting egress-proxy", "version", Version, "commit", Commit, "listen", addr, "hub", hubURL)
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("server error", "error", err)
		os.Exit(1)
	}
}

// healthcheck asks the local listener for /healthz and returns the exit code.
func healthcheck(addr string) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 1
	}
	c := &http.Client{Timeout: 3 * time.Second}
	// #nosec G704 -- loopback only; the port comes from the proxy's own LISTEN_ADDR.
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
