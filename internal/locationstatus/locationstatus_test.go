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

package locationstatus_test

import (
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func at() time.Duration { return locationstatus.Time(1_790_000_000_000) }

func TestAStatusKeepsTheSubscription(t *testing.T) {
	t.Parallel()

	var s lrrp.Subscription
	require.NoError(t, s.Start([]byte{0, 0, 1, 2}, 90*time.Second, at()))
	s.Answer(lrrp.ResultNoGPS, (at() + time.Second))
	s.Report((at() + time.Minute))
	s.Answer(lrrp.ResultNoGPS, (at() + time.Minute + time.Second))

	m := locationstatus.Message(3002068, &s, locationstatus.Route{Service: 5050, Slot: 2, ColorCode: 3})
	assert.Equal(t, uint32(3002068), m.GetRadio())
	assert.Equal(t, []byte{0, 0, 1, 2}, m.GetRequestId())
	assert.Equal(t, "reporting", m.GetState())
	assert.Equal(t, "No GPS", m.GetDetail())
	assert.Equal(t, uint32(90), m.GetIntervalSeconds())
	assert.Equal(t, uint32(5050), m.GetService())
	assert.Equal(t, uint32(2), m.GetSlot())

	b, err := locationstatus.Encode(m)
	require.NoError(t, err)
	back, err := locationstatus.Decode(b)
	require.NoError(t, err)
	assert.True(t, proto.Equal(m, back))
	got, ok := locationstatus.Subscription(back)
	require.True(t, ok)
	assert.Equal(t, s.State, got.State)
	assert.Equal(t, s.RequestID(), got.RequestID())
	assert.Equal(t, s.Interval, got.Interval)
	assert.True(t, got.HasResult)
	assert.Equal(t, lrrp.ResultNoGPS, got.Result)
	assert.True(t, s.SentAt == got.SentAt && s.AnsweredAt == got.AnsweredAt && s.ReportedAt == got.ReportedAt)
}

func TestAStatusWithoutARequestIsNoSubscription(t *testing.T) {
	t.Parallel()

	for name, m := range map[string]*pluginv1.LocationStatus{
		"no ID":        {Radio: 1, State: "configured"},
		"unknown":      {Radio: 1, RequestId: []byte{1}, State: "off"},
		"too long":     {Radio: 1, RequestId: make([]byte, lrrp.MaxRequestIDLength+1), State: "pending"},
		"empty state":  {Radio: 1, RequestId: []byte{1}},
		"command only": {Radio: 1, RequestId: []byte{1}, State: "reported", CommandId: "x"},
	} {
		_, ok := locationstatus.Subscription(m)
		assert.False(t, ok, name)
	}
	_, err := locationstatus.Decode([]byte{0xFF, 0xFF})
	assert.Error(t, err)
}

func TestDescribe(t *testing.T) {
	t.Parallel()

	var s lrrp.Subscription
	require.NoError(t, s.Start([]byte{1}, time.Minute, at()))
	assert.Empty(t, locationstatus.Describe(lrrp.SubscriptionPending, &s))
	assert.Equal(t, "No LRRP answer received", locationstatus.Describe(lrrp.SubscriptionFailed, &s))
	assert.Equal(t, "No LRRP stop answer received", locationstatus.Describe(lrrp.SubscriptionStopFailed, &s))
	assert.Equal(t, "No recent periodic location report", locationstatus.Describe(lrrp.SubscriptionStale, &s))
	s.Answer(lrrp.ResultInvalidCommand, at())
	assert.Equal(t, "Invalid Command", locationstatus.Describe(s.State, &s))
	assert.Equal(t, int64(0), locationstatus.Millis(0))
	assert.Equal(t, time.Duration(0), locationstatus.Time(0))
	assert.True(t, locationstatus.WallTime(0).IsZero())
	assert.Equal(t, at(), locationstatus.Time(locationstatus.Millis(at())))
	assert.Equal(t, time.UnixMilli(5), locationstatus.WallTime(5))
	assert.Equal(t, time.Duration(time.UnixMilli(5).UnixNano()), locationstatus.At(time.UnixMilli(5)))
}
