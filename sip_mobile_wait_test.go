package voice

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emiago/diago"
	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

func TestSIPMobileWaitRejectsWhenDeniedAndCancelsSingleRingingLeg(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("fixture-mobile-wait"))
	if err != nil {
		t.Fatal(err)
	}
	defer ua.Close()
	adapter := NewSIP(ua, diago.Transport{Transport: "tcp", BindHost: "127.0.0.1", BindPort: port}, sip.Uri{},
		"fixture", "fixture", []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	adapter.ready.Store(true)
	var allowed atomic.Bool
	adapter.MobileWaitAllowed = func(context.Context) bool { return allowed.Load() }
	if err := adapter.client.ServeBackground(ctx, func(dialog *diago.DialogServerSession) {
		adapter.handleIncoming(ctx, dialog, func(Incoming) bool { return false })
	}); err != nil {
		t.Fatal(err)
	}
	newCall := func(callCtx context.Context, id int) (<-chan int, <-chan error) {
		responses := make(chan int, 8)
		result := make(chan error, 1)
		go func() {
			caller, err := sipgo.NewUA(sipgo.WithUserAgent(fmt.Sprintf("fixture-caller-%d", id)))
			if err != nil {
				result <- err
				return
			}
			defer caller.Close()
			handset := diago.NewDiago(caller, diago.WithTransport(diago.Transport{Transport: "tcp", BindHost: "127.0.0.1"}))
			headers := []sip.Header{&sip.FromHeader{Address: sip.Uri{User: fmt.Sprintf("1202555010%d", id), Host: "127.0.0.1"}}}
			_, _, err = handset.Invite(callCtx, sip.Uri{User: "fixture", Host: "127.0.0.1", Port: port}, diago.InviteOptions{
				Transport: "tcp", Headers: headers, OnResponse: func(response *sip.Response) error {
					responses <- response.StatusCode
					return nil
				},
			})
			result <- err
		}()
		return responses, result
	}
	expectStatus := func(codes <-chan int, wanted int) {
		t.Helper()
		for {
			select {
			case status := <-codes:
				if status == wanted {
					return
				}
				if status >= 200 {
					t.Fatalf("wanted %d, received %d", wanted, status)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	denied, _ := newCall(ctx, 1)
	expectStatus(denied, 486)
	allowed.Store(true)
	primaryCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ringing, done := newCall(primaryCtx, 2)
	expectStatus(ringing, 180)
	for !adapter.waitingMobile.Load() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	parallel, _ := newCall(ctx, 3)
	expectStatus(parallel, 486)
	select {
	case err := <-done:
		t.Fatalf("mobile wait ended before cancel: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	cancel()
	deadline := time.After(2 * time.Second)
	for adapter.waitingMobile.Load() {
		select {
		case <-deadline:
			t.Fatal("CANCEL did not release wait")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
