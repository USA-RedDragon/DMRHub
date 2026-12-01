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

// Package locationstatus converts the state of a triggered LRRP request
// between the tracker of dmrgo and the LocationStatus message that the
// built-in Locator and the hub exchange, and words the state for the owner
// of a radio.
package locationstatus

import (
	"time"

	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
)

// StaleIntervals is the number of intervals without a report or an answer
// after which an accepted subscription is stale.
const StaleIntervals = 3

// AnswerWait is how long a request waits for its answer before it fails.
const AnswerWait = time.Minute

// Params returns the periods that the Locator and the hub apply to a
// subscription.
func Params() lrrp.SubscriptionParams {
	return lrrp.SubscriptionParams{StaleIntervals: StaleIntervals, AnswerWait: AnswerWait}
}

// At returns t as the time of a lrrp.Subscription: the time since the Unix
// epoch.
func At(t time.Time) time.Duration { return time.Duration(t.UnixNano()) }

// Millis returns the subscription time d in milliseconds since the epoch.
func Millis(d time.Duration) int64 { return d.Milliseconds() }

// Time returns the subscription time of ms milliseconds since the epoch.
func Time(ms int64) time.Duration { return time.Duration(ms) * time.Millisecond }

// Wall returns the subscription time d as a time, or the zero time for 0.
func Wall(d time.Duration) time.Time { return WallTime(Millis(d)) }

// WallTime returns the time of ms milliseconds since the epoch, or the zero
// time for 0.
func WallTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// Describe returns the text for the owner that goes with the state of s, or
// an empty text when the state needs none.
func Describe(state lrrp.SubscriptionState, s *lrrp.Subscription) string {
	if s.HasResult {
		return s.Result.String()
	}
	switch state {
	case lrrp.SubscriptionFailed:
		return "No LRRP answer received"
	case lrrp.SubscriptionStopFailed:
		return "No LRRP stop answer received"
	case lrrp.SubscriptionStale:
		return "No recent periodic location report"
	case lrrp.SubscriptionConfigured, lrrp.SubscriptionPending, lrrp.SubscriptionAccepted, lrrp.SubscriptionReporting,
		lrrp.SubscriptionStopping, lrrp.SubscriptionStopped:
	}
	return ""
}

// Route is where a request went.
type Route struct {
	// Service is the ID of the Locator that sent the request.
	Service uint32
	// Slot and ColorCode are the timeslot, 1 or 2, and the color code.
	Slot, ColorCode uint32
}

// Message returns the LocationStatus of the request s of the radio, which
// went along route, with the text for its state.
func Message(radio uint32, s *lrrp.Subscription, route Route) *pluginv1.LocationStatus {
	m := &pluginv1.LocationStatus{
		Radio: radio, RequestId: append([]byte(nil), s.RequestID()...), Service: route.Service,
		IntervalSeconds: uint32(s.Interval / time.Second), //nolint:gosec // a configured interval of at most a day
		Slot:            route.Slot, ColorCode: route.ColorCode, State: s.State.String(), Detail: Describe(s.State, s),
		SentAt: Millis(s.SentAt), AcknowledgedAt: Millis(s.AnsweredAt), ReportedAt: Millis(s.ReportedAt),
	}
	if s.HasResult {
		code := uint32(s.Result)
		m.Result = &code
	}
	return m
}

// Subscription returns the tracker state that m holds, and false for a
// message without a request ID, with a request ID that is too long for a
// tracker, or with a state that is not one of lrrp.SubscriptionState.
func Subscription(m *pluginv1.LocationStatus) (lrrp.Subscription, bool) {
	id := m.GetRequestId()
	state, ok := lrrp.ParseSubscriptionState(m.GetState())
	if !ok || len(id) == 0 || len(id) > lrrp.MaxRequestIDLength {
		return lrrp.Subscription{}, false
	}
	s := lrrp.Subscription{
		IDLength: uint8(len(id)), //nolint:gosec // at most MaxRequestIDLength
		Interval: time.Duration(m.GetIntervalSeconds()) * time.Second, State: state,
		SentAt: Time(m.GetSentAt()), AnsweredAt: Time(m.GetAcknowledgedAt()), ReportedAt: Time(m.GetReportedAt()),
	}
	copy(s.ID[:], id)
	if m.Result != nil {
		s.Result, s.HasResult = lrrp.ResultCode(m.GetResult()), true
	}
	return s, true
}
