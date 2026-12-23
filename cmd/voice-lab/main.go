// Command voice-lab exercises the signalling gateway without any external service.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	voice "github.com/oskukushkin/sitron-voice"
	"github.com/pion/webrtc/v4"
)

type lab struct{ token string }

// This transport answers the session probe in memory. It never dials a host.
func (l lab) RoundTrip(r *http.Request) (*http.Response, error) {
	code := http.StatusForbidden
	if r.URL.String() == "http://local/session/check" && r.Header.Get("Cookie") == "__Host-voice_session="+l.token {
		code = http.StatusNoContent
	}
	return &http.Response{StatusCode: code, Body: http.NoBody, Header: make(http.Header), Request: r}, nil
}
func (l lab) BrowserMode(_ context.Context, t string) bool { return t == l.token }
func (lab) Ready() bool                                    { return true }
func (lab) Dial(context.Context, string) (voice.AudioLeg, error) {
	return nil, errors.New("lab dial disabled")
}
func (lab) Lease(context.Context, string, string, string, string, string, *voice.DialContext) error {
	return errors.New("lab media disabled")
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "loopback signalling failed")
		os.Exit(1)
	}
}
func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var key [32]byte
	rand.Read(key[:])
	l := lab{base64.RawURLEncoding.EncodeToString(key[:])}
	service := &voice.Server{Origin: "https://voice.example.test", AuthClient: &http.Client{Transport: l}, Coordination: l, Provider: l, MediaAPI: webrtc.NewAPI(), OutboundAllowed: func(string) bool { return false }}
	server := httptest.NewTLSServer(service)
	defer server.Close()
	client := server.Client()
	client.Transport.(*http.Transport).Proxy = nil
	ws, _, err := websocket.Dial(ctx, "wss"+server.URL[5:]+"/api/voice/socket", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {service.Origin}, "Cookie": {"__Host-voice_session=" + l.token}}})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	rejected := make(chan struct{}, 2)
	call := voice.Incoming{Number: "+12025550100", Done: ctx.Done(), Reject: func() { rejected <- struct{}{} }, Accept: func(context.Context) (voice.AudioLeg, error) { return nil, errors.New("unexpected answer") }}
	for !service.OfferIncoming(call) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
	var ring, end struct{ Type, ID, State string }
	if err = wsjson.Read(ctx, ws, &ring); err != nil {
		return err
	}
	if ring.Type != "call" || ring.ID == "" || ring.State != "ringing" {
		return errors.New("expected ringing")
	}
	fmt.Println("inbound: ringing")
	if err = wsjson.Write(ctx, ws, map[string]string{"type": "hangup", "call_id": ring.ID}); err != nil {
		return err
	}
	if err = wsjson.Read(ctx, ws, &end); err != nil {
		return err
	}
	if end.Type != "call" || end.ID != ring.ID || end.State != "ended" || len(rejected) != 1 {
		return errors.New("expected one rejection")
	}
	fmt.Println("inbound: ended (rejected once)")
	return nil
}
