package voice

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/diago"
	sipmedia "github.com/emiago/diago/media"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/pion/sdp/v3"
)

type SIP struct {
	client                *diago.Diago
	peer                  sip.Uri
	transport             string
	username              string
	password              string
	sources               []netip.Prefix
	secureMedia           bool
	ready                 atomic.Bool
	OnRegistered          func()
	OnRegistrationFailure func(Failure)
	MobileWaitAllowed     func(context.Context) bool
	waitingMobile         atomic.Bool
}

func NewSIP(ua *sipgo.UserAgent, transport diago.Transport, peer sip.Uri, user, password string, sources []netip.Prefix) *SIP {
	peer.UriParams = sip.NewParams()
	peer.UriParams.Add("transport", transport.Transport)
	return &SIP{
		client: diago.NewDiago(ua, diago.WithTransport(transport), diago.WithMediaConfig(diago.MediaConfig{
			Codecs: []sipmedia.Codec{sipmedia.CodecAudioAlaw},
		})),
		peer: peer, transport: transport.Transport, username: user, password: password, sources: sources, secureMedia: transport.MediaSRTP != 0,
	}
}

func (s *SIP) Ready() bool { return s.ready.Load() }

func (s *SIP) Start(ctx context.Context, offer func(Incoming) bool) error {
	handle := func(dialog *diago.DialogServerSession) {
		s.handleIncoming(ctx, dialog, offer)
	}
	if s.transport == "tls" {
		// Inbound INVITEs can use the registered outgoing TLS connection.
		// Keep SIP off all listeners on the host.
		s.client.HandleFunc(handle)
	} else if err := s.client.ServeBackground(ctx, handle); err != nil {
		return errors.New("SIP listener unavailable")
	}
	uri := s.peer
	uri.User = s.username
	transaction, err := s.client.RegisterTransaction(ctx, uri, diago.RegisterOptions{Username: s.username, Password: s.password, Expiry: 180 * time.Second})
	if err != nil {
		if s.OnRegistrationFailure != nil && ctx.Err() == nil {
			s.OnRegistrationFailure(RegistrationFailure("setup", err))
		}
		return errors.New("SIP registration setup failed")
	}
	regCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = protectRegistration(regCtx, transaction.Register)
	cancel()
	if err != nil {
		if s.OnRegistrationFailure != nil && ctx.Err() == nil {
			s.OnRegistrationFailure(RegistrationFailure("register", err))
		}
		return errors.New("SIP registration rejected")
	}
	if s.OnRegistered != nil {
		s.OnRegistered()
	}
	s.ready.Store(true)
	defer func() {
		// Stop admitting calls before waiting for the unregister transaction.
		s.ready.Store(false)
		expire, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = protectRegistration(expire, transaction.Unregister)
	}()
	if err := protectRegistration(ctx, transaction.QualifyLoop); err != nil && ctx.Err() == nil {
		if s.OnRegistrationFailure != nil && ctx.Err() == nil {
			s.OnRegistrationFailure(RegistrationFailure("refresh", err))
		}
		return errors.New("SIP registration refresh failed")
	}
	return nil
}

func (s *SIP) Dial(ctx context.Context, number string) (AudioLeg, error) {
	if !s.Ready() || !phonePattern.MatchString(number) {
		return nil, errors.New("SIP dial denied")
	}
	target := s.peer
	target.User = strings.TrimPrefix(number, "+")
	dialog, media, err := s.client.Invite(ctx, target, diago.InviteOptions{
		Transport: s.transport, Username: s.username, Password: s.password,
		OnResponse: func(response *sip.Response) error {
			if s.secureMedia && response.StatusCode >= 200 && response.StatusCode < 300 && !s.allowedSDP(response.Body()) {
				return errors.New("SIP answer did not meet encrypted media policy")
			}
			return nil
		},
	})
	if err != nil {
		return nil, errors.New("SIP outbound call failed")
	}
	return newSIPLeg(media, dialog)
}

func (s *SIP) handleIncoming(ctx context.Context, dialog *diago.DialogServerSession, offer func(Incoming) bool) {
	host, _, splitErr := net.SplitHostPort(dialog.InviteRequest.Source())
	address, parseErr := netip.ParseAddr(host)
	number := "+" + strings.TrimPrefix(dialog.FromUser(), "+")
	if splitErr != nil || parseErr != nil || !s.Ready() || !s.allowedSource(address.Unmap()) ||
		!strings.EqualFold(dialog.Transport(), s.transport) || !phonePattern.MatchString(number) ||
		(s.secureMedia && !s.allowedSDP(dialog.InviteRequest.Body())) {
		_ = dialog.Respond(403, "Forbidden", nil)
		return
	}
	if err := dialog.Respond(180, "Ringing", nil); err != nil {
		return
	}
	mobileDeadline := time.Now().Add(20 * time.Second)
	pending, stop := context.WithTimeout(dialog.Context(), 25*time.Second)
	defer stop()
	terminate := context.AfterFunc(ctx, stop)
	defer terminate()
	type decision struct {
		ctx    context.Context
		answer chan acceptedSIP
	}
	accept := make(chan decision)
	incoming := Incoming{
		Number: number, Done: pending.Done(), Reject: stop,
		Accept: func(call context.Context) (AudioLeg, error) {
			answer := make(chan acceptedSIP, 1)
			select {
			case accept <- decision{ctx: call, answer: answer}:
			case <-pending.Done():
				return nil, errors.New("SIP invitation expired")
			case <-call.Done():
				return nil, call.Err()
			}
			select {
			case result := <-answer:
				return result.leg, result.err
			case <-call.Done():
				return nil, call.Err()
			}
		},
	}
	if !offer(incoming) {
		s.waitForMobile(ctx, dialog, mobileDeadline)
		return
	}
	select {
	case <-dialog.Context().Done():
		return
	case <-pending.Done():
		_ = dialog.Respond(480, "Temporarily Unavailable", nil)
	case response := <-accept:
		if response.ctx.Err() != nil {
			_ = dialog.Respond(480, "Temporarily Unavailable", nil)
			response.answer <- acceptedSIP{err: response.ctx.Err()}
			return
		}
		media, err := dialog.Answer(diago.AnswerOptions{})
		if err != nil {
			response.answer <- acceptedSIP{err: errors.New("answer failed")}
			return
		}
		leg, err := newSIPLeg(media, dialog)
		if response.ctx.Err() != nil && leg != nil {
			_ = leg.Close()
			return
		}
		response.answer <- acceptedSIP{leg, err}
		if err == nil {
			select {
			case <-dialog.Context().Done():
			case <-leg.done:
			case <-ctx.Done():
				_ = leg.Close()
			}
		}
	}
}

func (s *SIP) waitForMobile(ctx context.Context, dialog *diago.DialogServerSession, deadline time.Time) {
	check, finish := context.WithTimeout(dialog.Context(), 750*time.Millisecond)
	stopCheck := context.AfterFunc(ctx, finish)
	defer stopCheck()

	allowed := s.MobileWaitAllowed != nil && s.MobileWaitAllowed(check)
	finish()
	if ctx.Err() != nil || dialog.Context().Err() != nil {
		return
	}
	if !allowed || !s.waitingMobile.CompareAndSwap(false, true) {
		_ = dialog.Respond(486, "Busy Here", nil)
		return
	}
	defer s.waitingMobile.Store(false)
	timeout := time.NewTimer(time.Until(deadline))
	defer timeout.Stop()
	select {
	case <-ctx.Done():
	case <-dialog.Context().Done():
	case <-timeout.C:
		_ = dialog.Respond(480, "Temporarily Unavailable", nil)
	}
}

func (s *SIP) allowedSDP(body []byte) bool {
	var description sdp.SessionDescription
	if len(body) == 0 || len(body) > 24<<10 || description.Unmarshal(body) != nil || len(description.MediaDescriptions) != 1 {
		return false
	}
	audio := description.MediaDescriptions[0]
	if audio.MediaName.Media != "audio" || strings.Join(audio.MediaName.Protos, "/") != "RTP/SAVP" ||
		audio.MediaName.Port.Value <= 0 || audio.MediaName.Port.Value >= 65535 {
		return false
	}
	if _, ok := audio.Attribute("crypto"); !ok {
		return false
	}
	address := description.ConnectionInformation
	if audio.ConnectionInformation != nil {
		if address != nil && address.Address != nil && audio.ConnectionInformation.Address != nil &&
			address.Address.Address != audio.ConnectionInformation.Address.Address {
			return false
		}
		address = audio.ConnectionInformation
	}
	if address == nil || address.Address == nil || address.NetworkType != "IN" || address.AddressType != "IP4" {
		return false
	}
	ip, err := netip.ParseAddr(address.Address.Address)
	return err == nil && s.allowedSource(ip.Unmap())
}

func (s *SIP) allowedSource(addr netip.Addr) bool {
	for _, source := range s.sources {
		if source.Contains(addr) {
			return true
		}
	}
	return false
}

type acceptedSIP struct {
	leg AudioLeg
	err error
}
type sipDialog interface {
	Hangup(context.Context) error
	Close() error
}

type sipLeg struct {
	io.Reader
	io.Writer
	dialog sipDialog
	once   sync.Once
	done   chan struct{}
}

func newSIPLeg(media *diago.DialogMedia, dialog sipDialog) (*sipLeg, error) {
	reader, err := media.AudioReader()
	if err != nil {
		_ = dialog.Close()
		return nil, err
	}
	writer, err := media.AudioWriter()
	if err != nil {
		_ = dialog.Close()
		return nil, err
	}
	return &sipLeg{Reader: reader, Writer: writer, dialog: dialog, done: make(chan struct{})}, nil
}

func (l *sipLeg) Close() error {
	l.once.Do(func() {
		defer close(l.done)
		ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = l.dialog.Hangup(ctx)
		_ = l.dialog.Close()
	})
	return nil
}

// Diago can dereference a nil response after a TLS flow is lost.
func protectRegistration(ctx context.Context, operation func(context.Context) error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			if runtimeError, ok := value.(runtime.Error); !ok || runtimeError.Error() != "runtime error: invalid memory address or nil pointer dereference" {
				panic(value)
			}
			err = errors.New("registration response unavailable")
		}
	}()
	return operation(ctx)
}
