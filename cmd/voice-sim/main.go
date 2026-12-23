// Command voice-sim is an offline JSONL harness for the distribution package.
// It never connects to a socket. The explicit virtual clock makes timeouts
// reproducible and independent of how fast a user types.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	d "github.com/oskukushkin/sitron-voice/distribution"
)

type command struct {
	d.Ticket
	Op          string `json:"op"`
	Device      string `json:"device"`
	Routed      bool   `json:"routed"`
	Paused      bool   `json:"paused"`
	Responsible string `json:"responsible"`
	Mode        d.Mode `json:"mode"`
	Seconds     int    `json:"seconds"`
	Request     string `json:"request"`
}
type response struct {
	Now    time.Time `json:"now"`
	Error  string    `json:"error,omitempty"`
	Events []d.Event `json:"events,omitempty"`
	State  d.State   `json:"state"`
}

var manager = regexp.MustCompile("^m[1-9][0-9]{0,2}$")
var call = regexp.MustCompile("^c[1-9][0-9]{0,5}$")
var request = regexp.MustCompile("^r[1-9][0-9]{0,5}$")

func execute(c command, r *d.Router, n *time.Time) ([]d.Event, error) {
	if (c.Manager != "" && !manager.MatchString(c.Manager)) || (c.Responsible != "" && !manager.MatchString(c.Responsible)) || (c.Call != "" && !call.MatchString(c.Call)) || (c.Request != "" && !request.MatchString(c.Request)) {
		return nil, d.ErrInvalid
	}
	switch c.Op {
	case "presence":
		return r.Presence(d.Presence{Manager: c.Manager, Group: "demo", Device: c.Device, Routed: c.Routed, Paused: c.Paused})
	case "offer":
		if c.Seconds < 0 || c.Seconds > 3600 {
			return nil, d.ErrInvalid
		}
		if c.Seconds == 0 {
			c.Seconds = 27
		}
		return r.Offer(d.Request{Call: c.Call, Group: "demo", Responsible: c.Responsible, Mode: c.Mode, Window: time.Duration(c.Seconds) * time.Second})
	case "tick":
		if c.Seconds < 0 || c.Seconds > 3600 {
			return nil, d.ErrInvalid
		}
		// Process intermediate deadlines, including missed heartbeats.
		var events []d.Event
		for range c.Seconds {
			*n = n.Add(time.Second)
			events = append(events, r.Tick()...)
		}
		return events, nil
	case "snapshot":
		return nil, nil
	case "cancel":
		if c.Call != "" {
			return r.Cancel(c.Call)
		}
	case "accept":
		return r.Accept(c.Ticket, c.Request)
	case "decline":
		return r.Decline(c.Ticket)
	case "connected":
		return r.Connected(c.Ticket)
	case "failed":
		return r.SetupFailed(c.Ticket)
	case "end":
		return r.End(c.Ticket)
	}
	return nil, d.ErrInvalid
}
func run(in io.Reader, out io.Writer) error {
	now := time.Unix(0, 0).UTC()
	r := d.New(20, func() time.Time { return now })
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 4096)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		dec.DisallowUnknownFields()
		var c command
		var res response
		if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
			res.Error = d.ErrInvalid.Error()
		} else {
			events, err := execute(c, r, &now)
			res.Events = events
			if err != nil {
				res.Error = err.Error()
			}
		}
		res.Now = now
		res.State = r.Snapshot()
		if err := enc.Encode(res); err != nil {
			return err
		}
	}
	return scanner.Err()
}
func main() {
	if run(os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "invalid input stream or write failure")
		os.Exit(1)
	}
}
