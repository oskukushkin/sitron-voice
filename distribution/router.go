// Package distribution owns the in-memory state of one tenant. The caller
// authenticates managers, supplies verified group membership and drains
// returned events after the lock is released. No SIP or external I/O here.
package distribution

import (
	"errors"
	"sort"
	"sync"
	"time"
)

type Mode string

const (
	Queue Mode = "queue"
	First Mode = "first"
)

var ErrConflict = errors.New("stale or conflicting operation")
var ErrInvalid = errors.New("invalid request")
var ErrFull = errors.New("queue full")

type Presence struct {
	Manager, Group, Device string
	Paused                 bool
	// Mobile is eligible only when its server-side route has been verified.
	Routed bool
}

type Request struct {
	Call, Group, Responsible string
	Mode                     Mode
	Window                   time.Duration
}

// Each offer is scoped to the call, manager and monotonically increasing
// revision. Manager comes from an authenticated session, never user input.
type Ticket struct {
	Call     string `json:"call"`
	Manager  string `json:"manager,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
}

type Event struct {
	Ticket
	Kind   string    `json:"kind"`
	Device string    `json:"device,omitempty"`
	Until  time.Time `json:"until,omitzero"`
}

type State struct {
	Calls    map[string]string `json:"calls"`
	Managers map[string]string `json:"managers"`
	Offers   []Event           `json:"offers,omitempty"`
}

type agent struct {
	Presence
	seen, idle, wrap time.Time
	call             string
}

type entry struct {
	Request
	until     time.Time
	offers    map[string]Event
	skipped   map[string]bool
	priority  bool
	owner     Ticket
	accepted  string
	connected bool
}

type Router struct {
	mu       sync.Mutex
	now      func() time.Time
	limit    int
	managers map[string]*agent
	calls    map[string]*entry
	queue    []*entry
	revision uint64
	// Bounded retry window. Upstream must never recycle call identifiers.
	ended map[string]time.Time
}

func New(limit int, clock func() time.Time) *Router {
	if limit < 1 || limit > 1024 {
		panic("invalid channel limit")
	}
	if clock == nil {
		clock = time.Now
	}
	return &Router{limit: limit, now: clock, managers: map[string]*agent{}, calls: map[string]*entry{}, ended: map[string]time.Time{}}
}

func (a *agent) eligible(now time.Time) bool {
	return now.Sub(a.seen) < 15*time.Second && !a.Paused && !now.Before(a.wrap) && (a.Device == "browser" || a.Routed)
}

func (r *Router) status(a *agent, n time.Time) string {
	if c := r.calls[a.call]; c != nil {
		if c.owner.Manager == "" {
			return "offered"
		}
		if c.connected {
			return "busy"
		}
		return "connecting"
	}
	switch {
	case n.Sub(a.seen) >= 15*time.Second:
		return "offline"
	case a.Paused || (a.Device == "mobile" && !a.Routed):
		return "paused"
	case n.Before(a.wrap):
		return "wrap_up"
	}
	return "available"
}

func (r *Router) withdraw(c *entry, id string, events *[]Event) {
	e := c.offers[id]
	delete(c.offers, id)
	r.managers[id].call = ""
	e.Kind = "withdrawn"
	*events = append(*events, e)
}

// Return withdrawals in issue order so the simulator is reproducible.
func (c *entry) orderedOffers() []string {
	ids := make([]string, 0, len(c.offers))
	for id := range c.offers {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return c.offers[ids[i]].Revision < c.offers[ids[j]].Revision })
	return ids
}

func (r *Router) finish(c *entry, kind string, n time.Time, events *[]Event) {
	for _, id := range c.orderedOffers() {
		r.withdraw(c, id, events)
	}
	if a := r.managers[c.owner.Manager]; a != nil {
		a.call = ""
		a.idle = n
		if c.connected {
			a.wrap = n.Add(5 * time.Second)
		}
	}
	delete(r.calls, c.Call)
	r.ended[c.Call] = n.Add(time.Hour)
	*events = append(*events, Event{Kind: kind, Ticket: Ticket{Call: c.Call, Manager: c.owner.Manager, Revision: c.owner.Revision}})
}

func (r *Router) expire(n time.Time, out *[]Event) {
	for id, t := range r.ended {
		if !n.Before(t) {
			delete(r.ended, id)
		}
	}
	for _, c := range r.queue {
		if c.owner.Manager != "" {
			continue
		} // release requires confirmed end or failed setup
		if !n.Before(c.until) {
			r.finish(c, "expired", n, out)
			continue
		}
		for _, id := range c.orderedOffers() {
			e := c.offers[id]
			a := r.managers[id]
			if !n.Before(e.Until) {
				c.skipped[id] = true
			}
			if !n.Before(e.Until) || !a.eligible(n) || a.Group != c.Group || a.Device != e.Device {
				r.withdraw(c, id, out)
			}
		}
	}
}

func (r *Router) assign(n time.Time, out *[]Event) {
	kept := r.queue[:0]
	slots := r.limit
	for _, c := range r.queue {
		if r.calls[c.Call] != c {
			continue
		}
		kept = append(kept, c)
		if c.owner.Manager != "" || len(c.offers) > 0 {
			slots--
		}
	}
	clear(r.queue[len(kept):])
	r.queue = kept
	for _, c := range r.queue {
		if c.owner.Manager != "" || (len(c.offers) > 0 && (c.priority || c.Mode == Queue)) || (slots <= 0 && len(c.offers) == 0) {
			continue
		}
		var ready []*agent
		for _, a := range r.managers {
			if a.call == "" && a.Group == c.Group && !c.skipped[a.Manager] && a.eligible(n) {
				ready = append(ready, a)
			}
		}
		sort.Slice(ready, func(i, j int) bool {
			x, y := ready[i], ready[j]
			if i == j {
				return false
			}
			if x.Manager == c.Responsible {
				return true
			}
			if y.Manager == c.Responsible {
				return false
			}
			if x.idle.Equal(y.idle) {
				return x.Manager < y.Manager
			}
			return x.idle.Before(y.idle)
		})
		if len(ready) == 0 {
			continue
		}
		if len(c.offers) == 0 {
			slots--
		}
		// An unavailable responsible manager never preempts outstanding offers.
		c.priority = len(c.offers) == 0 && ready[0].Manager == c.Responsible
		ttl := 6 * time.Second
		if c.priority {
			ttl = 8 * time.Second
		}
		if c.Mode == First && !c.priority {
			ttl = c.until.Sub(n)
		} else {
			ready = ready[:1]
		}
		for _, a := range ready {
			a.call = c.Call
			r.revision++
			e := Event{Ticket: Ticket{c.Call, a.Manager, r.revision}, Device: a.Device, Kind: "offer", Until: n.Add(ttl)}
			if e.Until.After(c.until) {
				e.Until = c.until
			}
			c.offers[a.Manager] = e
			*out = append(*out, e)
		}
	}
}

// All operations return pending expirations and offers, even on conflict.
// Callers must dispatch these events once, outside the router mutex.
func (r *Router) mutate(f func(time.Time, *[]Event) error) ([]Event, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	n := r.now()
	r.expire(n, &out)
	err := f(n, &out)
	r.assign(n, &out)
	return out, err
}

func (r *Router) Presence(p Presence) ([]Event, error) {
	return r.mutate(func(n time.Time, out *[]Event) error {
		if p.Manager == "" || p.Group == "" || (p.Device != "browser" && p.Device != "mobile") {
			return ErrInvalid
		}
		a := r.managers[p.Manager]
		if a == nil {
			if len(r.managers) >= 4096 {
				return ErrFull
			}
			a = &agent{idle: n}
			r.managers[p.Manager] = a
		}
		if c := r.calls[a.call]; c != nil && c.owner.Manager == "" && (p.Group != a.Group || p.Device != a.Device || p.Paused || (p.Device == "mobile" && !p.Routed)) {
			r.withdraw(c, p.Manager, out)
		}
		if !a.eligible(n) || a.Group != p.Group {
			a.idle = n
		}
		a.Presence = p
		a.seen = n
		return nil
	})
}

func (r *Router) Offer(req Request) ([]Event, error) {
	return r.mutate(func(n time.Time, _ *[]Event) error {
		if req.Call == "" || req.Group == "" || (req.Mode != First && req.Mode != Queue) || req.Window <= 2*time.Second {
			return ErrInvalid
		}
		if c := r.calls[req.Call]; c != nil {
			if c.Request == req {
				return nil
			}
			return ErrConflict
		}
		if _, exists := r.ended[req.Call]; exists {
			return ErrConflict
		}
		if len(r.calls) >= r.limit+512 || len(r.ended) >= 16384 {
			return ErrFull
		}
		ttl := min(25*time.Second, req.Window-2*time.Second)
		c := &entry{Request: req, until: n.Add(ttl), offers: map[string]Event{}, skipped: map[string]bool{}}
		r.calls[req.Call] = c
		r.queue = append(r.queue, c)
		return nil
	})
}

func (r *Router) Accept(t Ticket, request string) ([]Event, error) {
	return r.mutate(func(n time.Time, out *[]Event) error {
		c := r.calls[t.Call]
		if request == "" || t.Manager == "" || t.Revision == 0 {
			return ErrInvalid
		}
		if c == nil {
			return ErrConflict
		}
		// An acknowledged accept cannot trigger a second leg.
		if c.owner == t && c.accepted == request {
			return nil
		}
		if c.offers[t.Manager].Ticket != t {
			return ErrConflict
		}
		e := c.offers[t.Manager]
		delete(c.offers, t.Manager)
		for _, id := range c.orderedOffers() {
			r.withdraw(c, id, out)
		}
		c.owner = t
		c.accepted = request
		e.Kind = "assigned"
		*out = append(*out, e)
		return nil
	})
}

func (r *Router) Decline(t Ticket) ([]Event, error) {
	return r.mutate(func(_ time.Time, out *[]Event) error {
		c := r.calls[t.Call]
		if c == nil || t.Revision == 0 || c.offers[t.Manager].Ticket != t {
			return ErrConflict
		}
		c.skipped[t.Manager] = true
		r.withdraw(c, t.Manager, out)
		return nil
	})
}

// Connected and SetupFailed are authoritative transport acknowledgements.
// An uncertain setup stays reserved until the transport confirms termination.
func (r *Router) Connected(t Ticket) ([]Event, error) {
	return r.mutate(func(_ time.Time, out *[]Event) error {
		c := r.calls[t.Call]
		if c == nil || t.Revision == 0 || t != c.owner {
			return ErrConflict
		}
		if !c.connected {
			c.connected = true
			*out = append(*out, Event{Ticket: t, Kind: "connected"})
		}
		return nil
	})
}

func (r *Router) SetupFailed(t Ticket) ([]Event, error) {
	return r.mutate(func(n time.Time, out *[]Event) error {
		c := r.calls[t.Call]
		if c == nil || t.Revision == 0 || t != c.owner || c.connected {
			return ErrConflict
		}
		r.managers[t.Manager].call = ""
		c.skipped[t.Manager] = true
		c.owner = Ticket{}
		c.accepted = ""
		*out = append(*out, Event{Ticket: t, Kind: "released"})
		if !n.Before(c.until) {
			r.finish(c, "expired", n, out)
		}
		return nil
	})
}

func (r *Router) Cancel(id string) ([]Event, error) {
	return r.mutate(func(n time.Time, out *[]Event) error {
		if c := r.calls[id]; c != nil {
			if c.owner.Manager != "" {
				return ErrConflict
			}
			r.finish(c, "cancelled", n, out)
		}
		return nil
	})
}

func (r *Router) End(t Ticket) ([]Event, error) {
	return r.mutate(func(n time.Time, out *[]Event) error {
		c := r.calls[t.Call]
		if c == nil {
			if _, ok := r.ended[t.Call]; ok {
				return nil
			}
			return ErrConflict
		}
		if t.Revision == 0 || t != c.owner {
			return ErrConflict
		}
		r.finish(c, "ended", n, out)
		return nil
	})
}

func (r *Router) Tick() []Event {
	result, _ := r.mutate(func(time.Time, *[]Event) error { return nil })
	return result
}

// Snapshot is read-only. Drive Tick periodically even when idle.
func (r *Router) Snapshot() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := State{Calls: map[string]string{}, Managers: map[string]string{}}
	n := r.now()
	for id, a := range r.managers {
		v.Managers[id] = r.status(a, n)
	}
	for id, c := range r.calls {
		state := "queued"
		if c.connected {
			state = "connected"
		} else if c.owner.Manager != "" {
			state = "connecting"
		} else if len(c.offers) > 0 {
			state = "offered"
		}
		v.Calls[id] = state
		for _, e := range c.offers {
			v.Offers = append(v.Offers, e)
		}
	}
	sort.Slice(v.Offers, func(i, j int) bool { return v.Offers[i].Revision < v.Offers[j].Revision })
	return v
}
