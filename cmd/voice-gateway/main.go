// Command voice-gateway serves one operator behind a trusted HTTPS proxy.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/emiago/diago"
	sipmedia "github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	voice "github.com/oskukushkin/sitron-voice"
	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/webrtc/v4"
)

type config struct {
	Origin, ListenSocket, AdapterSocket string
	SIPHost, User, Password             string
	SIPPort, ICEPort, RTPFirst, RTPLast int
	BindIP                              netip.Addr
	Peers                               []netip.Prefix
	Outbound                            []string
}

var invalid = errors.New("invalid or missing private gateway configuration")

func readConfig(path string) (config, error) {
	var c config
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 65536 {
		return c, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return c, invalid
	}
	defer f.Close()
	if current, e := f.Stat(); e != nil || !os.SameFile(info, current) {
		return c, invalid
	}
	decoder := json.NewDecoder(io.LimitReader(f, 65537))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&c) != nil || decoder.Decode(new(any)) != io.EOF {
		return config{}, invalid
	}
	return c, c.validate()
}
func (c config) validate() error {
	origin, err := url.Parse(c.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || c.Origin != "https://"+origin.Host {
		return invalid
	}
	if !filepath.IsAbs(c.ListenSocket) || !filepath.IsAbs(c.AdapterSocket) || filepath.Clean(c.ListenSocket) == filepath.Clean(c.AdapterSocket) {
		return invalid
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9._+-]{1,128}$`).MatchString(c.User) || !regexp.MustCompile(`^[!-~]{1,200}$`).MatchString(c.Password) {
		return invalid
	}
	if len(c.SIPHost) > 253 || !regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$`).MatchString(c.SIPHost) {
		return invalid
	}
	if !voice.PublicIPv4(c.BindIP) || c.SIPPort < 1 || c.SIPPort > 65535 || c.ICEPort < 1024 || c.ICEPort > 65535 || c.RTPFirst < 1024 || c.RTPLast > 65535 || c.RTPFirst%2 != 0 || c.RTPLast-c.RTPFirst < 3 || c.RTPLast%2 == 0 || c.ICEPort >= c.RTPFirst && c.ICEPort <= c.RTPLast {
		return invalid
	}
	if len(c.Peers) == 0 || len(c.Peers) > 64 || len(c.Outbound) > 100 {
		return invalid
	}
	for _, prefix := range c.Peers {
		if !voice.PublicPrefix(prefix) || prefix != prefix.Masked() {
			return invalid
		}
	}
	number := regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	for _, n := range c.Outbound {
		if !number.MatchString(n) {
			return invalid
		}
	}
	return nil
}

type policy struct{ client *http.Client }

func (p policy) check(ctx context.Context, path, token string, v any) bool {
	var body bytes.Buffer
	method := "GET"
	if v != nil {
		method = "POST"
		if json.NewEncoder(&body).Encode(v) != nil {
			return false
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local"+path, &body)
	if err != nil {
		return false
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-voice_session", Value: token})
	}
	if v != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == 204
}
func (p policy) BrowserMode(ctx context.Context, token string) bool {
	return p.check(ctx, "/session/browser", token, nil)
}
func (p policy) Lease(ctx context.Context, token, action, id, number, requestID string, card *voice.DialContext) error {
	if !p.check(ctx, "/calls/lease", token, map[string]any{"action": action, "id": id, "number": number, "request_id": requestID, "context": card}) {
		return errors.New("lease denied")
	}
	return nil
}
func main() {
	if len(os.Args) != 3 || os.Args[1] != "-config" {
		fmt.Fprintln(os.Stderr, "usage: voice-gateway -config PATH")
		os.Exit(2)
	}
	c, err := readConfig(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, invalid)
		os.Exit(2)
	}
	// Libraries may log SIP headers and remote network details.
	log.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = serve(ctx, c)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(parent context.Context, c config) error {
	if err := c.validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", c.AdapterSocket)
	}}}
	defer client.CloseIdleConnections()
	auth := policy{client}
	if !auth.check(ctx, "/ready", "", nil) {
		return errors.New("policy adapter unavailable")
	}
	ln, err := net.Listen("unix", c.ListenSocket)
	if err != nil {
		return errors.New("cannot bind gateway socket")
	}
	defer ln.Close()
	if os.Chmod(c.ListenSocket, 0600) != nil {
		return errors.New("cannot secure gateway socket")
	}
	addr := netip.AddrPortFrom(c.BindIP, uint16(c.ICEPort))
	udp, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return errors.New("cannot bind media")
	}
	admission := voice.NewPeerPacketConn(udp, client)
	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: admission})
	defer mux.Close()
	tlsConfig := &tls.Config{ServerName: c.SIPHost, MinVersion: tls.VersionTLS12}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent(c.User), sipgo.WithUserAgentHostname(c.SIPHost), sipgo.WithUserAgenTLSConfig(tlsConfig))
	if err != nil {
		return errors.New("cannot start SIP user agent")
	}
	defer ua.Close()
	handler := &voice.Server{Origin: c.Origin, AuthClient: client, Coordination: auth, MediaAdmission: admission}
	handler.OutboundAllowed = func(n string) bool {
		for _, v := range c.Outbound {
			if n == v {
				return true
			}
		}
		return false
	}
	handler.MediaAPIForPeer = func(peer netip.Addr) (*webrtc.API, error) {
		settings := webrtc.SettingEngine{}
		logger := logging.NewDefaultLoggerFactory()
		logger.Writer = io.Discard
		settings.LoggerFactory = logger
		settings.SetLite(true)
		settings.SetICEUDPMux(mux)
		settings.SetIPFilter(func(candidate net.IP) bool { return candidate.Equal(net.IP(c.BindIP.AsSlice())) })
		settings.SetRemoteIPFilter(func(candidate net.IP) bool {
			address, ok := netip.AddrFromSlice(candidate)
			return ok && address.Unmap() == peer
		})
		settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
		return voice.NewMediaAPI(settings)
	}
	sipmedia.RTPPortStart, sipmedia.RTPPortEnd = c.RTPFirst, c.RTPLast
	provider := voice.NewSIP(ua, diago.Transport{Transport: "tls", BindHost: c.BindIP.String(), MediaSRTP: 1, TLSConf: tlsConfig}, sip.Uri{Scheme: "sips", Host: c.SIPHost, Port: c.SIPPort}, c.User, c.Password, c.Peers)
	handler.Provider = provider
	gateway := http.Server{Handler: handler, ReadHeaderTimeout: 4 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	results := make(chan error, 2)
	go func() { results <- gateway.Serve(ln) }()
	go func() { results <- provider.Start(ctx, handler.OfferIncoming) }()
	pending := 2
	select {
	case <-parent.Done():
	case <-results:
		pending--
		if parent.Err() == nil {
			err = errors.New("gateway stopped or SIP registration failed")
		}
	}
	cancel()
	gateway.Close()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for pending > 0 {
		select {
		case <-results:
			pending--
		case <-deadline.C:
			return errors.New("shutdown deadline reached")
		}
	}
	return err
}
