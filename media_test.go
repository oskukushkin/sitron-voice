package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/emiago/diago"
	sipmedia "github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func TestSIPWebRTCBidirectionalPCMA(t *testing.T) {
	for name, secure := range map[string]int{"RTP": 0, "SRTP": 1} {
		t.Run(name, func(t *testing.T) { checkSIPWebRTCBidirectionalPCMA(t, secure, 0, nil) })
	}
}

func checkSIPWebRTCBidirectionalPCMA(t *testing.T, secure int, channel byte, load *mediaLoad) {
	frames := 1
	if load != nil {
		frames = load.frames
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second+time.Duration(frames)*frameDuration)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	settings := webrtc.SettingEngine{}
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetRemoteIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	api, err := NewMediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := NewMediaBridge(api)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	browser, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	outbound, err := webrtc.NewTrackLocalStaticSample(pcma, "microphone", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := browser.AddTrack(outbound); err != nil {
		t.Fatal(err)
	}
	browserFrames := make(chan []byte, 1)
	trackErrors := make(chan error, 1)
	browser.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		var previous seqCheck
		for range frames {
			packet, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			if err := previous.accept(packet.SequenceNumber, packet.Timestamp, packet.SSRC); err != nil {
				trackErrors <- err
				return
			}
			select {
			case browserFrames <- packet.Payload:
			case <-ctx.Done():
				return
			}
		}
	})
	connected := make(chan struct{}, 1)
	browser.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	offer, err := browser.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(browser)
	if err := browser.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	answer, err := bridge.Answer(ctx, browser.LocalDescription().SDP)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := browser.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	pcmaOptions := diago.WithMediaConfig(diago.MediaConfig{Codecs: []sipmedia.Codec{sipmedia.CodecAudioAlaw}})
	server, err := sipgo.NewUA(sipgo.WithUserAgent("fixture-handset"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	handset := diago.NewDiago(server, pcmaOptions, diago.WithTransport(diago.Transport{
		Transport: "tcp", BindHost: "127.0.0.1", BindPort: port, MediaSRTP: secure,
	}))
	handsetResults := make(chan error, 1)
	browserAudio := bytes.Repeat([]byte{0x2a + channel, 0x54}, frameSize/2)
	sipAudio := bytes.Repeat([]byte{0x33 + channel, 0x66}, frameSize/2)
	inboundCopy, outboundCopy := bytes.Clone(browserAudio), bytes.Clone(sipAudio)
	if err := handset.ServeBackground(ctx, func(dialog *diago.DialogServerSession) {
		if dialog.FromUser() != "fixture-gateway" || dialog.InviteRequest.From().Address.Host != "127.0.0.1" {
			handsetResults <- errors.New("SIP INVITE did not use configured AOR")
			return
		}
		leg, err := dialog.Answer(diago.AnswerOptions{})
		if err == nil {
			err = verifyHandsetAudio(leg, inboundCopy, outboundCopy, frames)
		}
		handsetResults <- err
		<-ctx.Done()
	}); err != nil {
		t.Fatal(err)
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("fixture-gateway"), sipgo.WithUserAgentHostname("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	gateway := diago.NewDiago(ua, pcmaOptions, diago.WithTransport(diago.Transport{
		Transport: "tcp", BindHost: "127.0.0.1", MediaSRTP: secure,
	}))
	dialog, leg, err := gateway.Invite(ctx, sip.Uri{User: "fixture", Host: "127.0.0.1", Port: port}, diago.InviteOptions{Transport: "tcp"})
	if err != nil {
		t.Fatal(err)
	}
	audio, err := newSIPLeg(leg, dialog)
	if err != nil {
		t.Fatal(err)
	}
	defer audio.Close()
	audio.Reader = &observedReader{Reader: audio.Reader, dialog: leg}
	relay := make(chan error, 1)
	go func() { relay <- bridge.Run(ctx, audio) }()
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ticker := time.NewTicker(frameDuration)
	defer ticker.Stop()
	sent := 0
	receivedBrowser, receivedHandset := 0, false
	if load != nil {
		load.enter()
		defer load.leave()
	}
	for receivedBrowser < frames || !receivedHandset {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-relay:
			t.Fatalf("bridge ended after %d sent / %d returned: %v", sent, receivedBrowser, err)
		case err := <-trackErrors:
			t.Fatal(err)
		case <-ticker.C:
			if sent >= frames {
				continue
			}
			binary.BigEndian.PutUint32(browserAudio[:4], uint32(sent))
			sent++
			if err := outbound.WriteSample(media.Sample{Data: browserAudio, Duration: frameDuration}); err != nil {
				t.Fatal(err)
			}
		case err := <-handsetResults:
			if err != nil {
				t.Fatal(err)
			}
			receivedHandset = true
		case frame := <-browserFrames:
			binary.BigEndian.PutUint32(sipAudio[:4], uint32(receivedBrowser))
			if !bytes.Equal(frame, sipAudio) {
				t.Fatalf("WebRTC payload mismatch at frame %d", receivedBrowser)
			}
			receivedBrowser++
			if receivedBrowser == 1 && load != nil {
				load.record(time.Since(began))
			}
		}
	}
	cancel()
	select {
	case <-relay:
	case <-time.After(2 * time.Second):
		t.Fatal("media relay survived call cancellation")
	}
}

func verifyHandsetAudio(leg *diago.DialogMedia, inbound, outbound []byte, frames int) error {
	reader, err := leg.AudioReader()
	if err != nil {
		return err
	}
	writer, err := leg.AudioWriter()
	if err != nil {
		return err
	}
	data := make([]byte, frameSize)
	reader = &observedReader{Reader: reader, dialog: leg}
	for i := range frames {
		if _, err := io.ReadFull(reader, data); err != nil {
			return fmt.Errorf("handset after %d frames: %w", i, err)
		}
		binary.BigEndian.PutUint32(inbound[:4], uint32(i))
		binary.BigEndian.PutUint32(outbound[:4], uint32(i))
		if !bytes.Equal(inbound, data) {
			return fmt.Errorf("SIP payload mismatch at frame %d", i)
		}
		if _, err = writer.Write(outbound); err != nil {
			return err
		}
	}
	return nil
}

func TestSIPIncomingAudioRemainsOpenAfterAnswer(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	reserved, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()
	server, err := sipgo.NewUA(sipgo.WithUserAgent("fixture-incoming-gateway"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	sipAdapter := NewSIP(server, diago.Transport{Transport: "tcp", BindHost: "127.0.0.1", BindPort: port, MediaSRTP: 1},
		sip.Uri{}, "fixture", "fixture", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	sipAdapter.ready.Store(true)
	ringing := make(chan Incoming, 1)
	if err := sipAdapter.client.ServeBackground(ctx, func(dialog *diago.DialogServerSession) {
		sipAdapter.handleIncoming(ctx, dialog, func(incoming Incoming) bool { ringing <- incoming; return true })
	}); err != nil {
		t.Fatal(err)
	}
	caller, err := sipgo.NewUA(sipgo.WithUserAgent("fixture-incoming-handset"), sipgo.WithUserAgentHostname("127.0.0.1"))
	if err != nil {
		t.Fatal(err)
	}
	defer caller.Close()
	handset := diago.NewDiago(caller, diago.WithTransport(diago.Transport{Transport: "tcp", BindHost: "127.0.0.1", MediaSRTP: 1}),
		diago.WithMediaConfig(diago.MediaConfig{Codecs: []sipmedia.Codec{sipmedia.CodecAudioAlaw}}))
	handsetAudio := bytes.Repeat([]byte{0x5a, 0x10}, frameSize/2)
	gatewayAudio := bytes.Repeat([]byte{0xa5, 0x01}, frameSize/2)
	callerResult := make(chan error, 1)
	go func() {
		headers := []sip.Header{&sip.FromHeader{Address: sip.Uri{User: "12025550109", Host: "127.0.0.1"}}}
		dialog, leg, err := handset.Invite(ctx, sip.Uri{User: "fixture", Host: "127.0.0.1", Port: port}, diago.InviteOptions{Transport: "tcp", Headers: headers})
		if err != nil {
			callerResult <- err
			return
		}
		defer dialog.Close()
		reader, err := leg.AudioReader()
		if err != nil {
			callerResult <- err
			return
		}
		writer, err := leg.AudioWriter()
		if err != nil {
			callerResult <- err
			return
		}
		if _, err = writer.Write(handsetAudio); err != nil {
			callerResult <- err
			return
		}
		buffer := make([]byte, frameSize)
		if _, err = io.ReadFull(reader, buffer); err == nil && !bytes.Equal(buffer, gatewayAudio) {
			err = errors.New("incoming handset received wrong audio")
		}
		callerResult <- err
	}()
	var pending Incoming
	select {
	case pending = <-ringing:
	case err := <-callerResult:
		t.Fatalf("call ended before ringing: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if pending.Number != "+12025550109" {
		t.Fatal("incorrect inbound number")
	}
	leg, err := pending.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer leg.Close()
	fromHandset := make([]byte, frameSize)
	if _, err := io.ReadFull(leg, fromHandset); err != nil || !bytes.Equal(fromHandset, handsetAudio) {
		t.Fatalf("incoming media did not survive answer: %v", err)
	}
	if _, err := leg.Write(gatewayAudio); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-callerResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
