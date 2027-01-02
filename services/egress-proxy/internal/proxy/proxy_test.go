package proxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ainsel-project/ainsel/services/egress-proxy/internal/hubpolicy"
	"github.com/ainsel-project/ainsel/shared/api/egress"
)

// fakePolicies knows one token.
type fakePolicies struct {
	token  string
	policy egress.AgentPolicy
	err    error
}

func (f fakePolicies) Policy(_ context.Context, token string) (egress.AgentPolicy, error) {
	if f.err != nil {
		return egress.AgentPolicy{}, f.err
	}
	if token != f.token {
		return egress.AgentPolicy{}, hubpolicy.ErrUnauthorized
	}
	return f.policy, nil
}

const testToken = "agt.a-1.secret" // #nosec G101 -- fake test token

// echoUpstream accepts one connection and echoes it; dialed tracks which
// address the proxy asked for.
func startProxy(t *testing.T, policies PolicySource) (string, *[]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	var dialed []string
	p := &Proxy{
		Policies: policies,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			var d net.Dialer
			return d.DialContext(ctx, network, ln.Addr().String())
		},
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), &dialed
}

func basic(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// connect sends a raw CONNECT and returns the status code and, on 200, the
// tunnel.
func connect(t *testing.T, proxyAddr, target, auth string) (int, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if auth != "" {
		req += "Proxy-Authorization: " + auth + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = c.Close()
		return resp.StatusCode, nil, nil
	}
	return resp.StatusCode, c, br
}

var pypiOnly = fakePolicies{token: testToken, policy: egress.AgentPolicy{Agent: "a-1", Effective: egress.Effective{Domains: []string{"pypi.org"}}}}

func TestTunnelToAnAllowedHost(t *testing.T) {
	addr, dialed := startProxy(t, pypiOnly)
	code, c, br := connect(t, addr, "files.pypi.org:443", basic("agent", testToken))
	if code != http.StatusOK {
		t.Fatalf("status %d, want 200", code)
	}
	defer func() { _ = c.Close() }()
	if _, err := io.WriteString(c, "ping"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo = %q, %v", got, err)
	}
	if len(*dialed) != 1 || (*dialed)[0] != "files.pypi.org:443" {
		t.Fatalf("dialed %v, want the CONNECT host itself", *dialed)
	}
}

func TestRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, target, auth string
		policies           PolicySource
		want               int
	}{
		{"host not on the list", "github.com:443", basic("agent", testToken), pypiOnly, http.StatusForbidden},
		{"lookalike host", "pypi.org.evil.io:443", basic("agent", testToken), pypiOnly, http.StatusForbidden},
		{"port other than 443", "pypi.org:22", basic("agent", testToken), pypiOnly, http.StatusForbidden},
		{"no login", "pypi.org:443", "", pypiOnly, http.StatusProxyAuthRequired},
		{"wrong token", "pypi.org:443", basic("agent", "agt.a-1.other"), pypiOnly, http.StatusProxyAuthRequired},
		{"bearer instead of basic", "pypi.org:443", "Bearer " + testToken, pypiOnly, http.StatusProxyAuthRequired},
		{"hub down", "pypi.org:443", basic("agent", testToken), fakePolicies{err: errors.New("hub down")}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, dialed := startProxy(t, tc.policies)
			if code, _, _ := connect(t, addr, tc.target, tc.auth); code != tc.want {
				t.Fatalf("status %d, want %d", code, tc.want)
			}
			if len(*dialed) != 0 {
				t.Fatalf("dialed %v on a refusal", *dialed)
			}
		})
	}
}

func TestAllowAllStillOnly443(t *testing.T) {
	all := fakePolicies{token: testToken, policy: egress.AgentPolicy{Agent: "a-1", Effective: egress.Effective{AllowAll: true}}}
	addr, _ := startProxy(t, all)
	if code, c, _ := connect(t, addr, "anything.example:443", basic("", testToken)); code != http.StatusOK {
		t.Fatalf("allow-all: %d", code)
	} else {
		_ = c.Close()
	}
	if code, _, _ := connect(t, addr, "anything.example:80", basic("", testToken)); code != http.StatusForbidden {
		t.Fatalf("port 80: %d, want 403", code)
	}
}

func TestPlainRequestsAreNotForwarded(t *testing.T) {
	addr, dialed := startProxy(t, pypiOnly)
	req, _ := http.NewRequest(http.MethodGet, "http://pypi.org/simple/", nil)
	req.Header.Set("Proxy-Authorization", basic("agent", testToken))
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := req.WriteProxy(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || len(*dialed) != 0 {
		t.Fatalf("plain GET: %d, dialed %v", resp.StatusCode, *dialed)
	}
}

func TestHealthz(t *testing.T) {
	addr, _ := startProxy(t, pypiOnly)
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz %d", resp.StatusCode)
	}
}

func TestProxyToken(t *testing.T) {
	for in, want := range map[string]string{
		basic("agent", "tok"): "tok",
		basic("tok", ""):      "tok",
		"Basic !!!":           "",
		"":                    "",
	} {
		if got := proxyToken(in); got != want {
			t.Errorf("proxyToken(%q) = %q, want %q", in, got, want)
		}
	}
}
