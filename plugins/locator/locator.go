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

// Package locator is a DMRHub plugin that serves ARS and location to
// radios, at the IDs an admin gives it, such as the location service IDs
// 5050 to 5059 in common use. It answers the data that radios send to those IDs, as
// the destination station does, asks the radios whose owners turned
// tracking on for their positions, and gives the hub the positions they
// report.
package locator

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/locationlink"
	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	"github.com/USA-RedDragon/DMRHub/sdk/plugin"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/data"
	"github.com/USA-RedDragon/dmrgo/v2/enums"
	"github.com/USA-RedDragon/dmrgo/v2/ip"
	"github.com/USA-RedDragon/dmrgo/v2/layer2"
	l2packet "github.com/USA-RedDragon/dmrgo/v2/layer2/packet"
	"github.com/USA-RedDragon/dmrgo/v2/layer2/pdu"
	"github.com/USA-RedDragon/dmrgo/v2/location"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/ars"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
)

const (
	recheckEvery = time.Second
	silentAfter  = 3
	heardExpiry  = time.Hour
	maxInterval  = 24 * time.Hour
	linkIdle     = 2 * time.Minute
	networkLost  = 500 * time.Millisecond
	slotPeriod   = 60 * time.Millisecond
	// settle is how long after its last data the Locator leaves a radio
	// alone, so that it does not ask a radio whose registration is still
	// coming in.
	settle = 5 * time.Second
	// heardGrace is how long after it first hears a radio with no open
	// request the Locator waits before it asks it. The notice that the hub
	// heard a radio and the data that the radio sent come on two paths,
	// so the data, such as a registration, can come after the notice.
	heardGrace = time.Second
	// stopAgain is how long the Locator waits before it asks a radio that
	// is not tracked to stop reporting again.
	stopAgain = 10 * time.Minute
	// strayAgain is how long the Locator waits before it stops another
	// request of a tracked radio whose reports keep coming.
	strayAgain = time.Minute
	// manualRouteAge is how recently the Locator must have heard a radio
	// to send it a request of its owner.
	manualRouteAge = 2 * time.Minute
	// trackedGrace is how long a request of an owner waits for the news
	// that its radio is tracked before it fails.
	trackedGrace = 5 * time.Second
)

type linkKey struct {
	radio, service uint32
}

type link struct {
	rx *data.Receiver
	tx *data.Sender
	// txSlot and txCC are the slot and the color code that tx was made
	// for.
	txSlot uint32
	txCC   enums.ColorCode
	queue  []data.Message
	slot   uint32
	cc     enums.ColorCode
	last   time.Time
	free   time.Duration
}

// request is a location request that is open with a radio, and where it
// went.
type request struct {
	sub     lrrp.Subscription
	service uint32
	slot    uint32
	cc      enums.ColorCode
}

// suppressesRenewal reports whether the owner or the Locator stopped the
// request, or is stopping it, so that nothing renews it.
func (q *request) suppressesRenewal() bool {
	if q == nil {
		return false
	}
	switch q.sub.State {
	case lrrp.SubscriptionStopping, lrrp.SubscriptionStopped, lrrp.SubscriptionStopFailed:
		return true
	case lrrp.SubscriptionConfigured, lrrp.SubscriptionPending, lrrp.SubscriptionAccepted, lrrp.SubscriptionReporting,
		lrrp.SubscriptionStale, lrrp.SubscriptionFailed:
	}
	return false
}

// radio is what the Locator knows of one radio.
type radio struct {
	tracked  bool
	interval time.Duration
	heard    time.Time
	// firstHeard is when the Locator heard the radio after it had not
	// heard it for heardExpiry.
	firstHeard time.Time
	slot       uint32
	cc         enums.ColorCode
	req        *request
	// service is the ID the radio last sent data to.
	service uint32
	lastPos time.Time
	retried bool
	stopped time.Time
	// strayAt is when the Locator stopped a request of the radio that it
	// does not keep.
	strayAt time.Time
	manual  *manualRequest
	// registered is the link of an ARS registration that came while the
	// radio was not tracked, so that tracking it starts the request.
	registered *linkKey
}

// Locator is the location server. Its methods are safe for concurrent use.
type Locator struct {
	send    func(*pluginv1.Burst) error
	report  func(*pluginv1.Position) error
	status  func(*pluginv1.LocationStatus) error
	service uint32
	clock   clock.Clock
	epoch   time.Time
	mu      sync.Mutex
	links   map[linkKey]*link
	radios  map[uint32]*radio
	dec     location.Decoder
	events  []data.Event
	outs    []data.Output
	lrrp    lrrp.Message
	reqID   uint32
	stream  uint32
	checked time.Time
	timer   clock.Timer
	stopped bool
	wakes   int
}

// New returns a Locator that sends its bursts with send and the positions
// that radios report with report. It asks radios for their positions from
// service, its first ID.
func New(send func(*pluginv1.Burst) error, report func(*pluginv1.Position) error, service uint32) *Locator {
	return newOn(clock.Real(), send, report, service)
}

func newOn(c clock.Clock, send func(*pluginv1.Burst) error, report func(*pluginv1.Position) error, service uint32) *Locator {
	l := &Locator{
		send:    send,
		report:  report,
		service: service,
		clock:   c,
		epoch:   c.Now(),
		links:   map[linkKey]*link{},
		radios:  map[uint32]*radio{},
		stream:  0x10C0_0000,
	}
	var seed [4]byte
	_, _ = rand.Read(seed[:])
	l.reqID = binary.BigEndian.Uint32(seed[:])
	return l
}

// Stop ends the timers of the Locator.
func (l *Locator) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	if l.timer != nil {
		l.timer.Stop()
	}
}

// Serve runs a Locator on conn until it ends. Give it to plugin.Run.
func Serve(ctx context.Context, conn *plugin.Conn) error {
	return serve(ctx, conn, nil)
}

// serve is Serve that calls seen, if it is not nil, after it took each
// message of the hub.
func serve(ctx context.Context, conn *plugin.Conn, seen func(*pluginv1.ConnectResponse)) error {
	ranges := conn.Ranges()
	if len(ranges) == 0 {
		return errNoIDs
	}
	l := newOn(clock.FromContext(ctx), conn.Send, conn.SendPosition, ranges[0].GetFirst())
	if conn.Has(pluginv1.Feature_FEATURE_LOCATION_SUBSCRIPTIONS) {
		l.OnStatus(func(s *pluginv1.LocationStatus) error { return conn.SendLocationStatus(locationlink.Grant{}, s) })
	}
	defer l.Stop()
	if err := conn.SubscribeTracking(true); err != nil {
		return fmt.Errorf("cannot subscribe to tracking: %w", err)
	}
	for {
		m, err := conn.Recv()
		if err != nil {
			return fmt.Errorf("cannot receive: %w", err)
		}
		switch msg := m.GetMessage().(type) {
		case *pluginv1.ConnectResponse_Burst:
			l.Handle(msg.Burst)
		case *pluginv1.ConnectResponse_Tracked:
			l.SetTracked(msg.Tracked.GetRadios())
		case *pluginv1.ConnectResponse_Tracking:
			l.SetTracking(msg.Tracking)
		case *pluginv1.ConnectResponse_Heard:
			l.Heard(msg.Heard)
		case *pluginv1.ConnectResponse_LocationCommand:
			l.Command(msg.LocationCommand)
		case *pluginv1.ConnectResponse_LocationStatus:
			l.Restore(msg.LocationStatus)
		case *pluginv1.ConnectResponse_Refusal:
			slog.Warn("Locator: the hub refused a burst", "stream", msg.Refusal.GetStreamId(), "reason", msg.Refusal.GetReason())
		case *pluginv1.ConnectResponse_Ranges:
			if r := msg.Ranges.GetRanges(); len(r) > 0 {
				l.setService(r[0].GetFirst())
			}
		case *pluginv1.ConnectResponse_Welcome:
		default:
			slog.Debug("Locator: ignoring a message it does not know", "message", m)
		}
		if seen != nil {
			seen(m)
		}
	}
}

var (
	errNoIDs    = errors.New("the plugin has no IDs")
	errNoReport = errors.New("no report")
)

func (l *Locator) setService(service uint32) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.service = service
}

func (l *Locator) now() time.Duration {
	return l.clock.Since(l.epoch)
}

func (l *Locator) radio(id uint32) *radio {
	r, ok := l.radios[id]
	if !ok {
		r = &radio{slot: 1, cc: 1}
		l.radios[id] = r
	}
	return r
}

// SetTracked takes all the radios whose owners turned tracking on. A radio
// that was tracked and is not among them is asked to stop reporting.
func (l *Locator) SetTracked(radios []*pluginv1.Tracking) {
	l.mu.Lock()
	defer l.unlock()
	on := make(map[uint32]*pluginv1.Tracking, len(radios))
	for _, t := range radios {
		if t.GetOn() {
			on[t.GetRadio()] = t
		}
	}
	for id, r := range l.radios {
		if _, ok := on[id]; !ok && r.tracked {
			l.untrack(id, r)
		}
	}
	for _, t := range on {
		l.track(t)
	}
}

// SetTracking takes a change of the tracking of one radio. A radio whose
// tracking was turned off is asked to stop reporting; one with a new
// interval is asked again with it.
func (l *Locator) SetTracking(t *pluginv1.Tracking) {
	l.mu.Lock()
	defer l.unlock()
	if !t.GetOn() {
		if r, ok := l.radios[t.GetRadio()]; ok {
			l.untrack(t.GetRadio(), r)
		}
		return
	}
	l.track(t)
}

func (l *Locator) track(t *pluginv1.Tracking) {
	r := l.radio(t.GetRadio())
	interval := time.Duration(t.GetIntervalSeconds()) * time.Second
	r.tracked, r.interval = true, interval
	l.applyInterval(t.GetRadio(), r)
	if r.registered != nil {
		k := *r.registered
		r.registered = nil
		if ln, ok := l.links[k]; ok && r.req == nil {
			l.startTracking(k, ln, r)
		}
	}
}

// applyInterval replaces the open request of the radio r with one of the
// interval that its owner set, unless the request is stopping or stopped,
// or a command of the owner works on it: settle tries again when that ends.
func (l *Locator) applyInterval(id uint32, r *radio) {
	if !r.tracked || r.req == nil || r.req.suppressesRenewal() || r.manual.periodicInFlight() || r.req.sub.Interval == r.interval {
		return
	}
	k, ln := l.requestLink(id, r)
	l.restartTracking(k, ln, r)
}

func (l *Locator) untrack(id uint32, r *radio) {
	r.tracked = false
	r.manual = nil
	if r.req != nil {
		k, ln := l.requestLink(id, r)
		l.stopTracking(k, ln, r)
	}
}

// Heard takes where and when a tracked radio was heard, so that the
// Locator can ask it for its position when it has not reported. It takes
// the time that the hub sent, but no later than now, or now when the hub
// sent no time.
func (l *Locator) Heard(h *pluginv1.Heard) {
	l.mu.Lock()
	defer l.unlock()
	r := l.radio(h.GetRadio())
	at := l.clock.Now()
	if h.At != nil {
		if sighted := time.UnixMilli(h.GetAt()); sighted.Before(at) {
			at = sighted
		}
	}
	if at.Before(r.heard) {
		return
	}
	if r.heard.IsZero() || at.Sub(r.heard) > heardExpiry {
		r.firstHeard = at
	}
	r.heard, r.slot, r.cc = at, h.GetSlot(), enums.ColorCode(h.GetColorCode()&0xF) //nolint:gosec // masked to 4 bits
}

// Handle takes a burst to one of the Locator's IDs.
func (l *Locator) Handle(b *pluginv1.Burst) {
	if b.GetGroupCall() || b.GetFrameType() != pluginv1.FrameType_FRAME_TYPE_DATA_SYNC || len(b.GetPayload()) != len(layer2.RawBurst{}) {
		return
	}
	l.mu.Lock()
	defer l.unlock()
	k := linkKey{radio: b.GetSource(), service: b.GetDestination()}
	ln, ok := l.links[k]
	if !ok {
		var err error
		if ln, err = newLink(k.service, l.clock.Now()); err != nil {
			slog.Error("Locator: cannot make a data receiver", "error", err)
			return
		}
		l.links[k] = ln
	}
	raw := layer2.RawBurst(b.GetPayload())
	ln.slot, ln.last, ln.cc = b.GetSlot(), l.clock.Now(), raw.SlotType().ColorCode
	l.radio(k.radio).service = k.service
	now := l.now()
	d := plugin.DataOf(b)
	l.events = ln.rx.Burst(now, &raw, d.Hint(now), l.events[:0])
	l.apply(k, ln, now)
}

func newLink(service uint32, now time.Time) (*link, error) {
	rx, err := data.NewReceiver(&data.ReceiverConfig{Address: service, Respond: true, Source: layer2.SyncSourceBS, Lost: networkLost})
	if err != nil {
		return nil, fmt.Errorf("cannot make a data receiver: %w", err)
	}
	return &link{rx: rx, slot: 1, cc: 1, last: now}, nil
}

// apply acts on the events of a burst. The Locator sends only the ACKs of
// the packets that are not texts: the hub answers the texts and sends the
// NACKs, so that a radio gets one answer (see plugin.IsText).
func (l *Locator) apply(k linkKey, ln *link, now time.Duration) {
	text := false
	for i := range l.events {
		e := &l.events[i]
		if (e.Kind == data.EventDelivered || e.Kind == data.EventReassembled) && !e.Message.BadCRC {
			if _, ok := plugin.IsText(&e.Message); ok {
				text = true
			}
		}
	}
	for i := range l.events {
		e := &l.events[i]
		switch e.Kind { //nolint:exhaustive
		case data.EventRespond:
			if e.Response == l2packet.ResponseACK && !text {
				l.respond(k, ln, e.Burst, e.Due-now)
			}
		case data.EventDelivered, data.EventReassembled:
			l.deliver(k, ln, &e.Message)
		}
	}
}

func (l *Locator) respond(k linkKey, ln *link, raw layer2.RawBurst, wait time.Duration) {
	l.stream++
	b := &pluginv1.Burst{
		Source: k.service, Destination: k.radio, Slot: ln.slot, StreamId: l.stream,
		FrameType: pluginv1.FrameType_FRAME_TYPE_DATA_SYNC, DataTypeOrVoiceSequence: uint32(raw.SlotType().DataType),
		Payload: append([]byte(nil), raw[:]...),
	}
	if b.Slot != 2 {
		b.Slot = 1
	}
	send := func() {
		if err := l.send(b); err != nil {
			slog.Warn("Locator: cannot send a burst", "radio", k.radio, "error", err)
		}
	}
	if wait <= 0 {
		send()
		return
	}
	l.clock.AfterFunc(wait, send)
}

func (l *Locator) deliver(k linkKey, ln *link, m *data.Message) {
	if m.BadCRC {
		return
	}
	if sap, ok := m.Header.SAP(); ok {
		if d, err := ip.Decode(sap, m.Payload); err == nil && d.DestinationPort == ip.PortARS {
			l.registration(k, ln, d.Payload)
			return
		}
	}
	f, err := l.dec.Decode(&m.Header, m.Payload)
	r := l.radio(k.radio)
	pos, posErr := positionOf(&f, k, ln)
	if f.RequestIDLength > 0 {
		l.learnRequest(k, ln, r, &f)
		l.observe(k, r, &f, err == nil && posErr == nil)
	}
	if err != nil {
		if !errors.Is(err, location.ErrNoFix) && !errors.Is(err, location.ErrNoPosition) {
			slog.Debug("Locator: a report does not decode", "radio", k.radio, "error", err)
		}
		return
	}
	if !r.tracked || posErr != nil {
		return
	}
	r.lastPos, r.retried = l.clock.Now(), false
	if err := l.report(pos); err != nil {
		slog.Warn("Locator: cannot report a position", "radio", k.radio, "error", err)
	}
}

// learnRequest notes the request that a report or answer of the radio r
// belongs to. A tracked radio's request is then known even after a
// restart; a radio that is not tracked is asked to stop; and a tracked
// radio that keeps reporting a request that the Locator does not hold, such
// as one whose stop was lost, is asked to stop it too.
func (l *Locator) learnRequest(k linkKey, ln *link, r *radio, f *location.Fix) {
	id := f.RequestID[:f.RequestIDLength]
	switch f.Document {
	case lrrp.DocumentTriggeredAnswer, lrrp.DocumentTriggeredReport, lrrp.DocumentImmediateReport:
	case lrrp.DocumentImmediateRequest, lrrp.DocumentTriggeredRequest, lrrp.DocumentStopRequest, lrrp.DocumentStopAnswer,
		lrrp.DocumentUnsolicitedReport, lrrp.DocumentProtocolRequest, lrrp.DocumentProtocolReport:
		return
	default:
		return
	}
	if !r.tracked {
		if l.clock.Since(r.stopped) < stopAgain {
			return
		}
		r.stopped = l.clock.Now()
		slog.Info("Locator: asking a radio that is not tracked to stop reporting", "radio", k.radio)
		l.sendStop(k, ln, id)
		return
	}
	if f.Document == lrrp.DocumentImmediateReport || r.manual.ownsRequest(id) {
		return
	}
	if r.req == nil {
		q := &request{service: k.service, slot: ln.slot, cc: ln.cc}
		if q.sub.Start(id, r.interval, locationstatus.At(l.clock.Now())) == nil {
			r.req = q
		}
		return
	}
	if f.Document == lrrp.DocumentTriggeredReport && !r.req.sub.Matches(id) && l.clock.Since(r.strayAt) >= strayAgain {
		r.strayAt = l.clock.Now()
		slog.Info("Locator: asking a radio to stop a request that it does not hold", "radio", k.radio)
		l.sendStop(k, ln, id)
	}
}

func (l *Locator) registration(k linkKey, ln *link, payload []byte) {
	m, err := ars.DecodeMessage(payload)
	if err != nil {
		slog.Debug("Locator: an ARS message does not decode", "radio", k.radio, "error", err)
		return
	}
	r := l.radio(k.radio)
	switch m.Header.Type { //nolint:exhaustive
	case ars.TypeDeviceRegistration:
		ack, err := ars.NewAck(0)
		if err != nil {
			return
		}
		buf, err := ack.AppendBinary(nil)
		if err != nil {
			slog.Error("Locator: cannot build an ARS ack", "error", err)
			return
		}
		l.queue(k, ln, ip.PortARS, buf)
		r.registered = nil
		switch {
		case !r.tracked:
			r.registered = &k
		case r.manual.periodicInFlight(), r.req.suppressesRenewal():
		case r.req == nil || r.req.service != k.service:
			l.startTracking(k, ln, r)
		default:
			l.resendTracking(k, ln, r)
		}
	case ars.TypeDeviceDeregistration:
		r.registered = nil
		if r.req != nil && !r.req.suppressesRenewal() {
			l.stopTracking(k, ln, r)
			l.publish(&pluginv1.LocationStatus{Radio: k.radio, State: lrrp.SubscriptionConfigured.String()})
		}
	}
}

// startTracking opens a new triggered request with the radio r, with an ID
// that no request of the Locator had.
func (l *Locator) startTracking(k linkKey, ln *link, r *radio) {
	q := &request{service: k.service, slot: ln.slot, cc: ln.cc}
	id := l.nextID()
	if err := q.sub.Start(id[:], r.interval, locationstatus.At(l.clock.Now())); err != nil {
		slog.Error("Locator: cannot start an LRRP request", "error", err)
		return
	}
	r.req, r.lastPos = q, time.Time{}
	l.sendTriggered(k, ln, &q.sub)
	l.publishRequest(k.radio, q)
}

// resendTracking sends the open triggered request of the radio r again with
// its ID, as the radio may not have it. A radio that holds it answers with
// a duplicate result, which counts as accepted.
func (l *Locator) resendTracking(k linkKey, ln *link, r *radio) {
	q := r.req
	if !q.sub.Resend(locationstatus.At(l.clock.Now())) {
		return
	}
	q.service, q.slot, q.cc = k.service, ln.slot, ln.cc
	l.sendTriggered(k, ln, &q.sub)
	l.publishRequest(k.radio, q)
}

// restartTracking stops the open request of the radio r and opens a new one
// with a new ID, so that the stop and the new request never share an ID.
func (l *Locator) restartTracking(k linkKey, ln *link, r *radio) {
	l.sendStop(k, ln, r.req.sub.RequestID())
	l.startTracking(k, ln, r)
}

// stopTracking stops the open request of the radio r, unless it is stopped,
// and forgets it.
func (l *Locator) stopTracking(k linkKey, ln *link, r *radio) {
	if r.req == nil {
		return
	}
	if r.req.sub.State != lrrp.SubscriptionStopped {
		l.sendStop(k, ln, r.req.sub.RequestID())
	}
	r.req = nil
}

func (l *Locator) nextID() [4]byte {
	l.reqID++
	var id [4]byte
	binary.BigEndian.PutUint32(id[:], l.reqID)
	return id
}

func (l *Locator) sendTriggered(k linkKey, ln *link, sub *lrrp.Subscription) {
	seconds := uint32(max(sub.Interval, time.Second) / time.Second) //nolint:gosec // at most a day
	if err := l.lrrp.SetTriggeredRequest(sub.RequestID(), seconds); err != nil {
		slog.Error("Locator: cannot build an LRRP request", "error", err)
		return
	}
	l.queueLRRP(k, ln)
}

func (l *Locator) sendImmediate(k linkKey, ln *link, id []byte) {
	if err := l.lrrp.SetImmediateRequest(id); err != nil {
		slog.Error("Locator: cannot build an LRRP request", "error", err)
		return
	}
	l.queueLRRP(k, ln)
}

func (l *Locator) sendStop(k linkKey, ln *link, id []byte) {
	if err := l.lrrp.SetStopRequest(id); err != nil {
		slog.Error("Locator: cannot build an LRRP stop request", "error", err)
		return
	}
	l.queueLRRP(k, ln)
}

func (l *Locator) queueLRRP(k linkKey, ln *link) {
	buf, err := l.lrrp.AppendBinary(nil)
	if err != nil {
		slog.Error("Locator: cannot encode an LRRP request", "error", err)
		return
	}
	l.queue(k, ln, ip.PortLRRP, buf)
}

func (l *Locator) requestLink(id uint32, r *radio) (linkKey, *link) {
	k := linkKey{radio: id, service: r.req.service}
	if ln, ok := l.links[k]; ok {
		return k, ln
	}
	ln, err := newLink(k.service, l.clock.Now())
	if err != nil {
		slog.Error("Locator: cannot make a data receiver", "error", err)
		ln = &link{slot: 1, cc: 1}
	}
	ln.slot, ln.cc = r.req.slot, r.req.cc
	l.links[k] = ln
	return k, ln
}

func (l *Locator) queue(k linkKey, ln *link, port ip.Port, payload []byte) {
	d := ip.Datagram{
		Source:          ip.RadioAddress(ip.DefaultNetwork, k.service),
		Destination:     ip.RadioAddress(ip.DefaultNetwork, k.radio),
		SourcePort:      port,
		DestinationPort: port,
		TTL:             64,
		Payload:         payload,
	}
	packet, err := ip.AppendIPv4(nil, &d)
	if err != nil {
		slog.Error("Locator: cannot build a datagram", "error", err)
		return
	}
	h, err := pdu.UnconfirmedDataHeader{
		SAP:             enums.SAPIPBasedPacketData,
		LLIDDestination: k.radio,
		LLIDSource:      k.service,
		FullMessageFlag: true,
	}.DataHeader()
	if err != nil {
		slog.Error("Locator: cannot build a data header", "error", err)
		return
	}
	ln.queue = append(ln.queue, data.Message{Header: h, Rate: enums.DataTypeRate12, Payload: packet})
	l.pump(k, ln, l.now())
}

func (l *Locator) pump(k linkKey, ln *link, now time.Duration) {
	if ln.tx == nil || (ln.tx.State() == data.SenderIdle && now >= ln.free && len(ln.queue) > 0 && (ln.txSlot != ln.slot || ln.txCC != ln.cc)) {
		slot := enums.Slot1
		if ln.slot == 2 {
			slot = enums.Slot2
		}
		tx, err := data.NewSender(&data.SenderConfig{ColorCode: ln.cc, Source: layer2.SyncSourceBS, Slot: slot})
		if err != nil {
			slog.Error("Locator: cannot make a data sender", "error", err)
			return
		}
		ln.tx, ln.txSlot, ln.txCC = tx, ln.slot, ln.cc
	}
	if ln.tx.State() == data.SenderIdle && len(ln.queue) > 0 && now >= ln.free {
		m := ln.queue[0]
		ln.queue = ln.queue[1:]
		if err := ln.tx.Send(now, &m); err != nil {
			slog.Error("Locator: cannot send a message", "radio", k.radio, "error", err)
		}
	}
	l.outs = ln.tx.Tick(now, l.outs[:0])
	for i := range l.outs {
		if o := &l.outs[i]; o.Kind == data.OutputBurst {
			ln.free = o.Due + slotPeriod
			l.respond(k, ln, o.Burst, o.Due-now)
		}
	}
}

// askHeard asks each tracked radio that was heard for its position: one
// with no open request and no data in the last settle once, and one whose
// request went silent for silentAfter intervals once until it reports. It
// asks from the ID of the open request, else from the ID the radio last
// sent data to, else from the Locator's first ID.
func (l *Locator) askHeard() {
	for id, r := range l.radios {
		if !r.tracked || r.retried || r.req.suppressesRenewal() || r.manual.periodicInFlight() || r.heard.IsZero() || l.clock.Since(r.heard) > heardExpiry || (r.req == nil && (l.busy(id) || l.clock.Since(r.firstHeard) < heardGrace)) {
			continue
		}
		if r.req != nil {
			interval := min(max(r.req.sub.Interval, time.Second), maxInterval)
			if !r.heard.After(locationstatus.Wall(r.req.sub.SentAt).Add(interval)) {
				continue
			}
			last := locationstatus.Wall(r.req.sub.SentAt)
			if r.lastPos.After(last) {
				last = r.lastPos
			}
			if l.clock.Since(last) < interval*silentAfter {
				continue
			}
		}
		service := l.service
		switch {
		case r.req != nil:
			service = r.req.service
		case r.service != 0:
			service = r.service
		}
		k := linkKey{radio: id, service: service}
		ln, ok := l.links[k]
		if !ok {
			var err error
			if ln, err = newLink(service, l.clock.Now()); err != nil {
				continue
			}
			l.links[k] = ln
		}
		ln.slot, ln.cc, ln.last = r.slot, r.cc, l.clock.Now()
		r.retried = true
		slog.Info("Locator: asking a tracked radio for its position", "radio", id)
		if r.req == nil {
			l.startTracking(k, ln, r)
		} else {
			l.restartTracking(k, ln, r)
		}
	}
}

// busy reports whether the radio sent or got data in the last settle.
func (l *Locator) busy(radio uint32) bool {
	for k, ln := range l.links {
		if k.radio == radio && l.clock.Since(ln.last) < settle {
			return true
		}
	}
	return false
}

func positionOf(f *location.Fix, k linkKey, ln *link) (*pluginv1.Position, error) {
	if !f.Valid || math.IsNaN(f.Latitude) || math.IsNaN(f.Longitude) ||
		f.Latitude < -90 || f.Latitude > 90 || f.Longitude < -180 || f.Longitude > 180 ||
		(f.Latitude == 0 && f.Longitude == 0) {
		return nil, errNoReport
	}
	p := &pluginv1.Position{Radio: k.radio, Service: k.service, Slot: ln.slot, Latitude: f.Latitude, Longitude: f.Longitude}
	switch f.Format {
	case location.FormatLRRP:
		p.Format = pluginv1.PositionFormat_POSITION_FORMAT_LRRP
	case location.FormatNMEA:
		p.Format = pluginv1.PositionFormat_POSITION_FORMAT_NMEA
	case location.FormatHDAP:
		p.Format = pluginv1.PositionFormat_POSITION_FORMAT_HDAP
	default:
		return nil, errNoReport
	}
	if f.HasRadius {
		p.AccuracyMeters = &f.Radius
	}
	if f.HasSpeed {
		p.SpeedMetersPerSecond = &f.Speed
	}
	if f.HasCourse {
		p.HeadingDegrees = &f.Course
	}
	if f.HasAltitude {
		p.AltitudeMeters = &f.Altitude
	}
	if f.HasTime {
		at := time.Date(int(f.Year), time.Month(f.Month), int(f.Day), int(f.Hour), int(f.Minute), int(f.Second), 0, time.UTC).Unix()
		p.FixTime = &at
	}
	return p, nil
}

func (l *Locator) expire() {
	l.mu.Lock()
	defer l.unlock()
	if l.stopped {
		return
	}
	l.wakes++
	now := l.now()
	if l.clock.Since(l.checked) >= recheckEvery {
		l.checked = l.clock.Now()
		l.settle()
		l.askHeard()
	}
	for k, ln := range l.links {
		if ln.rx != nil {
			if at, ok := ln.rx.Deadline(); ok && now >= at {
				l.events = ln.rx.Tick(now, l.events[:0])
				l.apply(k, ln, now)
			}
		}
		if ln.tx != nil {
			if at, ok := ln.tx.Deadline(); (ok && now >= at) || (ln.tx.State() == data.SenderIdle && len(ln.queue) > 0) {
				l.pump(k, ln, now)
			}
		}
		if l.clock.Since(ln.last) > linkIdle && len(ln.queue) == 0 && (ln.tx == nil || ln.tx.State() == data.SenderIdle) {
			delete(l.links, k)
		}
	}
}

func (l *Locator) unlock() {
	l.arm()
	l.mu.Unlock()
}

func (l *Locator) arm() {
	if l.stopped {
		return
	}
	now := l.now()
	at, ok := l.next(now)
	if !ok {
		if l.timer != nil {
			l.timer.Stop()
		}
		return
	}
	if l.timer == nil {
		l.timer = l.clock.AfterFunc(at-now, l.expire)
		return
	}
	l.timer.Reset(at - now)
}

func (l *Locator) next(now time.Duration) (time.Duration, bool) {
	var at time.Duration
	ok := false
	soon := func(t time.Duration) {
		if !ok || t < at {
			at, ok = t, true
		}
	}
	for _, ln := range l.links {
		if t, due := ln.rx.Deadline(); due {
			soon(t)
		}
		if t, due := ln.tx.Deadline(); due {
			soon(t)
		} else if ln.tx != nil && len(ln.queue) > 0 {
			soon(max(now, ln.free))
		}
		if len(ln.queue) == 0 && (ln.tx == nil || ln.tx.State() == data.SenderIdle) {
			soon(ln.last.Sub(l.epoch) + linkIdle + 1)
		}
	}
	if t, due := l.askAt(); due {
		soon(later(t, l.checked.Add(recheckEvery)).Sub(l.epoch))
	}
	for _, r := range l.radios {
		if m := r.manual; m != nil && !m.done {
			soon(later(l.clock.Now(), l.checked.Add(recheckEvery)).Sub(l.epoch))
		}
		if q := r.req; q != nil && (q.sub.State == lrrp.SubscriptionPending || q.sub.State == lrrp.SubscriptionStopping) {
			soon(later(locationstatus.Wall(q.sub.SentAt).Add(locationstatus.AnswerWait), l.checked.Add(recheckEvery)).Sub(l.epoch))
		}
	}
	return at, ok
}

func (l *Locator) askAt() (time.Time, bool) {
	var at time.Time
	ok := false
	now := l.clock.Now()
	for id, r := range l.radios {
		if !r.tracked || r.retried || r.req.suppressesRenewal() || r.manual.periodicInFlight() || r.heard.IsZero() {
			continue
		}
		t := now
		if r.req == nil {
			t = later(later(t, l.settled(id)), r.firstHeard.Add(heardGrace))
		} else {
			interval := min(max(r.req.sub.Interval, time.Second), maxInterval)
			if !r.heard.After(locationstatus.Wall(r.req.sub.SentAt).Add(interval)) {
				continue
			}
			last := later(locationstatus.Wall(r.req.sub.SentAt), r.lastPos)
			t = later(t, last.Add(interval*silentAfter))
		}
		if t.Sub(r.heard) > heardExpiry {
			continue
		}
		if !ok || t.Before(at) {
			at, ok = t, true
		}
	}
	return at, ok
}

func (l *Locator) settled(radio uint32) time.Time {
	var at time.Time
	for k, ln := range l.links {
		if k.radio == radio {
			at = later(at, ln.last.Add(settle))
		}
	}
	return at
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
