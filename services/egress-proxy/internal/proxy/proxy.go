// Package proxy is the agent egress proxy: an HTTP forward proxy that only
// opens CONNECT tunnels to port 443, and only to hosts the calling agent's
// effective allow-list covers (issue #478).
//
// The agent logs in with its own hub token as the proxy password — the
// operator puts it into HTTPS_PROXY — so the proxy knows which agent is
// asking without trusting a source IP. It holds no credential of its own: it
// shows the agent's token to the hub to read that agent's policy, so the token
// can only ever reveal what its own agent may reach.
//
// The proxy resolves and dials the CONNECT host itself, so a client cannot
// name an allowed host and reach another address. It does not look inside the
// tunnel: a client that puts an allowed host in CONNECT and another name in
// TLS SNI still only reaches the allowed host's address.
package proxy

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ainsel-project/ainsel/services/egress-proxy/internal/hubpolicy"
	"github.com/ainsel-project/ainsel/shared/api/egress"
)

// PolicySource returns the effective policy for the agent a token belongs to.
type PolicySource interface {
	Policy(ctx context.Context, token string) (egress.AgentPolicy, error)
}

// Proxy is the http.Handler of the egress proxy.
type Proxy struct {
	Policies PolicySource
	// Dial opens the upstream connection. Defaults to a net.Dialer with a
	// 10 s timeout.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	Log  *slog.Logger
}

// realm is the Basic auth realm the proxy asks for.
const realm = `Basic realm="ainsel-agent-egress"`

func (p *Proxy) log() *slog.Logger {
	if p.Log != nil {
		return p.Log
	}
	return slog.Default()
}

func (p *Proxy) dial(ctx context.Context, addr string) (net.Conn, error) {
	if p.Dial != nil {
		return p.Dial(ctx, "tcp", addr)
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	return d.DialContext(ctx, "tcp", addr)
}

// ServeHTTP handles one proxy request.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" && r.URL.Host == "" {
			_, _ = io.WriteString(w, "ok\n")
			return
		}
		// Forwarding plain requests would let a client pick the destination
		// without a CONNECT authority to check.
		http.Error(w, "only CONNECT tunnels to port 443", http.StatusForbidden)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" || host == "" {
		http.Error(w, "only CONNECT tunnels to port 443", http.StatusForbidden)
		return
	}
	token := proxyToken(r.Header.Get("Proxy-Authorization"))
	if token == "" {
		w.Header().Set("Proxy-Authenticate", realm)
		http.Error(w, "proxy login required: the agent token is the password", http.StatusProxyAuthRequired)
		return
	}
	policy, err := p.Policies.Policy(r.Context(), token)
	if errors.Is(err, hubpolicy.ErrUnauthorized) {
		w.Header().Set("Proxy-Authenticate", realm)
		http.Error(w, "invalid agent token", http.StatusProxyAuthRequired)
		return
	}
	if err != nil {
		// Fail closed: without the policy nothing is known to be allowed.
		p.log().Error("egress policy unavailable", "host", host, "error", err)
		http.Error(w, "egress policy unavailable", http.StatusServiceUnavailable)
		return
	}
	if !policy.Allows(host) {
		p.log().Warn("egress denied", "agent", policy.Agent, "host", host)
		http.Error(w, "egress to "+host+" is not on this agent's allow-list", http.StatusForbidden)
		return
	}

	upstream, err := p.dial(r.Context(), net.JoinHostPort(host, port))
	if err != nil {
		p.log().Warn("egress dial failed", "agent", policy.Agent, "host", host, "error", err)
		http.Error(w, "cannot reach "+host, http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunneling unsupported", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		p.log().Error("hijack failed", "error", err)
		return
	}
	defer func() { _ = client.Close() }()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	start := time.Now()
	up, down := pipe(client, buf.Reader, upstream)
	p.log().Info("egress tunnel closed", "agent", policy.Agent, "host", host,
		"bytes_up", up, "bytes_down", down, "duration_ms", time.Since(start).Milliseconds())
}

// pipe copies both directions until both sides are done, and returns the
// bytes sent upstream and back. fromClient reads the client side through the
// server's buffer, so bytes it already read past the CONNECT line go first.
func pipe(client net.Conn, fromClient io.Reader, upstream net.Conn) (up, down int64) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		down, _ = io.Copy(client, upstream)
		closeWrite(client)
	}()
	up, _ = io.Copy(upstream, fromClient)
	closeWrite(upstream)
	wg.Wait()
	return up, down
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}

// proxyToken reads the agent token from a Basic Proxy-Authorization header.
// The token is the password; a client that put it into the user part instead
// (a proxy URL of the form http://<token>@host) is accepted too.
func proxyToken(header string) string {
	scheme, value, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return ""
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	user, pass, _ := strings.Cut(string(raw), ":")
	if pass != "" {
		return pass
	}
	return user
}
