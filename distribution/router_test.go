package distribution

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func fixture(t *testing.T, limit int, ids ...string) (*Router, func(int) []Event) {
	n := time.Unix(1000, 0)
	r := New(limit, func() time.Time { return n })
	for _, id := range ids {
		if _, err := r.Presence(Presence{Manager: id, Device: "browser", Group: "sales"}); err != nil {
			t.Fatal(err)
		}
	}
	return r, func(sec int) []Event { n = n.Add(time.Duration(sec) * time.Second); return r.Tick() }
}
func req(call string, mode Mode) Request {
	return Request{Call: call, Mode: mode, Group: "sales", Window: 27 * time.Second}
}
func one(t *testing.T, r *Router, id string) Ticket {
	t.Helper()
	v := r.Snapshot()
	if len(v.Offers) != 1 || v.Offers[0].Manager != id {
		t.Fatalf("expected just %s, have %v", id, v)
	}
	return v.Offers[0].Ticket
}
func TestPriorityTimeoutAndDecline(t *testing.T) {
	r, step := fixture(t, 1, "a", "b", "z")
	q := req("1", Queue)
	q.Responsible = "z"
	r.Offer(q)
	z := one(t, r, "z")
	step(7)
	if z != one(t, r, "z") {
		t.Fatal("priority lost")
	}
	step(1)
	a := one(t, r, "a")
	if _, err := r.Accept(z, "late"); err != ErrConflict {
		t.Fatal(err)
	}
	r.Decline(a)
	b := one(t, r, "b")
	r.Accept(b, "take")
	if ev, err := r.Accept(b, "take"); len(ev) != 0 || err != nil {
		t.Fatal("non-idempotent")
	}
	if _, err := r.Accept(b, "other"); err != ErrConflict {
		t.Fatal(err)
	}
	if _, err := r.Cancel("1"); err != ErrConflict {
		t.Fatal("cancel released assigned call")
	}
	r.Connected(b)
	step(28)
	if r.Snapshot().Managers["b"] != "busy" {
		t.Fatal("heartbeat freed busy manager")
	}
	r.End(b)
	r.End(b)
	if _, err := r.Offer(q); err != ErrConflict {
		t.Fatal("replay")
	}
}
func TestMobileAndUncertainSetup(t *testing.T) {
	r, step := fixture(t, 1)
	mk := func(id, group string, routed bool) Presence {
		return Presence{Manager: id, Group: group, Device: "mobile", Routed: routed}
	}
	r.Presence(mk("a", "sales", false))
	r.Presence(mk("b", "other", true))
	r.Offer(req("1", First))
	if len(r.Snapshot().Offers) != 0 {
		t.Fatal("unauthorized group/device")
	}
	r.Presence(mk("a", "sales", true))
	a := one(t, r, "a")
	r.Accept(a, "mobile")
	r.Presence(mk("c", "sales", true))
	step(7)
	if len(r.Snapshot().Offers) != 0 {
		t.Fatal("unsafe fallback")
	}
	r.SetupFailed(a)
	c := one(t, r, "c")
	r.Accept(c, "next")
	r.Connected(c)
	if _, err := r.End(a); err != ErrConflict {
		t.Fatal("released new assignment")
	}
	if _, err := r.SetupFailed(c); err != ErrConflict {
		t.Fatal("late failure")
	}
	r.End(c)
	if r.Snapshot().Managers["c"] != "wrap_up" {
		t.Fatal("wrap missing")
	}
	step(5)
	if r.Snapshot().Managers["c"] != "available" {
		t.Fatal("wrap never ended")
	}
}
func TestFirstRevocationAndDeadlines(t *testing.T) {
	r, step := fixture(t, 1, "a", "b")
	q := req("1", First)
	q.Window = 12 * time.Second
	r.Offer(q)
	r.Presence(Presence{Manager: "a", Device: "browser", Group: "sales", Paused: true})
	b := one(t, r, "b")
	step(10)
	if _, err := r.Accept(b, "late"); err != ErrConflict {
		t.Fatal("accepted after operator deadline")
	}
	r.Offer(req("2", First))
	step(5)
	if r.Snapshot().Managers["b"] != "offline" || len(r.Snapshot().Offers) != 0 {
		t.Fatal("stale heartbeat")
	}
	r.Cancel("2")
	if len(r.Snapshot().Calls) != 0 {
		t.Fatal("cancel")
	}
}
func TestConcurrentFirstAccept(t *testing.T) {
	r, _ := fixture(t, 1, "a", "b")
	for i := range 1000 {
		for _, id := range []string{"a", "b"} {
			r.Presence(Presence{Manager: id, Device: "browser", Group: "sales"})
		}
		ev, err := r.Offer(req(fmt.Sprint(i), First))
		if err != nil || len(ev) != 2 {
			t.Fatal(i, err, ev)
		}
		win := make(chan Ticket, 2)
		var wg sync.WaitGroup
		for _, e := range ev {
			wg.Add(1)
			go func() {
				defer wg.Done()
				events, err := r.Accept(e.Ticket, "accept")
				if err == nil {
					for _, d := range events {
						if d.Kind == "assigned" {
							win <- d.Ticket
						}
					}
				} else if err != ErrConflict {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if len(win) != 1 {
			t.Fatalf("%d winners", len(win))
		}
		r.End(<-win)
	}
}
func TestCancelAcceptRace(t *testing.T) {
	for range 100 {
		r, _ := fixture(t, 1, "a")
		r.Offer(req("1", Queue))
		a := one(t, r, "a")
		result := make(chan error, 2)
		go func() { _, e := r.Cancel("1"); result <- e }()
		go func() { _, e := r.Accept(a, "one"); result <- e }()
		if (<-result == nil) == (<-result == nil) {
			t.Fatal("race")
		}
		r.End(a)
		if len(r.Snapshot().Calls) > 0 {
			t.Fatal("leak")
		}
	}
}

func TestFirstReoffersOnlyAfterExplicitFailure(t *testing.T) {
	r, _ := fixture(t, 1, "a", "b", "c")
	e, _ := r.Offer(req("x", First))
	if len(e) != 3 {
		t.Fatal(e)
	}
	r.Decline(e[2].Ticket)
	r.Accept(e[0].Ticket, "first")
	if _, err := r.Accept(e[1].Ticket, "stale"); err != ErrConflict {
		t.Fatal("withdrawn offer still valid")
	}
	r.SetupFailed(e[0].Ticket)
	b := one(t, r, "b")
	if b.Revision <= e[2].Revision {
		t.Fatal("reused old revision")
	}
	if _, err := r.Accept(e[1].Ticket, "retry"); err != ErrConflict {
		t.Fatal("old offer won")
	}
	if _, err := r.Accept(b, "fresh"); err != nil {
		t.Fatal(err)
	}
	r.Connected(b)
	r.End(b)
}

func TestQueueWindowAndIdempotence(t *testing.T) {
	r, step := fixture(t, 1, "a", "b")
	q := req("1", Queue)
	r.Offer(q)
	a := one(t, r, "a")
	if e, err := r.Offer(q); err != nil || len(e) > 0 {
		t.Fatal("repeat extended offer")
	}
	if _, err := r.Offer(req("1", First)); err != ErrConflict {
		t.Fatal("mutated duplicate")
	}
	step(5)
	if one(t, r, "a") != a {
		t.Fatal("wrong timeout")
	}
	step(1)
	b := one(t, r, "b")
	if _, err := r.Accept(a, "stale"); err != ErrConflict {
		t.Fatal("timeout ignored")
	}
	r.Accept(b, "ok")
	step(20)
	r.SetupFailed(b)
	if len(r.Snapshot().Calls) != 0 {
		t.Fatal("late failure restarted expired call")
	}
}
