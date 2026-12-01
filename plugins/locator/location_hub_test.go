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

package locator_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/hub"
	"github.com/USA-RedDragon/DMRHub/internal/locationlink"
	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	"github.com/USA-RedDragon/DMRHub/internal/plugins"
	"github.com/USA-RedDragon/DMRHub/internal/testutils"
	"github.com/USA-RedDragon/DMRHub/plugins/locator"
	"github.com/USA-RedDragon/DMRHub/sdk/plugin"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/ars"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func feed(t *testing.T, h *hub.Hub, payload []byte) {
	t.Helper()
	for _, b := range radioBursts(t, payload, false) {
		h.RoutePacket(context.Background(), packetOf(b), models.RepeaterTypeMMDVM)
		time.Sleep(60 * time.Millisecond)
	}
}

func lrrpSent(t *testing.T, sent func() []*pluginv1.Burst) []*lrrp.Message {
	t.Helper()
	var out []*lrrp.Message
	for _, a := range answers(t, sent()) {
		if a.lrrp != nil {
			out = append(out, a.lrrp)
		}
	}
	return out
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	require.Eventually(t, f, answerWait, 100*time.Millisecond, what)
}

func commandState(database *gorm.DB) func() string {
	return func() string {
		c, ok, err := models.FindLocationCommand(database, radio)
		if err != nil || !ok {
			return ""
		}
		return c.State
	}
}

func wait(t *testing.T, state func() string, want string) {
	t.Helper()
	waitFor(t, "the command reaches "+want, func() bool { return state() == want })
}

// ownerRig is a hub with the built-in Locator and a radio that it tracks.
type ownerRig struct {
	h        *hub.Hub
	database *gorm.DB
	sent     func() []*pluginv1.Burst
	id       []byte
}

// newOwnerRig runs the built-in Locator in a hub for the tracked radio, once
// the hub applied its subscription to tracking, has the radio register, and
// waits for the request that the Locator opens and for the state that it
// stores of it.
func newOwnerRig(t *testing.T) *ownerRig {
	t.Helper()
	h, database, ps, srv := testutils.RepeaterHub(t, radio, repeater)
	require.NoError(t, models.SetPositionTracking(database, radio, radio, true, time.Now().Add(-time.Minute)))
	listener := testutils.StartPlugins(t, database, ps, h, func(r *plugins.Registry) { h.SetPlugins(r) }, func(models.Position) {})
	added := listener.RunBuiltin(t, "locator", "Location", []models.PluginRange{{First: 5050, Last: 5059}}, locator.Serve)
	listener.WaitSubscribed(t, added.ID, func(s *pluginv1.Subscribe) bool { return s.GetTracking() })
	sent, _ := atRepeater(t, srv)

	feed(t, h, registration(t, ars.TypeDeviceRegistration))
	waitFor(t, "the first request", func() bool { return len(lrrpSent(t, sent)) >= 1 })
	first := lrrpSent(t, sent)[0]
	require.Equal(t, lrrp.DocumentTriggeredRequest, first.Document)
	waitFor(t, "the subscription is stored", func() bool {
		row, ok, err := models.FindLocationSubscription(database, radio, radio)
		return err == nil && ok && len(row.Snapshot) > 0
	})
	return &ownerRig{h: h, database: database, sent: sent, id: first.Request.RequestID}
}

func (r *ownerRig) queue(t *testing.T, action string) {
	t.Helper()
	_, queued, err := models.QueueLocationCommand(r.database, radio, radio, action, time.Now())
	require.NoError(t, err)
	require.True(t, queued)
}

func (r *ownerRig) subscriptionState(want string) func() bool {
	return func() bool {
		row, ok, err := models.FindLocationSubscription(r.database, radio, radio)
		if err != nil || !ok {
			return false
		}
		m, err := locationstatus.Decode(row.Snapshot)
		return err == nil && m.GetState() == want && m.GetDetail() == ""
	}
}

// TestAnOwnerSendsTheSubscriptionAgainThroughTheHub has the owner send the
// request again, which the radio answers as a duplicate and the hub shows as
// accepted.
func TestAnOwnerSendsTheSubscriptionAgainThroughTheHub(t *testing.T) {
	t.Parallel()
	r := newOwnerRig(t)
	r.queue(t, models.LocationActionSubscribe)
	waitFor(t, "the request is sent again", func() bool { return len(lrrpSent(t, r.sent)) >= 2 })
	again := lrrpSent(t, r.sent)[1]
	assert.Equal(t, lrrp.DocumentTriggeredRequest, again.Document)
	assert.Equal(t, r.id, again.Request.RequestID, "a plain resend keeps the request ID")
	wait(t, commandState(r.database), models.LocationCommandPending)

	feed(t, r.h, answerFrom(t, r.id, lrrp.ResultDuplicateRequest))
	wait(t, commandState(r.database), models.LocationCommandAccepted)
	waitFor(t, "the subscription is accepted", r.subscriptionState("accepted"))
}

// TestAnOwnerAsksForOnePositionThroughTheHub has the owner ask for one
// position, which the radio reports.
func TestAnOwnerAsksForOnePositionThroughTheHub(t *testing.T) {
	t.Parallel()
	r := newOwnerRig(t)
	r.queue(t, models.LocationActionOnce)
	waitFor(t, "the immediate request", func() bool { return len(lrrpSent(t, r.sent)) >= 2 })
	once := lrrpSent(t, r.sent)[1]
	require.Equal(t, lrrp.DocumentImmediateRequest, once.Document)
	feed(t, r.h, immediateReport(t, once.Request.RequestID))
	wait(t, commandState(r.database), models.LocationCommandReported)
}

// TestAnOwnerStopsTheSubscriptionThroughTheHub has the owner stop the
// request, which the radio answers.
func TestAnOwnerStopsTheSubscriptionThroughTheHub(t *testing.T) {
	t.Parallel()
	r := newOwnerRig(t)
	r.queue(t, models.LocationActionUnsubscribe)
	waitFor(t, "the stop request", func() bool { return len(lrrpSent(t, r.sent)) >= 2 })
	stop := lrrpSent(t, r.sent)[1]
	require.Equal(t, lrrp.DocumentStopRequest, stop.Document)
	assert.Equal(t, r.id, stop.Request.RequestID)
	feed(t, r.h, successFrom(t, r.id))
	wait(t, commandState(r.database), models.LocationCommandStopped)
	waitFor(t, "the subscription is stopped", func() bool {
		row, _, err := models.FindLocationSubscription(r.database, radio, radio)
		if err != nil {
			return false
		}
		m, err := locationstatus.Decode(row.Snapshot)
		return err == nil && m.GetState() == "stopped"
	})
}

// TestAReconnectedLocatorRestoresTheStoredRequest has the hub send the
// stored state of a request to a Locator that connects, which then keeps
// the request ID when the radio registers.
func TestAReconnectedLocatorRestoresTheStoredRequest(t *testing.T) {
	t.Parallel()
	h, database, ps, srv := testutils.RepeaterHub(t, radio, repeater)
	require.NoError(t, models.SetPositionTracking(database, radio, radio, true, time.Now().Add(-time.Minute)))
	stored, err := locationstatus.Encode(&pluginv1.LocationStatus{
		Radio: radio, RequestId: []byte{0x12, 0x34, 0x56, 0x78}, Service: service, IntervalSeconds: 600, Slot: 2, ColorCode: 3,
		State: "reporting", SentAt: time.Now().UnixMilli(), ReportedAt: time.Now().UnixMilli(),
	})
	require.NoError(t, err)
	require.NoError(t, models.SaveLocationSubscription(database, radio, radio, stored, time.Now()))
	listener := testutils.StartPlugins(t, database, ps, h, func(r *plugins.Registry) { h.SetPlugins(r) }, func(models.Position) {})
	var heard seen
	listener.RunBuiltin(t, "locator", "Location", []models.PluginRange{{First: 5050, Last: 5059}}, func(ctx context.Context, c *plugin.Conn) error {
		return locator.ServeSeen(ctx, c, heard.add)
	})
	sent, _ := atRepeater(t, srv)
	waitFor(t, "the Locator took the stored request", func() bool { return heard.status(radio) != nil })

	feed(t, h, registration(t, ars.TypeDeviceRegistration))
	waitFor(t, "the request", func() bool { return len(lrrpSent(t, sent)) >= 1 })
	assert.Equal(t, []byte{0x12, 0x34, 0x56, 0x78}, lrrpSent(t, sent)[0].Request.RequestID, "the restored request ID")
}

// TestAnExternalPluginCannotUseTheLocationMessages checks that the hub
// lists the feature for the built-in Locator only.
func TestAnExternalPluginCannotUseTheLocationMessages(t *testing.T) {
	t.Parallel()
	h, database, ps, _ := testutils.RepeaterHub(t, radio, repeater)
	require.NoError(t, models.SetPositionTracking(database, radio, radio, true, time.Now().Add(-time.Minute)))
	listener := testutils.StartPlugins(t, database, ps, h, func(r *plugins.Registry) { h.SetPlugins(r) }, func(models.Position) {})
	has := make(chan bool, 1)
	added := listener.Run(t, "Other", []models.PluginRange{{First: 5050, Last: 5059}}, func(ctx context.Context, c *plugin.Conn) error {
		has <- c.Has(pluginv1.Feature_FEATURE_LOCATION_SUBSCRIPTIONS)
		status := &pluginv1.LocationStatus{
			Radio: radio, RequestId: []byte{1, 2, 3, 4}, Service: service, IntervalSeconds: 600, Slot: 1, ColorCode: 1, State: "reporting",
			SentAt: time.Now().UnixMilli(), ReportedAt: time.Now().UnixMilli(),
		}
		if err := c.SendLocationStatus(locationlink.Grant{}, status); err != nil {
			return fmt.Errorf("cannot send a status: %w", err)
		}
		if err := c.Subscribe(&pluginv1.Subscribe{Heard: true}); err != nil {
			return fmt.Errorf("cannot subscribe: %w", err)
		}
		<-ctx.Done()
		return nil
	})
	assert.False(t, <-has)
	listener.WaitSubscribed(t, added.ID, func(s *pluginv1.Subscribe) bool { return s.GetHeard() })
	_, found, err := models.FindLocationSubscription(database, radio, radio)
	require.NoError(t, err)
	assert.False(t, found, "a status of an external plugin stores no subscription")
}

// seen collects the messages that a Locator took from the hub.
type seen struct {
	mu  sync.Mutex
	all []*pluginv1.ConnectResponse
}

func (s *seen) add(m *pluginv1.ConnectResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, m)
}

func (s *seen) status(radio uint32) *pluginv1.LocationStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.all {
		if st := m.GetLocationStatus(); st != nil && st.GetRadio() == radio {
			return st
		}
	}
	return nil
}

func (s *seen) command(id, action string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.all {
		if c := m.GetLocationCommand(); c != nil && c.GetId() == id && c.GetAction() == action {
			return true
		}
	}
	return false
}

// TestACancelReachesTheLocatorThatHoldsTheCommand cancels a command after
// the Locator took it, and checks that the hub tells the Locator once.
func TestACancelReachesTheLocatorThatHoldsTheCommand(t *testing.T) {
	t.Parallel()
	h, database, ps, _ := testutils.RepeaterHub(t, radio, repeater)
	require.NoError(t, models.SetPositionTracking(database, radio, radio, true, time.Now().Add(-time.Minute)))
	listener := testutils.StartPlugins(t, database, ps, h, func(r *plugins.Registry) { h.SetPlugins(r) }, func(models.Position) {})
	var heard seen
	listener.RunBuiltin(t, "locator", "Location", []models.PluginRange{{First: 5050, Last: 5059}}, func(ctx context.Context, c *plugin.Conn) error {
		return locator.ServeSeen(ctx, c, heard.add)
	})

	cmd, queued, err := models.QueueLocationCommand(database, radio, radio, models.LocationActionOnce, time.Now())
	require.NoError(t, err)
	require.True(t, queued)
	waitFor(t, "the Locator took the command", func() bool { return heard.command(cmd.ID, models.LocationActionOnce) })

	cancelled, err := models.CancelLocationCommand(database, radio, radio, time.Now())
	require.NoError(t, err)
	require.True(t, cancelled)
	waitFor(t, "the Locator took the cancel", func() bool { return heard.command(cmd.ID, models.LocationActionCancel) })
}

// TestAStatusThatTheLocatorSentBeforeItLeftIsStored sends statuses and has
// the Locator disconnect before the hub writes them: the outcome of the
// command and the new request ID are stored, and the command is not failed.
func TestAStatusThatTheLocatorSentBeforeItLeftIsStored(t *testing.T) {
	t.Parallel()
	h, database, ps, _ := testutils.RepeaterHub(t, radio, repeater)
	require.NoError(t, models.SetPositionTracking(database, radio, radio, true, time.Now().Add(-time.Minute)))
	fake := clock.NewFake(time.Now())
	listener := testutils.StartPlugins(t, database, ps, h, func(r *plugins.Registry) { h.SetPlugins(r) }, func(models.Position) {}, plugins.WithClock(fake))
	newID := []byte{0xAB, 0xCD, 0xEF, 0x01}
	leave := make(chan struct{})
	var first sync.Once
	added := listener.RunBuiltin(t, "locator", "Location", []models.PluginRange{{First: 5050, Last: 5059}}, func(ctx context.Context, c *plugin.Conn) error {
		again := true
		first.Do(func() { again = false })
		if again {
			<-ctx.Done()
			return nil
		}
		if err := c.SubscribeTracking(true); err != nil {
			return fmt.Errorf("cannot subscribe to tracking: %w", err)
		}
		var cmd *pluginv1.LocationCommand
		for cmd == nil {
			m, err := c.Recv()
			if err != nil {
				return fmt.Errorf("cannot receive: %w", err)
			}
			cmd = m.GetLocationCommand()
		}
		now := time.Now().UnixMilli()
		outcome := &pluginv1.LocationStatus{Radio: radio, CommandId: cmd.GetId(), State: models.LocationCommandAccepted, RequestId: newID, Service: service, SentAt: now}
		sub := &pluginv1.LocationStatus{
			Radio: radio, RequestId: newID, Service: service, IntervalSeconds: 600, Slot: 1, ColorCode: 1, State: "accepted", SentAt: now, ReportedAt: now,
		}
		for _, send := range []func() error{
			func() error { return c.SendLocationStatus(locationlink.Grant{}, outcome) },
			func() error { return c.SendLocationStatus(locationlink.Grant{}, sub) },
			func() error { return c.Subscribe(&pluginv1.Subscribe{Tracking: true, Heard: true}) },
		} {
			if err := send(); err != nil {
				return err
			}
		}
		<-leave
		return errors.New("the Locator leaves")
	})

	_, queued, err := models.QueueLocationCommand(database, radio, radio, models.LocationActionSubscribe, time.Now())
	require.NoError(t, err)
	require.True(t, queued)
	var advanced atomic.Int64
	waitFor(t, "the hub claimed the command", func() bool {
		if c, ok, err := models.FindLocationCommand(database, radio); err == nil && ok && c.Session != "" {
			return true
		}
		if last := advanced.Load(); time.Now().UnixNano()-last > int64(time.Second) && advanced.CompareAndSwap(last, time.Now().UnixNano()) {
			fake.Advance(2 * time.Second)
		}
		return false
	})
	listener.WaitSubscribed(t, added.ID, func(s *pluginv1.Subscribe) bool { return s.GetHeard() })
	close(leave)
	waitFor(t, "the hub ended the command", func() bool {
		c, ok, err := models.FindLocationCommand(database, radio)
		return err == nil && ok && c.State != models.LocationCommandQueued && c.State != models.LocationCommandPending
	})
	c, _, err := models.FindLocationCommand(database, radio)
	require.NoError(t, err)
	assert.Equal(t, models.LocationCommandAccepted, c.State, "the outcome that came before the disconnect is kept: %s", c.Detail)
	row, found, err := models.FindLocationSubscription(database, radio, radio)
	require.NoError(t, err)
	require.True(t, found)
	m, err := locationstatus.Decode(row.Snapshot)
	require.NoError(t, err)
	assert.Equal(t, newID, m.GetRequestId(), "the new request ID is kept")
}
