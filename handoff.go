package voice

import (
	"context"
	"regexp"
)

// MobileHandoff is deliberately opt-in. The production SIP listener has
// no provider-attested cross-system pairing key and does not configure it.
type MobileHandoff interface {
	Available(context.Context, string, string, string) bool
	Route(context.Context, string, string, string, string) string
}

var handoffID = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")

func (c *call) canTransfer(m command) bool {
	return c != nil && c.incoming != nil && c.MobileAvailable && c.State == "ringing" && c.ID == m.CallID && handoffID.MatchString(m.RequestID) && m.Number == "" && m.Context == nil && m.Offer == (SDP{}) && len(m.Capabilities) == 0
}
