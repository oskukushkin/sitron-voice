package distribution

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

func TestTwentySlots(t *testing.T) {
	var durations []time.Duration
	for batch := range 5 {
		r, _ := fixture(t, 20)
		for n := range 40 {
			r.Presence(Presence{Manager: fmt.Sprintf("m%02d", n), Group: "sales", Device: "browser"})
		}
		var calls []Ticket
		for n := range 20 {
			start := time.Now()
			id := fmt.Sprintf("%d-%d", batch, n)
			e, err := r.Offer(req(id, Queue))
			if err != nil || len(e) != 1 {
				t.Fatal(err, e)
			}
			x := e[0].Ticket
			if _, err = r.Accept(x, id); err != nil {
				t.Fatal(err)
			}
			r.Connected(x)
			durations = append(durations, time.Since(start))
			calls = append(calls, x)
		}
		r.Offer(req("overflow", Queue))
		if r.Snapshot().Calls["overflow"] != "queued" {
			t.Fatal("capacity")
		}
		r.End(calls[0])
		if one(t, r, "m20").Call != "overflow" {
			t.Fatal("queue order")
		}
		r.Cancel("overflow")
		for _, x := range calls[1:] {
			r.End(x)
		}
		if len(r.Snapshot().Calls) != 0 {
			t.Fatal("leaks")
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	t.Logf("100 assignments p95=%s", durations[94])
	if durations[94] >= 50*time.Millisecond {
		t.Fatal("latency")
	}
}
