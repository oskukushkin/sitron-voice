package voice

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

const frameSize = 160
const frameDuration = 20 * time.Millisecond

var pcma = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMA, ClockRate: 8000, Channels: 1}

// NewMediaAPI configures a single audio codec supported by the browser and the SIP leg.
func NewMediaAPI(settings webrtc.SettingEngine) (*webrtc.API, error) {
	engine := &webrtc.MediaEngine{}
	if err := engine.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: pcma, PayloadType: 8}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(engine), webrtc.WithSettingEngine(settings)), nil
}

type AudioLeg interface {
	io.Reader
	io.Writer
	io.Closer
}

type MediaBridge struct {
	peer       *webrtc.PeerConnection
	track      *webrtc.TrackLocalStaticSample
	remote     chan *webrtc.TrackRemote
	notify     func(string)
	fromWebRTC atomic.Int64
	fromSIP    atomic.Int64
}

func NewMediaBridge(api *webrtc.API) (*MediaBridge, error) {
	peer, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	track, err := webrtc.NewTrackLocalStaticSample(pcma, "audio", "voice")
	if err != nil {
		_ = peer.Close()
		return nil, err
	}
	sender, err := peer.AddTrack(track)
	if err != nil {
		_ = peer.Close()
		return nil, err
	}
	go func() {
		for {
			if _, _, err := sender.ReadRTCP(); err != nil {
				return
			}
		}
	}()
	bridge := &MediaBridge{peer: peer, track: track, remote: make(chan *webrtc.TrackRemote, 1)}
	peer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if track.Codec().MimeType == webrtc.MimeTypePCMA && track.PayloadType() == 8 {
			select {
			case bridge.remote <- track:
			default:
			}
		}
	})
	return bridge, nil
}

func (b *MediaBridge) Answer(ctx context.Context, offer string) (webrtc.SessionDescription, error) {
	if len(offer) == 0 || len(offer) > 24<<10 {
		return webrtc.SessionDescription{}, errors.New("invalid audio offer")
	}
	if err := b.peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return webrtc.SessionDescription{}, err
	}
	answer, err := b.peer.CreateAnswer(nil)
	if err != nil {
		return webrtc.SessionDescription{}, err
	}
	gathered := webrtc.GatheringCompletePromise(b.peer)
	if err := b.peer.SetLocalDescription(answer); err != nil {
		return webrtc.SessionDescription{}, err
	}
	select {
	case <-ctx.Done():
		return webrtc.SessionDescription{}, ctx.Err()
	case <-gathered:
		return *b.peer.LocalDescription(), nil
	}
}

func (b *MediaBridge) waitConnected(ctx context.Context) error {
	wait, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	ticks := time.NewTicker(100 * time.Millisecond)
	defer ticks.Stop()
	for {
		switch b.peer.ConnectionState() {
		case webrtc.PeerConnectionStateConnected:
			return nil
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			return errors.New("WebRTC disconnected")
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-ticks.C:
		}
	}
}

// Count successfully forwarded frames only. Mute or DTX may pause one leg,
// so degraded by itself is diagnostic and never triggers a new call.
func (b *MediaBridge) health(now, started time.Time, connected bool) string {
	a, z := b.fromWebRTC.Load(), b.fromSIP.Load()
	if connected && a != 0 && z != 0 && now.Sub(time.Unix(0, a)) <= 3*time.Second && now.Sub(time.Unix(0, z)) <= 3*time.Second {
		return "flowing"
	}
	if now.Sub(started) < 3*time.Second {
		return "checking"
	}
	return "degraded"
}

func (b *MediaBridge) monitor(ctx context.Context) error {
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	var lost time.Time
	started := time.Now()
	last := "checking"
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-ticks.C:
			if state := b.health(now, started, b.peer.ConnectionState() == webrtc.PeerConnectionStateConnected); state != last && b.notify != nil {
				b.notify(state)
				last = state
			}
			if now.Sub(started) > 12*time.Second && (b.fromWebRTC.Load() == 0 || b.fromSIP.Load() == 0) {
				return errors.New("two-way voice media did not start")
			}
			switch b.peer.ConnectionState() {
			case webrtc.PeerConnectionStateConnected:
				lost = time.Time{}
			case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
				return errors.New("WebRTC disconnected")
			default:
				if lost.IsZero() {
					lost = now
				}
				if now.Sub(lost) >= 5*time.Second {
					return errors.New("WebRTC disconnected")
				}
			}
		}
	}
}

func (b *MediaBridge) Close() error { return b.peer.Close() }

// Run forwards encoded G.711 A-law frames. Closing either leg releases both readers.
func (b *MediaBridge) Run(ctx context.Context, leg AudioLeg) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan error, 3)
	go func() { results <- b.toSIP(ctx, leg) }()
	go func() { results <- b.toWebRTC(leg) }()
	var err error
	go func() { results <- b.monitor(ctx) }()
	remaining := 3
	select {
	case err = <-results:
		remaining--
	case <-ctx.Done():
		err = ctx.Err()
	}
	stop()
	_ = b.Close()
	_ = leg.Close()
	for range remaining {
		<-results
	}
	return err
}

func (b *MediaBridge) toSIP(ctx context.Context, destination io.Writer) error {
	var track *webrtc.TrackRemote
	select {
	case track = <-b.remote:
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return err
		}
		if packet.PayloadType != 8 || len(packet.Payload) != frameSize {
			continue
		}

		if n, err := destination.Write(packet.Payload); err != nil || n != frameSize {
			if err == nil {
				err = io.ErrShortWrite
			}
			return err
		}
		b.fromWebRTC.Store(time.Now().UnixNano())
	}
}

func (b *MediaBridge) toWebRTC(source io.Reader) error {
	frame := make([]byte, frameSize)
	for {
		if _, err := io.ReadFull(source, frame); err != nil {
			return err
		}

		if err := b.track.WriteSample(media.Sample{Data: frame, Duration: frameDuration}); err != nil {
			return err
		}
		b.fromSIP.Store(time.Now().UnixNano())
	}
}
