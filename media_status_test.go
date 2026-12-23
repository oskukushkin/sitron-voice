package voice

import (
	"encoding/json"
	"github.com/pion/webrtc/v4"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMediaStateRequiresTwoFreshLegs(t *testing.T) {
	start := time.Unix(1000, 0)
	b := &MediaBridge{}
	check := func(sec int, connected bool, want string) {
		t.Helper()
		if got := b.health(start.Add(time.Duration(sec)*time.Second), start, connected); got != want {
			t.Fatalf("%d: %s vs %s", sec, got, want)
		}
	}
	check(1, true, "checking")
	b.fromSIP.Store(start.UnixNano())
	check(3, true, "degraded")
	b.fromWebRTC.Store(start.Add(time.Second).UnixNano())
	check(3, false, "degraded")
	check(3, true, "flowing")
	check(4, true, "degraded")
	b.fromSIP.Store(start.Add(time.Second * 4).UnixNano())
	check(4, true, "flowing")
}
func TestCapabilitiesRequireReady(t *testing.T) {
	api, err := NewMediaAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	s := Server{Provider: syntheticProvider{}, MediaAPI: api}
	for _, ready := range []bool{false, true} {
		if ready {
			s.Coordination = syntheticCoordination{}
		}
		out := httptest.NewRecorder()
		s.writeStatus(out)
		var st struct {
			Enabled      bool
			Capabilities []string
		}
		if json.Unmarshal(out.Body.Bytes(), &st) != nil || st.Enabled != ready || (ready && (len(st.Capabilities) != 2 || st.Capabilities[0] != "dial_context" || st.Capabilities[1] != "media")) || (!ready && len(st.Capabilities) > 0) {
			t.Fatal(st)
		}
	}
}
func TestDialContextOnlyKnownKinds(t *testing.T) {
	for _, s := range []*DialContext{nil, {Kind: "contacts", ID: 1}, {Kind: "companies", ID: 2}, {Kind: "deals", ID: 3}} {
		if !s.valid() {
			t.Fatal("valid context refused")
		}
	}
	for _, s := range []*DialContext{{Kind: "contacts", ID: 0}, {Kind: "arbitrary", ID: 2}, {Kind: "deals", ID: 1 << 54}} {
		if s.valid() {
			t.Fatal("invalid context admitted")
		}
	}
}
