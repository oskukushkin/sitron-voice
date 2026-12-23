package voice

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestLeaseMediaAdmitsOnlyTrustedProxyAddress(t *testing.T) {
	header := http.Header{"X-Forwarded-For": {"8.8.8.8"}}
	if _, err := nginxPeer(header); err == nil {
		t.Fatal("forwarded browser header accepted")
	}
	header.Set(TrustedPeerHeader, "127.0.0.1")
	if _, err := nginxPeer(header); err == nil {
		t.Fatal("private proxy peer accepted")
	}
	header.Set(TrustedPeerHeader, "8.8.8.8")
	peer, err := nginxPeer(header)
	if err != nil {
		t.Fatal(err)
	}
	header.Add(TrustedPeerHeader, "9.9.9.9")
	if _, err := nginxPeer(header); err == nil {
		t.Fatal("ambiguous proxy peer accepted")
	}
	var calls []string
	firewall := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value map[string]string
		if r.URL.Path != "/lease" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&value) != nil || value["peer"] != "8.8.8.8" {
			t.Error("unexpected private firewall request")
		}
		calls = append(calls, value["action"])
		w.WriteHeader(204)
	}))
	defer firewall.Close()
	client := firewall.Client()
	client.Transport = authRoute{client.Transport, firewall.URL}
	policy := NewPeerPacketConn(nil, client)
	id := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	active := net.UDPAddrFromAddrPort(netip.AddrPortFrom(peer, 12345))
	other := net.UDPAddrFromAddrPort(netip.MustParseAddrPort("9.9.9.9:12345"))
	if policy.permitted(active) {
		t.Fatal("expired or absent peer admitted")
	}
	if err := policy.Grant(context.Background(), id, peer); err != nil {
		t.Fatal(err)
	}
	if !policy.permitted(active) || policy.permitted(other) {
		t.Fatal("incorrect packet peer access")
	}
	if _, err := policy.WriteTo([]byte("not sent"), other); err == nil {
		t.Fatal("untrusted destination permitted")
	}
	if err := policy.Refresh(context.Background(), id, peer); err != nil {
		t.Fatal(err)
	}
	policy.Revoke(context.Background(), id, peer)
	if policy.permitted(active) || len(calls) != 3 {
		t.Fatal("active media survived lease teardown")
	}
}

func TestReflexiveOfferCannotNameRemotePort(t *testing.T) {
	offer := "v=0\r\no=- 1 1 IN IP4 8.8.8.8\r\ns=-\r\nt=0 0\r\nm=audio 65432 UDP/TLS/RTP/SAVPF 8\r\nc=IN IP4 8.8.8.8\r\na=rtcp-mux\r\na=rtcp:65433 IN IP4 8.8.8.8\r\na=candidate:1 1 UDP 1 8.8.8.8 65432 typ host\r\na=end-of-candidates\r\n"
	clean, err := reflexiveOffer(offer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(clean, "8.8.8.8") || strings.Contains(clean, "65432") || strings.Contains(clean, "65433") ||
		strings.Contains(clean, "candidate:") || !strings.Contains(clean, "m=audio 9 UDP/TLS/RTP/SAVPF 8") {
		t.Fatal("untrusted media destination survived validation")
	}
	if _, err := reflexiveOffer(strings.Replace(offer, "UDP/TLS/RTP/SAVPF", "RTP/AVP", 1)); err == nil {
		t.Fatal("cleartext media offer accepted")
	}
}
