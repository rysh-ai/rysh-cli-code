// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
)

// qa 11-17 (G1b): `notify test` said "sent" when nothing went out (no
// subscription; a 200 with sent 0) and left a sink it could not build out
// with no line. Probe and OffSink say what really happened.

// errNoSubscriptions is the push sink with no browser subscribed yet: not an
// error, and nothing was posted.
var errNoSubscriptions = errors.New("no subscriptions")

// silent reports whether err means nothing was posted on purpose, so the
// daemon logs no line for it.
func silent(err error) bool {
	return errors.Is(err, errQuiet) || errors.Is(err, errNoSubscriptions)
}

// Probe sends a on s once and says what happened, for `notify test`: ok is
// false when the alert did not go out.
func Probe(ctx context.Context, s Sink, a Alert) (line string, ok bool) {
	var d *Deliveries
	var err error
	if cs, isCounting := s.(countingSink); isCounting {
		d, err = cs.sendCounted(ctx, a)
	} else {
		err = s.Send(ctx, a)
	}
	var off *offError
	switch {
	case errors.Is(err, errNoSubscriptions):
		return "no subscriptions", true
	case errors.Is(err, errQuiet):
		return "quiet", true
	case errors.As(err, &off):
		return "off (" + off.why + ")", false
	case err != nil:
		return "FAILED: " + err.Error(), false
	case d != nil:
		return fmt.Sprintf("sent %d, gone %d, failed %d", d.Sent, d.Gone, d.Failed), true
	}
	return "sent", true
}

type offError struct{ why string }

func (e *offError) Error() string { return "off (" + e.why + ")" }

// OffSink stands in for a configured sink that cannot run (why): it says so
// once, then is quiet.
type OffSink struct {
	name, why string
	said      atomic.Bool
}

// NewOffSink is the sink name, off because of why (never a secret in why).
func NewOffSink(name, why string) *OffSink { return &OffSink{name: name, why: why} }

// Name implements Sink.
func (s *OffSink) Name() string { return s.name }

// Send implements Sink.
func (s *OffSink) Send(ctx context.Context, a Alert) error {
	_, err := s.sendCounted(ctx, a)
	if silent(err) {
		return nil
	}
	return err
}

func (s *OffSink) sendCounted(context.Context, Alert) (*Deliveries, error) {
	if s.said.Swap(true) {
		return nil, errQuiet
	}
	return nil, &offError{why: s.why}
}
