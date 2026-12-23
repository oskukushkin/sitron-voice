package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

const TrustedPeerHeader = "X-Voice-IP"

var blockedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"), netip.MustParsePrefix("240.0.0.0/4"),
}

func PublicIPv4(address netip.Addr) bool {
	if !address.Is4() {
		return false
	}
	for _, scope := range blockedNetworks {
		if scope.Contains(address) {
			return false
		}
	}
	return true
}

func PublicPrefix(prefix netip.Prefix) bool {
	if !prefix.Addr().Is4() || prefix.Bits() < 16 {
		return false
	}
	for _, scope := range blockedNetworks {
		if scope.Overlaps(prefix) {
			return false
		}
	}
	return true
}

func nginxPeer(header http.Header) (netip.Addr, error) {
	values := header.Values(TrustedPeerHeader)
	if len(values) != 1 {
		return netip.Addr{}, errors.New("missing trusted media peer")
	}
	ip, err := netip.ParseAddr(values[0])
	if err != nil || !PublicIPv4(ip) {
		return netip.Addr{}, errors.New("invalid trusted media peer")
	}
	return ip, nil
}

type MediaAdmission interface {
	Grant(context.Context, string, netip.Addr) error
	Refresh(context.Context, string, netip.Addr) error
	Revoke(context.Context, string, netip.Addr)
}

type PeerPacketConn struct {
	net.PacketConn
	mu       sync.Mutex
	peer     netip.Addr
	id       string
	until    time.Time
	firewall *http.Client
}

func NewPeerPacketConn(conn net.PacketConn, firewall *http.Client) *PeerPacketConn {
	return &PeerPacketConn{PacketConn: conn, firewall: firewall}
}

func (p *PeerPacketConn) Grant(ctx context.Context, id string, peer netip.Addr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !PublicIPv4(peer) || p.id != "" && p.id != id && time.Now().Before(p.until) {
		return errors.New("media peer not enabled")
	}
	if err := p.commitPolicy(ctx, "grant", id, peer); err != nil {
		return err
	}
	p.id, p.peer, p.until = id, peer, time.Now().Add(15*time.Second)
	return nil
}

func (p *PeerPacketConn) Refresh(ctx context.Context, id string, peer netip.Addr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.id != id || p.peer != peer || !time.Now().Before(p.until) {
		return errors.New("media peer lease lost")
	}
	if err := p.commitPolicy(ctx, "refresh", id, peer); err != nil {
		return err
	}
	p.until = time.Now().Add(15 * time.Second)
	return nil
}

func (p *PeerPacketConn) Revoke(ctx context.Context, id string, peer netip.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.id != id || p.peer != peer {
		return
	}
	p.id = ""
	p.peer = netip.Addr{}
	p.until = time.Time{}
	_ = p.commitPolicy(ctx, "revoke", id, peer)
}

func (p *PeerPacketConn) commitPolicy(ctx context.Context, action, id string, peer netip.Addr) error {
	if p.firewall == nil {
		return errors.New("private voice firewall unavailable")
	}
	deadline, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	body, err := json.Marshal(map[string]string{"action": action, "id": id, "peer": peer.String()})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(deadline, "POST", "http://local/lease", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := p.firewall.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 204 {
		return errors.New("private voice firewall denied peer")
	}
	return nil
}

func (p *PeerPacketConn) permitted(addr net.Addr) bool {
	udp, ok := addr.(*net.UDPAddr)
	if !ok {
		return false
	}
	address := udp.AddrPort().Addr().Unmap()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peer.IsValid() && address == p.peer && time.Now().Before(p.until)
}

func (p *PeerPacketConn) ReadFrom(dst []byte) (int, net.Addr, error) {
	for {
		n, addr, err := p.PacketConn.ReadFrom(dst)
		if err != nil || p.permitted(addr) {
			return n, addr, err
		}
	}
}

func (p *PeerPacketConn) WriteTo(data []byte, addr net.Addr) (int, error) {
	if !p.permitted(addr) {
		return 0, errors.New("destination outside active WebRTC lease")
	}
	return p.PacketConn.WriteTo(data, addr)
}
