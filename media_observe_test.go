package voice

import (
	"fmt"
	"github.com/emiago/diago"
	"io"
)

// Inspect only metadata returned by the library after a successful read.
// Use modulo RTP counters. Each marker is one 20ms G.711 frame at 8 kHz.
type seqCheck struct {
	frames            int
	seq               uint16
	timestamp, source uint32
}

func (s *seqCheck) accept(seq uint16, timestamp, source uint32) error {
	if s.frames > 0 && (seq != s.seq+1 || timestamp != s.timestamp+frameSize || source != s.source) {
		return fmt.Errorf("RTP discontinuity at frame %d: seq delta=%d timestamp delta=%d stable source=%t", s.frames, seq-s.seq, timestamp-s.timestamp, source == s.source)
	}
	s.frames++
	s.seq, s.timestamp, s.source = seq, timestamp, source
	return nil
}

type observedReader struct {
	io.Reader
	dialog *diago.DialogMedia
	check  seqCheck
}

func (r *observedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil {
		return 0, fmt.Errorf("read failed after %d authenticated frames: %w", r.check.frames, err)
	}
	m := r.dialog.MediaSession()
	if m.ReadRTPFromAddr == nil || m.ReadRTPFromAddr.String() != m.Raddr.String() || !m.Raddr.IP.IsLoopback() {
		return 0, fmt.Errorf("unexpected RTP address at frame %d", r.check.frames)
	}
	h := r.dialog.RTPPacketReader.PacketHeader
	if n != frameSize || h.PayloadType != 8 {
		return 0, fmt.Errorf("unexpected frame size or payload type")
	}
	if err = r.check.accept(h.SequenceNumber, h.Timestamp, h.SSRC); err != nil {
		return 0, err
	}
	return n, nil
}
