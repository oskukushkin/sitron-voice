package voice

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

type syntheticProvider struct{}
type syntheticCoordination struct{}

func (syntheticCoordination) BrowserMode(context.Context, string) bool { return true }
func (syntheticCoordination) MatchCaller(_ context.Context, _ string, number string) CallMatch {
	if number == "+12025550109" {
		return CallMatch{Match: "matched", Contact: &CallRef{ID: 44, Name: "Синтетический клиент"}, Company: &CallRef{ID: 45, Name: "Синтетическая компания"}, Deal: &CallRef{ID: 41, Name: "Синтетическая сделка"}}
	}
	return CallMatch{Match: "unknown"}
}

func (syntheticCoordination) Lease(context.Context, string, string, string, string, string, *DialContext) error {
	return nil
}

func (syntheticProvider) Ready() bool                                    { return true }
func (syntheticProvider) Dial(context.Context, string) (AudioLeg, error) { return nil, io.EOF }

func TestVoiceSocketOwnershipAndRevocation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	var authorized atomic.Bool
	authorized.Store(true)
	token := strings.Repeat("x", 43)
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/session/check" && r.Header.Get("Cookie") == sessionCookie+"="+token && authorized.Load() {
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(401)
	}))
	defer auth.Close()
	authClient := auth.Client()
	host := auth.URL
	authClient.Transport = authRoute{authClient.Transport, host}
	media, err := NewMediaAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	handler := &Server{Origin: "https://voice.example.test", AuthClient: authClient, MediaAPI: media, Provider: syntheticProvider{}, Coordination: syntheticCoordination{}}
	gateway := httptest.NewTLSServer(handler)
	defer gateway.Close()
	// The same protected status endpoint is safe to poll before a socket exists.
	for _, check := range []struct {
		cookie string
		status int
	}{
		{"", 401}, {sessionCookie + "=" + token, 200}, {sessionCookie + "=" + token + "; " + sessionCookie + "=" + token, 401},
	} {
		req, err := http.NewRequestWithContext(ctx, "GET", gateway.URL+apiPrefix+"status", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", check.cookie)
		response, err := gateway.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != check.status || !strings.Contains(response.Header.Get("Cache-Control"), "no-store") {
			t.Fatal("unsafe gateway status")
		}
		if strings.Contains(string(body), "dial_context") != (check.status == 200) {
			t.Fatal("incorrect status capabilities")
		}
	}
	connect := func(origin string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "wss"+gateway.URL[5:]+apiPrefix+"socket", &websocket.DialOptions{
			HTTPClient: gateway.Client(), HTTPHeader: http.Header{"Origin": {origin}, "Cookie": {sessionCookie + "=" + token}},
		})
	}
	if _, response, err := connect("https://wrong.example.test"); err == nil || response.StatusCode != 403 {
		t.Fatalf("cross-origin status %v", response)
	}
	first, _, err := connect(handler.Origin)
	if err != nil {
		t.Fatal(err)
	}
	defer first.CloseNow()
	second, _, err := connect(handler.Origin)
	if err != nil {
		t.Fatal(err)
	}
	defer second.CloseNow()
	var received event
	if err := wsjson.Read(ctx, second, &received); err != nil || received.Code != "active_elsewhere" {
		t.Fatalf("unexpected second socket %v, %v", received, err)
	}
	if _, _, err := second.Read(ctx); websocket.CloseStatus(err) != 4409 {
		t.Fatalf("unexpected second close %v", err)
	}
	rejected := make(chan struct{}, 1)
	if !handler.OfferIncoming(Incoming{Number: "+12025550109", Reject: func() { rejected <- struct{}{} }}) {
		t.Fatal("authorized socket did not accept inbound signal")
	}
	if err := wsjson.Read(ctx, first, &received); err != nil || received.State != "ringing" {
		t.Fatalf("unexpected call event %v, %v", received, err)
	}
	authorized.Store(false)
	for {
		if err := wsjson.Read(ctx, first, &received); err != nil {
			if websocket.CloseStatus(err) != 4401 {
				t.Fatalf("expected revoked close, got %v", err)
			}
			break
		}
	}
	select {
	case <-rejected:
	case <-ctx.Done():
		t.Fatal("revocation left a ringing SIP leg")
	}
}

type authRoute struct {
	next   http.RoundTripper
	origin string
}

func (a authRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	mapped, err := http.NewRequestWithContext(req.Context(), req.Method, a.origin+req.URL.RequestURI(), req.Body)
	if err != nil {
		return nil, err
	}
	mapped.Header = req.Header.Clone()
	mapped.ContentLength = req.ContentLength
	return a.next.RoundTrip(mapped)
}
