package voice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"
)

const apiPrefix = "/api/voice/"
const sessionCookie = "__Host-voice_session"

var phonePattern = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
var requestPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,80}$`)
var cookiePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{43}$`)

type Provider interface {
	Ready() bool
	Dial(context.Context, string) (AudioLeg, error)
}

type Incoming struct {
	// ProviderPair must be attested by the provider. The real SIP adapter never infers it.
	ProviderPair string
	Number       string
	Done         <-chan struct{}
	Accept       func(context.Context) (AudioLeg, error)
	Reject       func()
}

type SDP struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

type DialContext struct {
	Kind string `json:"kind"`
	ID   int64  `json:"id"`
}

func (d *DialContext) valid() bool {
	return d == nil || d.ID > 0 && d.ID <= 9007199254740991 && (d.Kind == "deals" || d.Kind == "companies" || d.Kind == "contacts")
}

type command struct {
	Context      *DialContext `json:"context,omitempty"`
	Capabilities []string     `json:"capabilities,omitempty"`
	Type         string       `json:"type"`
	RequestID    string       `json:"request_id"`
	CallID       string       `json:"call_id"`
	Number       string       `json:"number"`
	Offer        SDP          `json:"offer"`
}

type CallRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type CallMatch struct {
	Match   string   `json:"match"`
	Contact *CallRef `json:"contact,omitempty"`
	Company *CallRef `json:"company,omitempty"`
	Deal    *CallRef `json:"deal,omitempty"`
}

type callerMatching interface {
	MatchCaller(context.Context, string, string) CallMatch
}

type event struct {
	MobileAvailable bool   `json:"mobile_available,omitempty"`
	MobileCallID    string `json:"call_id,omitempty"`
	*CallMatch
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	State     string `json:"state,omitempty"`
	Direction string `json:"direction,omitempty"`
	Number    string `json:"number,omitempty"`
	Answer    *SDP   `json:"answer,omitempty"`
	Code      string `json:"code,omitempty"`
}

type Server struct {
	// Nil outside the closed-loop integration fixture.
	Handoff         MobileHandoff
	Diagnostics     FailureStore
	Origin          string
	AuthClient      *http.Client
	MediaAPI        *webrtc.API
	MediaAPIForPeer func(netip.Addr) (*webrtc.API, error)
	MediaAdmission  MediaAdmission
	Provider        Provider
	Coordination    Coordination
	OutboundAllowed func(string) bool

	mu         sync.Mutex
	connection bool
	ownerToken string
	inbox      chan Incoming
	recent     map[string]time.Time
	lastDial   time.Time
}

func (s *Server) ready() bool {
	return s.Coordination != nil && (s.MediaAPI != nil || (s.MediaAPIForPeer != nil && s.MediaAdmission != nil)) && s.Provider != nil && s.Provider.Ready()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method != "GET" || r.URL.RawQuery != "" {
		http.Error(w, "invalid request", 400)
		return
	}
	switch r.URL.Path {
	case "/__voice_diagnostics":
		s.writeStatus(w)
	case "/__voice_ready":
		if !s.ready() {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	case apiPrefix + "status", apiPrefix + "socket":
		cookies := r.CookiesNamed(sessionCookie)
		if len(cookies) != 1 || !cookiePattern.MatchString(cookies[0].Value) || !s.authorized(r.Context(), cookies[0].Value) {
			http.Error(w, "unauthenticated", 401)
			return
		}
		if r.URL.Path == apiPrefix+"status" {
			s.writeStatus(w)
			return
		}
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.Origin {
			http.Error(w, "forbidden", 403)
			return
		}
		if !s.ready() || !s.Coordination.BrowserMode(r.Context(), cookies[0].Value) {
			http.Error(w, "unavailable", 503)
			return
		}
		var peer netip.Addr
		if s.MediaAPIForPeer != nil {
			var err error
			peer, err = nginxPeer(r.Header)
			if err != nil {
				http.Error(w, "invalid media peer", 403)
				return
			}
		}
		s.socket(w, r, cookies[0].Value, peer)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) writeStatus(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	enabled := s.ready()
	var caps []string
	if enabled {
		caps = []string{"dial_context", "media"}
		if s.Handoff != nil {
			caps = append(caps, "mobile_route")
		}
	}
	_ = json.NewEncoder(w).Encode(struct {
		Capabilities []string `json:"capabilities,omitempty"`
		Enabled      bool     `json:"enabled"`
		LastFailure  *Failure `json:"last_failure,omitempty"`
	}{caps, enabled, s.Diagnostics.Last()})
}

func (s *Server) authorized(ctx context.Context, token string) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://local/session/check", nil)
	if err != nil || s.AuthClient == nil {
		return false
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	response, err := s.AuthClient.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == 204
}

// OfferIncoming is called by the SIP adapter after identifying an inbound provider leg.
func (s *Server) OfferIncoming(incoming Incoming) bool {
	s.mu.Lock()
	token, inbox := s.ownerToken, s.inbox
	s.mu.Unlock()
	if token == "" || inbox == nil || !phonePattern.MatchString(incoming.Number) || s.Coordination == nil {
		return false
	}
	select {
	case <-incoming.Done:
		return false
	default:
	}
	ctx, stop := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer stop()
	if !s.Coordination.BrowserMode(ctx, token) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-incoming.Done:
		return false
	default:
	}
	if s.ownerToken != token || s.inbox != inbox {
		return false
	}
	select {
	case inbox <- incoming:
		return true
	default:
		return false
	}
}

func (s *Server) claimDial(id, number string) bool {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for prior, seen := range s.recent {
		if now.Sub(seen) > 15*time.Minute {
			delete(s.recent, prior)
		}
	}
	if _, duplicate := s.recent[id]; duplicate || now.Sub(s.lastDial) < 2*time.Second || len(s.recent) >= 128 ||
		!requestPattern.MatchString(id) || !phonePattern.MatchString(number) || s.OutboundAllowed == nil || !s.OutboundAllowed(number) {
		return false
	}
	if s.recent == nil {
		s.recent = make(map[string]time.Time)
	}
	s.recent[id] = now
	s.lastDial = now
	return true
}

type call struct {
	transferring bool
	media        bool
	event
	stop     context.CancelFunc
	incoming *Incoming
}

type result struct {
	media  string
	id     string
	answer *SDP
	err    error
}

func (s *Server) socket(w http.ResponseWriter, r *http.Request, token string, peer netip.Addr) {
	// Exact Origin was already verified before upgrading.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(28 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	write := func(value event) error {
		deadline, done := context.WithTimeout(ctx, 2*time.Second)
		defer done()
		return wsjson.Write(deadline, ws, value)
	}
	s.mu.Lock()
	if s.connection {
		s.mu.Unlock()
		_ = write(event{Type: "error", Code: "active_elsewhere"})
		_ = ws.Close(4409, "active_elsewhere")
		return
	}
	inbox := make(chan Incoming, 1)
	s.connection, s.inbox, s.ownerToken = true, inbox, token
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.connection, s.inbox, s.ownerToken = false, nil, ""
		s.mu.Unlock()
		select {
		case pending := <-inbox:
			pending.Reject()
		default:
		}
	}()
	commands := make(chan command)
	go func() {
		defer close(commands)
		for {
			var msg command
			if wsjson.Read(ctx, ws, &msg) != nil {
				return
			}
			select {
			case commands <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	recheck := time.NewTicker(time.Second)
	defer recheck.Stop()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	results := make(chan result)
	var active *call
	end := func(state string) error {
		if active == nil {
			return nil
		}
		if active.stop != nil {
			active.stop()
		}
		if active.incoming != nil && !active.transferring {
			active.incoming.Reject()
		}
		if active.media && active.State == "connected" {
			if err := write(event{Type: "media", ID: active.ID, State: "stopped"}); err != nil {
				return err
			}
		}
		update := active.event
		active = nil
		update.State = state
		return write(update)
	}
	defer func() {
		if active != nil {
			if active.stop != nil {
				active.stop()
			}
			if active.incoming != nil && !active.transferring {
				active.incoming.Reject()
			}
		}
	}()
	for {
		var incomingDone <-chan struct{}
		if active != nil && active.incoming != nil {
			incomingDone = active.incoming.Done
		}
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			ping, stop := context.WithTimeout(ctx, 2*time.Second)
			err := ws.Ping(ping)
			stop()
			if err != nil {
				return
			}
		case <-recheck.C:
			if !s.authorized(ctx, token) {
				_ = end("ended")
				_ = ws.Close(4401, "revoked")
				return
			}
			if active != nil && active.incoming != nil && !s.Coordination.BrowserMode(ctx, token) {
				if end("ended") != nil {
					return
				}
			}
		case <-incomingDone:
			if end("ended") != nil {
				return
			}
		case pending := <-inbox:
			if active != nil || !s.authorized(ctx, token) || !s.Coordination.BrowserMode(ctx, token) {
				pending.Reject()
				continue
			}
			matched := CallMatch{Match: "unknown"}
			if matcher, ok := s.Coordination.(callerMatching); ok {
				matching, stop := context.WithTimeout(ctx, 750*time.Millisecond)
				matched = matcher.MatchCaller(matching, token, pending.Number)
				stop()
			}
			available := false
			if s.Handoff != nil && pending.ProviderPair != "" && pending.Done != nil {
				probe, stop := context.WithTimeout(ctx, 750*time.Millisecond)
				available = s.Handoff.Available(probe, token, pending.ProviderPair, pending.Number)
				stop()
			}
			select {
			case <-pending.Done:
				continue
			default:
			}
			active = &call{event: event{MobileAvailable: available, Type: "call", ID: callID(), State: "ringing", Direction: "inbound", Number: pending.Number, CallMatch: &matched}, incoming: &pending}
			if write(active.event) != nil {
				return
			}
		case update := <-results:
			if active == nil || active.ID != update.id {
				continue
			}
			if update.media != "" {
				if active.media && active.State == "connected" && write(event{Type: "media", ID: update.id, State: update.media}) != nil {
					return
				}
				continue
			}
			if update.answer == nil {
				state := "ended"
				if update.err != nil && active.State != "connected" {
					state = "failed"
				}
				if end(state) != nil {
					return
				}
				continue
			}
			active.State = "connected"
			response := active.event
			response.Answer = update.answer
			if write(response) != nil {
				return
			}
			if active.media && write(event{Type: "media", ID: active.ID, State: "checking"}) != nil {
				return
			}
		case msg, open := <-commands:
			if !open {
				return
			}
			if !s.authorized(ctx, token) {
				_ = end("ended")
				_ = ws.Close(4401, "revoked")
				return
			}
			wantMedia := len(msg.Capabilities) == 1 && msg.Capabilities[0] == "media"
			if active != nil && active.transferring {
				// A provider CANCEL or the INVITE deadline owns completion, even if the client disconnects.
				if write(event{Type: "error", Code: "handoff_reserved"}) != nil {
					return
				}
				continue
			}
			switch msg.Type {
			case "mobile":
				if !active.canTransfer(msg) || !s.Coordination.BrowserMode(ctx, token) {
					if write(event{Type: "mobile_denied", MobileCallID: msg.CallID}) != nil {
						return
					}
					continue
				}
				// This socket loop is the only writer of active. Lock out SIP answer/decline before the first network write.
				active.transferring = true
				active.MobileAvailable = false
				if write(event{Type: "mobile_pending", MobileCallID: active.ID}) != nil {
					return
				}
				outcome := "mobile_denied"
				select {
				case <-active.incoming.Done:
				default:
					timeout, stop := context.WithTimeout(ctx, 4*time.Second)
					outcome = s.Handoff.Route(timeout, token, active.incoming.ProviderPair, active.Number, msg.RequestID)
					stop()
				}
				if write(event{Type: outcome, MobileCallID: active.ID}) != nil {
					return
				}
			case "dial":
				if active != nil || !msg.Context.valid() || !validOffer(msg.Offer) || !s.claimDial(msg.RequestID, msg.Number) {
					if write(event{Type: "error", RequestID: msg.RequestID, Code: "dial_denied"}) != nil {
						return
					}
					continue
				}
				active = &call{event: event{Type: "call", ID: callID(), RequestID: msg.RequestID, State: "dialing", Direction: "outbound", Number: msg.Number}}
				if write(active.event) != nil {
					return
				}
				active.media = wantMedia
				active.stop = s.establish(ctx, results, peer, token, active.ID, msg, func(ctx context.Context) (AudioLeg, error) { return s.Provider.Dial(ctx, msg.Number) }, nil)
			case "answer":
				if msg.Context != nil || active == nil || active.ID != msg.CallID || active.incoming == nil || !validOffer(msg.Offer) {
					if write(event{Type: "error", Code: "answer_denied"}) != nil {
						return
					}
					continue
				}
				active.MobileAvailable = false
				incoming := active.incoming
				active.incoming = nil
				active.media = wantMedia
				active.stop = s.establish(ctx, results, peer, token, active.ID, command{Offer: msg.Offer}, func(ctx context.Context) (AudioLeg, error) {
					leg, err := incoming.Accept(ctx)
					if err != nil {
						incoming.Reject()
					}
					return leg, err
				}, incoming.Reject)
			case "hangup":
				if active != nil && active.ID == msg.CallID && end("ended") != nil {
					return
				}
			default:
				if write(event{Type: "error", Code: "invalid_command"}) != nil {
					return
				}
			}
		}
	}
}

func validOffer(sdp SDP) bool {
	return sdp.Type == "offer" && len(sdp.SDP) > 0 && len(sdp.SDP) <= 24<<10
}

func callID() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

func (s *Server) establish(ctx context.Context, results chan<- result, peer netip.Addr, token, id string, msg command, connect func(context.Context) (AudioLeg, error), reject func()) context.CancelFunc {
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	publish := func(event result) {
		select {
		case results <- event:
		case <-ctx.Done():
		}
	}
	go func() {
		defer cancel()
		accepted := false
		defer func() {
			if !accepted && reject != nil {
				reject()
			}
		}()
		if err := s.lease(callCtx, token, "acquire", id, msg.Number, msg.RequestID, msg.Context); err != nil {
			publish(result{id: id, err: err})
			return
		}
		defer func() { cancel(); _ = s.lease(context.Background(), token, "release", id, "", "", nil) }()
		api := s.MediaAPI
		if s.MediaAPIForPeer != nil {
			var err error
			msg.Offer.SDP, err = reflexiveOffer(msg.Offer.SDP)
			if err != nil {
				publish(result{id: id, err: err})
				return
			}
			api, err = s.MediaAPIForPeer(peer)
			if err != nil {
				publish(result{id: id, err: err})
				return
			}
			if err = s.MediaAdmission.Grant(callCtx, id, peer); err != nil {
				publish(result{id: id, err: err})
				return
			}
			defer s.MediaAdmission.Revoke(context.Background(), id, peer)
		}

		go func() {
			refresh := time.NewTicker(4 * time.Second)
			defer refresh.Stop()
			for {
				select {
				case <-callCtx.Done():
					return
				case <-refresh.C:
					if s.lease(callCtx, token, "renew", id, "", "", nil) != nil ||
						(s.MediaAdmission != nil && s.MediaAdmission.Refresh(callCtx, id, peer) != nil) {
						cancel()
						return
					}
				}
			}
		}()
		setup, stop := context.WithTimeout(callCtx, 25*time.Second)
		defer stop()
		bridge, err := NewMediaBridge(api)
		if err != nil {
			publish(result{id: id, err: err})
			return
		}
		defer bridge.Close()
		answer, err := bridge.Answer(setup, msg.Offer.SDP)
		if err != nil {
			publish(result{id: id, err: err})
			return
		}
		leg, err := connect(setup)
		if err != nil {
			publish(result{id: id, err: err})
			return
		}
		if leg == nil {
			publish(result{id: id, err: errors.New("missing audio leg")})
			return
		}
		accepted = true
		publish(result{id: id, answer: &SDP{Type: "answer", SDP: answer.SDP}})
		stop()
		err = bridge.waitConnected(callCtx)
		if err == nil {
			bridge.notify = func(state string) {
				select {
				case results <- result{id: id, media: state}:
				case <-callCtx.Done():
				}
			}
			err = bridge.Run(callCtx, leg)
		} else {
			_ = leg.Close()
		}
		select {
		case results <- result{id: id, err: err}:
		case <-ctx.Done():
		}
	}()
	return cancel
}
