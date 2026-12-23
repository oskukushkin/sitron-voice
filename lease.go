package voice

import (
	"context"
	"errors"
	"time"
)

type Coordination interface {
	BrowserMode(context.Context, string) bool
	Lease(context.Context, string, string, string, string, string, *DialContext) error
}

func (s *Server) lease(ctx context.Context, token, action, id, number, requestID string, card *DialContext) error {
	if s.Coordination == nil {
		return errors.New("voice coordination unavailable")
	}
	call, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	return s.Coordination.Lease(call, token, action, id, number, requestID, card)
}
