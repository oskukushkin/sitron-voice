package voice

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

func TestTLSRegisteredFlowDeliversIncomingWithoutSIPListener(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	roots := x509.NewCertPool()
	roots.AddCert(issuer.Certificate())
	serverTLS := issuer.TLS.Clone()
	issuer.Close()
	line, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer line.Close()
	port := line.Addr().(*net.TCPAddr).Port
	backend := make(chan error, 1)
	go func() { backend <- simulateTLSRegistrar(line, port) }()

	clientTLS := &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, MinVersion: tls.VersionTLS12}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("fixture"), sipgo.WithUserAgentHostname("127.0.0.1"), sipgo.WithUserAgenTLSConfig(clientTLS))
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	adapter := NewSIP(ua, diago.Transport{Transport: "tls", BindHost: "127.0.0.1", MediaSRTP: 1, TLSConf: clientTLS},
		sip.Uri{Scheme: "sips", Host: "127.0.0.1", Port: port}, "fixture", "synthetic", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	calls := make(chan Incoming, 1)
	started := make(chan error, 1)
	go func() { started <- adapter.Start(ctx, func(event Incoming) bool { calls <- event; return true }) }()
	for range 2 {
		select {
		case call := <-calls:
			if !adapter.Ready() || call.Number != "+12025550109" {
				t.Fatal("unexpected authenticated inbound flow")
			}
			call.Reject()
		case err := <-backend:
			t.Fatalf("fixture TLS peer ended before call: %v", err)
		case err := <-started:
			t.Fatalf("TLS registration ended before call: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	stop()
	_ = ua.Close()
}

func TestSIPMediaPolicyRefusesDowngradeAndForeignRelay(t *testing.T) {
	adapter := &SIP{sources: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}
	fixtureSDP := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=fixture\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 39000 RTP/SAVP 8\r\na=rtpmap:8 PCMA/8000\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:fixture\r\n"
	if !adapter.allowedSDP([]byte(fixtureSDP)) {
		t.Fatal("the expected encrypted fixture profile was rejected")
	}
	for _, bad := range []string{
		strings.Replace(fixtureSDP, "RTP/SAVP", "RTP/AVP", 1),
		strings.ReplaceAll(fixtureSDP, "127.0.0.1", "127.0.0.2"),
		strings.Replace(fixtureSDP, "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:fixture\r\n", "", 1),
	} {
		if adapter.allowedSDP([]byte(bad)) {
			t.Fatal("unexpected downgrade or foreign-media acceptance")
		}
	}
}

func simulateTLSRegistrar(listener net.Listener, port int) error {
	connection, err := listener.Accept()
	if err != nil {
		return err
	}
	defer connection.Close()
	_ = connection.SetDeadline(time.Now().Add(6 * time.Second))
	reader := bufio.NewReader(connection)
	request, headers, err := readSIPMessage(reader)
	if err != nil || !strings.HasPrefix(request, "REGISTER sips:") {
		return fmt.Errorf("expected TLS REGISTER: %w", err)
	}
	if !strings.Contains(headers["from"], "fixture@127.0.0.1") ||
		!strings.Contains(headers["to"], "fixture@127.0.0.1") ||
		!strings.Contains(headers["contact"], "fixture@") {
		return errors.New("SIP REGISTER identity fields did not match")
	}

	reply := fmt.Sprintf("SIP/2.0 200 OK\r\nVia: %s\r\nFrom: %s\r\nTo: %s;tag=synthetic-peer\r\nCall-ID: %s\r\nCSeq: %s\r\nContact: %s\r\nExpires: 180\r\nContent-Length: 0\r\n\r\n",
		headers["via"], headers["from"], headers["to"], headers["call-id"], headers["cseq"], headers["contact"])
	if _, err := io.WriteString(connection, reply); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	key := make([]byte, 30)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	sdp := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=fixture\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 39000 RTP/SAVP 8\r\na=rtpmap:8 PCMA/8000\r\na=ptime:20\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:" + base64.StdEncoding.EncodeToString(key) + "\r\n"
	invite := fmt.Sprintf("INVITE sips:fixture@127.0.0.1 SIP/2.0\r\nVia: SIP/2.0/TLS 127.0.0.1:%d;branch=z9hG4bK-fixture-incoming\r\nFrom: <sips:12025550109@127.0.0.1>;tag=fixture-caller\r\nTo: <sips:fixture@127.0.0.1>\r\nCall-ID: incoming-on-registered-flow\r\nCSeq: 1 INVITE\r\nContact: <sips:fixture@127.0.0.1:%d;transport=tls>\r\nMax-Forwards: 70\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s", port, port, len(sdp), sdp)
	for i := range 2 {
		wire := strings.ReplaceAll(invite, "fixture-incoming", fmt.Sprintf("fixture-incoming-%d", i))
		wire = strings.ReplaceAll(wire, "incoming-on-registered-flow", fmt.Sprintf("incoming-on-registered-flow-%d", i))
		if _, err := io.WriteString(connection, wire); err != nil {
			return err
		}
		rang := false
		for range 3 {
			response, _, err := readSIPMessage(reader)
			if err != nil {
				return err
			}
			if strings.HasPrefix(response, "SIP/2.0 180 ") {
				rang = true
				final, _, err := readSIPMessage(reader)
				if err != nil {
					return err
				}
				if !strings.HasPrefix(final, "SIP/2.0 480 ") {
					return errors.New("SIP invitation did not close")
				}
				break
			}
		}
		if !rang {
			return errors.New("SIP incoming did not ring on registered connection")
		}
	}
	return nil
}

func readSIPMessage(reader *bufio.Reader) (string, map[string]string, error) {
	start, err := reader.ReadString('\n')
	if err != nil {
		return "", nil, err
	}
	headers := make(map[string]string)
	for i := 0; i < 30; i++ {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		if line == "\r\n" {
			size, err := strconv.Atoi(headers["content-length"])
			if err != nil || size < 0 || size > 64<<10 {
				return "", nil, errors.New("bad SIP fixture message length")
			}
			_, err = io.CopyN(io.Discard, reader, int64(size))
			return start, headers, err
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return "", nil, errors.New("malformed SIP fixture header")
		}
		headers[strings.ToLower(key)] = strings.TrimSpace(value)
	}
	return "", nil, errors.New("too many SIP fixture headers")
}

func TestTLSRegistrationStopsAfterRejectedDigest(t *testing.T) {
	for _, status := range []int{401, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) { checkRejectedDigest(t, status) })
	}
}

func checkRejectedDigest(t *testing.T, status int) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	roots := x509.NewCertPool()
	roots.AddCert(issuer.Certificate())
	serverTLS := issuer.TLS.Clone()
	issuer.Close()
	line, err := tls.Listen("tcp", "127.0.0.1:0", serverTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer line.Close()
	port := line.Addr().(*net.TCPAddr).Port
	backend := make(chan error, 1)
	go func() {
		connection, err := line.Accept()
		if err != nil {
			backend <- err
			return
		}
		defer connection.Close()
		_ = connection.SetDeadline(time.Now().Add(4 * time.Second))
		reader := bufio.NewReader(connection)
		for index := 0; index < 2; index++ {
			start, headers, err := readSIPMessage(reader)
			if err != nil || !strings.HasPrefix(start, "REGISTER sips:") || (headers["authorization"] != "") != (index == 1) {
				backend <- errors.New("unexpected synthetic Digest request sequence")
				return
			}
			reply := fmt.Sprintf("SIP/2.0 401 Unauthorized\r\nVia: %s\r\nFrom: %s\r\nTo: %s;tag=synthetic-auth\r\nCall-ID: %s\r\nCSeq: %s\r\nWWW-Authenticate: Digest realm=\"fixture\", nonce=\"synthetic-challenge\", algorithm=SHA-256, qop=\"auth\"\r\nContent-Length: 0\r\n\r\n",
				headers["via"], headers["from"], headers["to"], headers["call-id"], headers["cseq"])
			if index == 1 && status == 403 {
				reply = strings.Replace(reply, "401 Unauthorized", "403 Forbidden", 1)
				reply = strings.Split(reply, "WWW-Authenticate:")[0] + "Content-Length: 0\r\n\r\n"
			}
			if _, err := io.WriteString(connection, reply); err != nil {
				backend <- err
				return
			}
		}
		_ = connection.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		if _, _, err := readSIPMessage(reader); err == nil {
			backend <- errors.New("unexpected third REGISTER after rejected credentials")
			return
		}
		backend <- nil
	}()
	clientTLS := &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, MinVersion: tls.VersionTLS12}
	ua, err := sipgo.NewUA(sipgo.WithUserAgenTLSConfig(clientTLS))
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	adapter := NewSIP(ua, diago.Transport{Transport: "tls", BindHost: "127.0.0.1", MediaSRTP: 1, TLSConf: clientTLS},
		sip.Uri{Scheme: "sips", Host: "127.0.0.1", Port: port}, "fixture", "synthetic-wrong-password", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	var failure Failure
	adapter.OnRegistrationFailure = func(f Failure) { failure = f }
	if err := adapter.Start(ctx, func(Incoming) bool { return false }); err == nil || adapter.Ready() {
		t.Fatal("rejected REGISTER became ready")
	}
	if failure.SIPStatus != status || failure.Stage != "register" || (status == 403 && failure.Code != "sip_forbidden") {
		t.Fatal("incorrect status", failure)
	}
	if err := <-backend; err != nil {
		t.Fatal(err)
	}
}
