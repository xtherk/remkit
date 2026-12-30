package client_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"remkit/internal/client"
	"remkit/internal/protocol"
)

func unusedLocalURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return "http://" + addr
}

func startMockAgentServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case protocol.HealthEndpoint:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case protocol.RPCEndpoint:
			var req protocol.RPCRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			resBytes, _ := json.Marshal(protocol.PingResult{
				OK:      true,
				Version: name,
			})
			_ = json.NewEncoder(w).Encode(protocol.RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  resBytes,
			})
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestClientMultiHostAutoProbe(t *testing.T) {
	deadURL := unusedLocalURL(t)
	liveSrv := startMockAgentServer(t, "work-pc-vpn")
	defer liveSrv.Close()

	cli, err := client.New(client.Options{
		Hosts:        []string{deadURL, liveSrv.URL},
		Token:        "test-token",
		ProbeTimeout: 1 * time.Second,
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	start := time.Now()
	res, err := cli.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	if res.Version != "work-pc-vpn" {
		t.Fatalf("expected agent work-pc-vpn, got %q", res.Version)
	}
	if cli.BaseURL() != liveSrv.URL {
		t.Fatalf("expected active BaseURL %s, got %s", liveSrv.URL, cli.BaseURL())
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("multi-host probe took too long: %v", time.Since(start))
	}
}

func TestClientMultiHostMidFlightFailover(t *testing.T) {
	var hits1, hits2 atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == protocol.HealthEndpoint {
			w.WriteHeader(http.StatusOK)
			return
		}
		hits1.Add(1)
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resBytes, _ := json.Marshal(protocol.PingResult{OK: true, Version: "lan-144"})
		_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: resBytes})
	}))
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == protocol.HealthEndpoint {
			// Slightly delay srv2 healthz initially so srv1 wins first probe deterministically.
			if hits1.Load() == 0 {
				time.Sleep(80 * time.Millisecond)
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		hits2.Add(1)
		var req protocol.RPCRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resBytes, _ := json.Marshal(protocol.PingResult{OK: true, Version: "vpn-21"})
		_ = json.NewEncoder(w).Encode(protocol.RPCResponse{JSONRPC: "2.0", ID: req.ID, Result: resBytes})
	}))
	defer srv2.Close()

	cli, err := client.New(client.Options{
		Hosts:        []string{srv1.URL, srv2.URL},
		Token:        "test-token",
		ProbeTimeout: 1 * time.Second,
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	res1, err := cli.Ping(context.Background())
	if err != nil || res1.Version != "lan-144" {
		t.Fatalf("first ping: res=%+v err=%v", res1, err)
	}

	// Simulate switching networks: srv1 becomes unreachable.
	srv1.Close()

	res2, err := cli.Ping(context.Background())
	if err != nil {
		t.Fatalf("failover ping failed: %v", err)
	}
	if res2.Version != "vpn-21" {
		t.Fatalf("expected failover to vpn-21, got %q", res2.Version)
	}
	if cli.BaseURL() != srv2.URL {
		t.Fatalf("expected active BaseURL %s, got %s", srv2.URL, cli.BaseURL())
	}
}
