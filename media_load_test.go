package voice

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	sipmedia "github.com/emiago/diago/media"
)

// Local-only, one independent Pion, diago SRTP and browser peer pair per
// channel. Compare every PCMA frame against the per-channel marker.
type mediaLoad struct {
	mu                   sync.Mutex
	frames, active, peak int
	latencies            []time.Duration
}

func (l *mediaLoad) enter() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active++
	l.peak = max(l.active, l.peak)
}
func (l *mediaLoad) leave() { l.mu.Lock(); defer l.mu.Unlock(); l.active-- }
func (l *mediaLoad) record(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.latencies = append(l.latencies, d)
}

func TestLocalTwentySRTP(t *testing.T) {
	raw := os.Getenv("VOICE_LOAD_FRAMES")
	if raw == "" {
		t.Skip("opt in via VOICE_LOAD_FRAMES and -parallel 20")
	}
	frames, err := strconv.Atoi(raw)
	if err != nil || frames < 50 || frames > 90000 {
		t.Fatal("expected 50..90000 frames")
	}
	// Allocate isolated consecutive loopback RTP/RTCP pairs, outside the
	// local test host's ephemeral range. Do not mix SIP media with browser
	// ICE port allocation. A pair is needed for each side of each channel.
	oldStart, oldEnd := sipmedia.RTPPortStart, sipmedia.RTPPortEnd
	sipmedia.RTPPortStart, sipmedia.RTPPortEnd = 32100, 32299
	defer func() { sipmedia.RTPPortStart, sipmedia.RTPPortEnd = oldStart, oldEnd }()
	load := &mediaLoad{frames: frames}
	t.Run("channels", func(t *testing.T) {
		for i := range 20 {
			t.Run(fmt.Sprintf("channel%02d", i), func(t *testing.T) { t.Parallel(); checkSIPWebRTCBidirectionalPCMA(t, 1, byte(i+1), load) })
		}
	})
	if load.active != 0 || load.peak != 20 || len(load.latencies) != 20 {
		t.Fatalf("active=%d peak=%d answers=%d", load.active, load.peak, len(load.latencies))
	}
	sort.Slice(load.latencies, func(i, j int) bool { return load.latencies[i] < load.latencies[j] })
	t.Logf("peak=%d target frames each way=%d SDP to first PCMA p95=%s", load.peak, frames*20, load.latencies[18])
	if load.latencies[18] >= time.Second {
		t.Fatal("media latency over budget")
	}
}

// TestLocalMediaCleanup executes the same peer lifecycle repeatedly in a
// single process. Count descriptors on both Linux and macOS where available.
func TestLocalMediaCleanup(t *testing.T) {
	if os.Getenv("VOICE_CLEANUP_CYCLES") != "100" {
		t.Skip("opt in via VOICE_CLEANUP_CYCLES=100")
	}
	count := func() (int, int) {
		files, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(files), runtime.NumGoroutine()
	}
	checkSIPWebRTCBidirectionalPCMA(t, 1, 1, nil)
	time.Sleep(500 * time.Millisecond)
	f0, g0 := count()
	for i := range 100 {
		checkSIPWebRTCBidirectionalPCMA(t, 1, byte(1+i%20), nil)
	}
	deadline := time.Now().Add(40 * time.Second)
	for {
		runtime.GC()
		time.Sleep(250 * time.Millisecond)
		f1, g1 := count()
		if f1 <= f0 && g1 <= g0 {
			t.Logf("cycles=100 descriptors=%d→%d goroutines=%d→%d", f0, f1, g0, g1)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after teardown: descriptors=%d→%d goroutines=%d→%d", f0, f1, g0, g1)
		}
	}
}
