package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	voice "github.com/oskukushkin/sitron-voice"
)

func TestFailClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voice.json")
	if _, e := readConfig(path); e == nil {
		t.Fatal("missing configuration accepted")
	}
	for _, data := range []string{"", "{}", "{} {}", "{\"unknown\":true}"} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, e := readConfig(path); e == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	if e := serve(t.Context(), config{}); e != invalid {
		t.Fatal("failed to reject empty configuration before I/O")
	}
}

func TestAdapterContract(t *testing.T) {
	dir, err := os.MkdirTemp("", "policy-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session/browser", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "__Host-voice_session=synthetic" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /calls/lease", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Action, ID string
			Context    *voice.DialContext
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Action != "acquire" || payload.ID != "lab" || payload.Context == nil || payload.Context.ID != 42 {
			w.WriteHeader(403)
			return
		}
		w.WriteHeader(204)
	})
	srv := http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go srv.Serve(listener)
	defer srv.Close()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}}
	defer client.CloseIdleConnections()
	p := policy{client}
	if p.BrowserMode(t.Context(), "invalid") || !p.BrowserMode(t.Context(), "synthetic") {
		t.Fatal("browser policy")
	}
	if p.Lease(t.Context(), "synthetic", "acquire", "lab", "", "", &voice.DialContext{Kind: "contacts", ID: 42}) != nil || p.Lease(t.Context(), "synthetic", "acquire", "lab", "", "", nil) == nil {
		t.Fatal("lease policy")
	}
	// Addresses below test classification only. The local adapter rejects readiness.
	ip := netip.MustParseAddr("8.8.8.8")
	c := config{Origin: "https://voice.example.test", ListenSocket: filepath.Join(dir, "unused"), AdapterSocket: socket, SIPHost: "sip.example.invalid", User: "fixture", Password: "invalid", BindIP: ip, SIPPort: 5061, ICEPort: 32000, RTPFirst: 32002, RTPLast: 32005, Peers: []netip.Prefix{netip.PrefixFrom(ip, 32)}}
	path := filepath.Join(dir, "voice.json")
	data, _ := json.Marshal(c)
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readConfig(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = readConfig(path); err == nil {
		t.Fatal("permissive configuration accepted")
	}
	if err = serve(t.Context(), c); err == nil || err.Error() != "policy adapter unavailable" {
		t.Fatal("missing readiness accepted")
	}
	if _, err = os.Stat(c.ListenSocket); !os.IsNotExist(err) {
		t.Fatal("opened listener")
	}
}
