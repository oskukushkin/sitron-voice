package voice

import (
	"context"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
	"net/http"
	"net/http/httptest"

	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const examplePair = "exact-pair@voice.invalid"
const exampleNumber = "+12025550121"

type testHandoff struct {
	calls  atomic.Int32
	result string
}

func (h *testHandoff) Available(_ context.Context, _, pair, num string) bool {
	return pair == examplePair && num == exampleNumber
}
func (h *testHandoff) Route(_ context.Context, _, _, _, _ string) string {
	h.calls.Add(1)
	return h.result
}

func TestHandoffInterlock(t *testing.T) {
	for _, state := range []string{"mobile_sent", "mobile_unknown", "mobile_denied"} {
		t.Run(state, func(t *testing.T) {
			h := &testHandoff{result: state}
			token := strings.Repeat("x", 43)
			auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Cookie") == sessionCookie+"="+token {
					w.WriteHeader(204)
				} else {
					w.WriteHeader(401)
				}
			}))
			defer auth.Close()
			client := auth.Client()
			client.Transport = authRoute{client.Transport, auth.URL}
			control := &Server{AuthClient: client, Coordination: syntheticCoordination{}, Handoff: h}
			exerciseHandoff(t, t.Context(), control, token, state)
			if h.calls.Load() != 1 {
				t.Fatal("duplicate handoff")
			}
		})
	}
}
func exerciseHandoff(t *testing.T, ctx context.Context, control *Server, token, state string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	control.MediaAPI = webrtc.NewAPI()
	control.Provider = syntheticProvider{}
	control.Origin = "https://voice.example.test"
	gateway := httptest.NewTLSServer(control)
	defer gateway.Close()
	ws, _, err := websocket.Dial(ctx, "wss"+gateway.URL[5:]+apiPrefix+"socket", &websocket.DialOptions{HTTPClient: gateway.Client(), HTTPHeader: http.Header{"Origin": {control.Origin}, "Cookie": {sessionCookie + "=" + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var accepted, rejected atomic.Int32
	done := make(chan struct{})
	offer := Incoming{ProviderPair: examplePair, Number: exampleNumber, Done: done, Reject: func() { rejected.Add(1) }, Accept: func(context.Context) (AudioLeg, error) { accepted.Add(1); return nil, context.Canceled }}
	for !control.OfferIncoming(offer) {
		select {
		case <-ctx.Done():
			t.Fatal("no session")
		case <-time.After(5 * time.Millisecond):
		}
	}
	read := func(kind string) event {
		var e event
		if err := wsjson.Read(ctx, ws, &e); err != nil || e.Type != kind {
			t.Fatalf("expected %s, got %s (%s) %v", kind, e.Type, e.Code, err)
		}
		return e
	}
	send := func(c command) {
		if err := wsjson.Write(ctx, ws, c); err != nil {
			t.Fatal(err)
		}
	}
	ring := read("call")
	if !ring.MobileAvailable || ring.State != "ringing" {
		t.Fatal("no exact mobile option")
	}
	mobile := command{Type: "mobile", RequestID: "10000000-0000-4000-8000-000000000033", CallID: ring.ID}
	invalid := mobile
	invalid.Number = "+12025550122"
	send(invalid)
	read("mobile_denied")
	send(mobile)
	if read("mobile_pending").MobileCallID != ring.ID {
		t.Fatal("wrong pending call")
	}
	send(command{Type: "answer", CallID: ring.ID})
	send(command{Type: "hangup", CallID: ring.ID})
	send(mobile)
	if read(state).MobileCallID != ring.ID {
		t.Fatal("wrong outcome")
	}
	for i := 0; i < 3; i++ {
		if read("error").Code != "handoff_reserved" {
			t.Fatal("conflicting action allowed")
		}
	}
	close(done)
	if read("call").State != "ended" {
		t.Fatal("missing CANCEL completion")
	}
	if accepted.Load()+rejected.Load() != 0 {
		t.Fatal("SIP leg mutated locally during route")
	}
}
