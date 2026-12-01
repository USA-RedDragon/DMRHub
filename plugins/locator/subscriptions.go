// SPDX-License-Identifier: AGPL-3.0-or-later
// DMRHub - Run a DMR network server in a single binary
// Copyright (C) 2023-2026 Jacob McSwain
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program. If not, see <https://www.gnu.org/licenses/>.
//
// The source code is available at <https://github.com/USA-RedDragon/DMRHub>

package locator

import (
	"log/slog"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/enums"
	"github.com/USA-RedDragon/dmrgo/v2/location"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
)

// The actions of a LocationCommand and the states of its outcome.
const (
	actionSubscribe   = "subscribe"
	actionOnce        = "once"
	actionUnsubscribe = "unsubscribe"
	// actionCancel is the action of a command that the hub sends when its
	// owner cancelled the command with the same ID.
	actionCancel = "cancel"

	commandPending  = "pending"
	commandAccepted = "accepted"
	commandReported = "reported"
	commandStopped  = "stopped"
	commandFailed   = "failed"
)

// manualRequest is a command of an owner that the Locator works on.
type manualRequest struct {
	command  *pluginv1.LocationCommand
	received time.Time
	expires  time.Time
	// sent is set when the request went to the radio.
	sent bool
	// req is the request that the command waits for the answer to: the open
	// triggered request, or for one position the request of the command.
	req  *request
	done bool
}

// periodicInFlight reports whether m is a command that sends or stops the
// triggered request and has not ended, so that nothing else sends it.
func (m *manualRequest) periodicInFlight() bool {
	return m != nil && !m.done && m.command.GetAction() != actionOnce
}

// ownsRequest reports whether id is the request ID of the one-time request
// of m.
func (m *manualRequest) ownsRequest(id []byte) bool {
	return m != nil && m.command.GetAction() == actionOnce && m.req != nil && m.req.sub.Matches(id)
}

// OnStatus sets the function that gets the state of the triggered requests
// and the outcomes of the commands of the owners. Without it, they are
// not reported. Call it before the Locator takes data.
func (l *Locator) OnStatus(f func(*pluginv1.LocationStatus) error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status = f
}

func (l *Locator) publish(s *pluginv1.LocationStatus) {
	if l.status == nil {
		return
	}
	if err := l.status(s); err != nil {
		slog.Warn("Locator: cannot send an LRRP status", "radio", s.GetRadio(), "error", err)
	}
}

func (l *Locator) publishRequest(radio uint32, q *request) {
	l.publish(locationstatus.Message(radio, &q.sub, locationstatus.Route{Service: q.service, Slot: q.slot, ColorCode: uint32(q.cc)}))
}

func (l *Locator) publishCommand(m *manualRequest, state, detail string) {
	if state != commandPending {
		m.done = true
	}
	s := &pluginv1.LocationStatus{Radio: m.command.GetRadio(), CommandId: m.command.GetId(), State: state, Detail: detail}
	if m.req != nil {
		s.RequestId, s.Service, s.SentAt = append([]byte(nil), m.req.sub.RequestID()...), m.req.service, locationstatus.Millis(m.req.sub.SentAt)
	}
	l.publish(s)
}

// Restore takes the stored state of the triggered request of a radio, which
// the hub sends after the Locator connected, so that the Locator keeps the
// request ID instead of opening a second request. It does nothing when
// the Locator knows an open request of the radio. A tracked radio whose
// stored request has another interval than its owner set gets a new request
// with the interval.
func (l *Locator) Restore(s *pluginv1.LocationStatus) {
	sub, ok := locationstatus.Subscription(s)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.unlock()
	r := l.radio(s.GetRadio())
	if r.req != nil {
		return
	}
	r.req = &request{sub: sub, service: s.GetService(), slot: s.GetSlot(), cc: enums.ColorCode(s.GetColorCode() & 0xF)} //nolint:gosec // masked to 4 bits
	r.lastPos = locationstatus.Wall(sub.ReportedAt)
	l.applyInterval(s.GetRadio(), r)
}

// Command takes a command of the owner of a radio, or the cancellation of
// one, which drops the command with its ID if the Locator has not sent its
// request yet. The Locator works on a command at once when it can: the command fails after a few seconds when the
// Locator does not track the radio, and after the time it has when the
// Locator has not heard the radio lately or the radio does not answer.
func (l *Locator) Command(c *pluginv1.LocationCommand) {
	l.mu.Lock()
	defer l.unlock()
	r := l.radio(c.GetRadio())
	if c.GetAction() == actionCancel {
		if m := r.manual; m != nil && !m.sent && m.command.GetId() == c.GetId() {
			r.manual = nil
		}
		return
	}
	if r.manual != nil && r.manual.command.GetId() == c.GetId() {
		return
	}
	r.manual = &manualRequest{command: c, received: l.clock.Now(), expires: locationstatus.WallTime(c.GetExpiresAt())}
	l.runManual(c.GetRadio(), r)
}

// failManual ends the command of r with a failure.
func (l *Locator) failManual(m *manualRequest, detail string) {
	l.publishCommand(m, commandFailed, detail)
}

// runManual sends the request of the command of the radio when it can, and
// ends the command when it ran out of time.
func (l *Locator) runManual(id uint32, r *radio) {
	m := r.manual
	if m == nil || m.done {
		return
	}
	now := l.clock.Now()
	if !now.Before(m.expires) {
		switch {
		case !r.tracked:
			l.failManual(m, "The Locator does not track this radio")
		case m.sent:
			l.failManual(m, "No LRRP answer received")
		default:
			l.failManual(m, "No recent route to the radio")
		}
		return
	}
	if m.sent {
		return
	}
	if !r.tracked {
		if now.Sub(m.received) >= trackedGrace {
			l.failManual(m, "The Locator does not track this radio")
		}
		return
	}
	if r.heard.IsZero() || l.clock.Since(r.heard) >= manualRouteAge || l.busy(id) {
		return
	}
	switch m.command.GetAction() {
	case actionSubscribe:
		l.manualSubscribe(id, r, m)
	case actionOnce:
		l.manualOnce(id, r, m)
	case actionUnsubscribe:
		l.manualUnsubscribe(id, r, m)
	default:
		l.failManual(m, "Unknown LRRP operation")
	}
	if m.done {
		return
	}
	m.sent = true
	m.expires = now.Add(locationstatus.AnswerWait)
	l.publishCommand(m, commandPending, "")
}

func (l *Locator) manualLink(id uint32, r *radio) (linkKey, *link, bool) {
	service := l.service
	switch {
	case r.req != nil:
		service = r.req.service
	case r.service != 0:
		service = r.service
	}
	k := linkKey{radio: id, service: service}
	ln := l.links[k]
	if ln == nil {
		var err error
		if ln, err = newLink(service, l.clock.Now()); err != nil {
			return k, nil, false
		}
		l.links[k] = ln
	}
	ln.slot, ln.cc, ln.last = r.slot, r.cc, l.clock.Now()
	return k, ln, true
}

// manualSubscribe opens the triggered request, or sends it again with its
// ID. A request that is being stopped, or has another interval than the
// owner set, is stopped and replaced by one with a new ID.
func (l *Locator) manualSubscribe(id uint32, r *radio, m *manualRequest) {
	k, ln, ok := l.manualLink(id, r)
	if !ok {
		l.failManual(m, "Could not open a radio link")
		return
	}
	switch {
	case r.req == nil || r.req.sub.State == lrrp.SubscriptionStopped:
		l.startTracking(k, ln, r)
	case r.req.suppressesRenewal() || r.req.sub.Interval != r.interval:
		l.restartTracking(k, ln, r)
	default:
		l.resendTracking(k, ln, r)
	}
	m.req = r.req
	r.retried = true
}

func (l *Locator) manualOnce(id uint32, r *radio, m *manualRequest) {
	k, ln, ok := l.manualLink(id, r)
	if !ok {
		l.failManual(m, "Could not open a radio link")
		return
	}
	q := &request{service: k.service, slot: ln.slot, cc: ln.cc}
	rid := l.nextID()
	if err := q.sub.Start(rid[:], 0, locationstatus.At(l.clock.Now())); err != nil {
		l.failManual(m, "Could not build the request")
		return
	}
	m.req = q
	l.sendImmediate(k, ln, q.sub.RequestID())
}

func (l *Locator) manualUnsubscribe(id uint32, r *radio, m *manualRequest) {
	if r.req == nil || r.req.sub.State == lrrp.SubscriptionStopped {
		l.failManual(m, "No known periodic request to stop")
		return
	}
	k, ln, ok := l.manualLink(id, r)
	if !ok {
		l.failManual(m, "Could not open a radio link")
		return
	}
	q := r.req
	q.sub.StopSent(locationstatus.At(l.clock.Now()))
	l.publishRequest(id, q)
	l.sendStop(k, ln, q.sub.RequestID())
	m.req = q
}

// settle ends the wait of the radios for the answers that are overdue, and
// works on the commands of the owners.
func (l *Locator) settle() {
	now := l.clock.Now()
	for id, r := range l.radios {
		if r.req != nil && r.req.sub.Settle(locationstatus.At(now), locationstatus.Params()) {
			l.publishRequest(id, r.req)
		}
		l.applyInterval(id, r)
		l.runManual(id, r)
	}
}

// observe takes what a report or answer of a radio says about its requests:
// the state of the triggered request, and the outcome of the command of its
// owner.
func (l *Locator) observe(k linkKey, r *radio, f *location.Fix, fix bool) {
	if f.Format != location.FormatLRRP {
		return
	}
	id := f.RequestID[:f.RequestIDLength]
	code := lrrp.ResultCode(f.Result)
	now := locationstatus.At(l.clock.Now())
	if q := r.req; q != nil && q.sub.Matches(id) {
		prev := q.sub
		var changed bool
		switch f.Document {
		case lrrp.DocumentTriggeredAnswer:
			changed = f.HasResult && q.sub.Answer(code, now)
		case lrrp.DocumentTriggeredReport:
			switch {
			case fix:
				changed = q.sub.Report(now)
			case f.HasResult:
				changed = q.sub.Answer(code, now)
			}
		case lrrp.DocumentStopAnswer:
			changed = f.HasResult && q.sub.StopAnswer(code, now)
		case lrrp.DocumentImmediateRequest, lrrp.DocumentImmediateReport, lrrp.DocumentTriggeredRequest,
			lrrp.DocumentStopRequest, lrrp.DocumentUnsolicitedReport, lrrp.DocumentProtocolRequest,
			lrrp.DocumentProtocolReport:
		}
		if changed && (f.Document != lrrp.DocumentTriggeredReport || !quietReport(&prev, &q.sub)) {
			l.publishRequest(k.radio, q)
		}
	}
	l.observeManual(r, f, fix)
}

// reportStepMax is the longest that the stored time of the last report of a
// request lags behind the reports.
const reportStepMax = time.Minute

// reportStep is how far the time of the last report of a request with the
// interval moves before the Locator tells the hub: at most reportStepMax, and
// half the time after which the hub calls the request stale, so that the
// lag never makes a request that reports look stale.
func reportStep(interval time.Duration) time.Duration {
	return min(reportStepMax, locationstatus.StaleIntervals*max(interval, time.Second)/2)
}

// quietReport reports whether the report that took the request from prev to
// cur changed nothing that the hub shows but the time of the report, by less
// than reportStep.
func quietReport(prev, cur *lrrp.Subscription) bool {
	return prev.State == cur.State && prev.Result == cur.Result && prev.HasResult == cur.HasResult &&
		prev.ReportedAt != 0 && cur.ReportedAt-prev.ReportedAt < reportStep(cur.Interval)
}

func (l *Locator) observeManual(r *radio, f *location.Fix, fix bool) {
	m := r.manual
	if m == nil || m.done || !m.sent || m.req == nil || !f.MatchesRequestID(m.req.sub.RequestID()) {
		return
	}
	code := lrrp.ResultCode(f.Result)
	switch m.command.GetAction() {
	case actionSubscribe:
		switch {
		case f.Document == lrrp.DocumentTriggeredAnswer && f.HasResult:
			l.answerManual(m, code)
		case f.Document == lrrp.DocumentTriggeredReport && fix:
			l.publishCommand(m, commandAccepted, "")
		}
	case actionOnce:
		if f.Document != lrrp.DocumentImmediateReport {
			return
		}
		switch {
		case fix:
			l.publishCommand(m, commandReported, "")
		case f.HasResult && code != lrrp.ResultSuccess:
			l.failManual(m, code.String())
		default:
			l.failManual(m, "The radio returned no valid position")
		}
	case actionUnsubscribe:
		if f.Document == lrrp.DocumentStopAnswer && f.HasResult {
			if code == lrrp.ResultSuccess {
				l.publishCommand(m, commandStopped, "")
			} else {
				l.failManual(m, code.String())
			}
		}
	}
}

// answerManual ends a subscribe command with the answer code of the radio:
// accepted for an accepted result, accepted with the reason that the radio
// has no position yet for a temporary one, and failed for any other.
func (l *Locator) answerManual(m *manualRequest, code lrrp.ResultCode) {
	switch code.Class() {
	case lrrp.ResultAccepted:
		l.publishCommand(m, commandAccepted, "")
	case lrrp.ResultTemporary:
		l.publishCommand(m, commandAccepted, code.String())
	case lrrp.ResultFatal:
		l.failManual(m, code.String())
	}
}
