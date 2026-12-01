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

package plugins

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
)

const (
	// locatorBuiltin is the key of the built-in plugin that may use the
	// location subscription messages.
	locatorBuiltin = "locator"
	// claimEvery is how often the hub looks for queued location commands.
	claimEvery = 2 * time.Second
	// claimBatch is the most commands that one look takes.
	claimBatch = 32
	// locationFlush is how long the writer waits to gather statuses before
	// it writes them.
	locationFlush = 250 * time.Millisecond
)

// isLocator reports whether p is the built-in Locator, the only plugin that
// the location subscription messages are for.
func isLocator(p *models.Plugin) bool {
	return p.Kind == models.PluginBuiltin && p.Builtin == locatorBuiltin
}

// locationSync is the location subscription work of the stream of the
// built-in Locator. Statuses from the Locator and messages to it pass
// through bounded buffers that keep the latest message of each radio, so
// that neither a burst of reports nor a slow plugin stalls the watcher,
// and no message is dropped for another radio's sake. The database writes
// run on their own goroutine, in batches.
type locationSync struct {
	w *watcher

	mu    sync.Mutex
	subs  map[uint32]*pluginv1.LocationStatus
	cmds  map[uint32]*pluginv1.LocationStatus
	toSub map[uint32]*pluginv1.ConnectResponse
	toCmd map[uint32]*pluginv1.ConnectResponse
	// cancelled holds the IDs of the commands whose cancellation went to the
	// Locator, so that it goes once.
	cancelled map[string]struct{}

	wakeWrite chan struct{}
	wakeSend  chan struct{}
	tracking  atomic.Bool
}

func newLocationSync(w *watcher) *locationSync {
	return &locationSync{
		w: w, subs: map[uint32]*pluginv1.LocationStatus{}, cmds: map[uint32]*pluginv1.LocationStatus{},
		toSub: map[uint32]*pluginv1.ConnectResponse{}, toCmd: map[uint32]*pluginv1.ConnectResponse{},
		cancelled: map[string]struct{}{},
		wakeWrite: make(chan struct{}, 1), wakeSend: make(chan struct{}, 1),
	}
}

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// fromPlugin takes a status of the Locator; it never blocks. A newer status
// of a radio replaces the one that was not written yet.
func (l *locationSync) fromPlugin(s *pluginv1.LocationStatus) {
	if s.GetRadio() == 0 {
		return
	}
	l.mu.Lock()
	if s.GetCommandId() != "" {
		l.cmds[s.GetRadio()] = s
	} else {
		l.subs[s.GetRadio()] = s
	}
	l.mu.Unlock()
	poke(l.wakeWrite)
}

// toPlugin queues m for the Locator; it never blocks. A newer message of
// the same kind for a radio replaces the one that was not sent yet.
func (l *locationSync) toPlugin(radio uint32, command bool, m *pluginv1.ConnectResponse) {
	l.mu.Lock()
	if command {
		l.toCmd[radio] = m
	} else {
		l.toSub[radio] = m
	}
	l.mu.Unlock()
	poke(l.wakeSend)
}

// setTracking tells that the Locator subscribed to tracking, or not, and
// queues the stored states of the tracked radios for it.
func (l *locationSync) setTracking(on bool) {
	l.tracking.Store(on)
	if !on {
		return
	}
	rows, err := models.TrackedLocationSubscriptions(l.w.s.db)
	if err != nil {
		slog.Error("Plugins: cannot list the location subscriptions", "error", err)
		return
	}
	for i := range rows {
		m, err := locationstatus.Decode(rows[i].Snapshot)
		if err != nil {
			slog.Warn("Plugins: skipping a location subscription that does not decode", "radio", rows[i].RadioID, "error", err)
			continue
		}
		if !inRanges(l.w.p.Ranges, uint(m.GetService())) {
			continue
		}
		l.toPlugin(m.GetRadio(), false, &pluginv1.ConnectResponse{Message: &pluginv1.ConnectResponse_LocationStatus{LocationStatus: m}})
	}
}

// run writes the statuses, sends the queued messages and claims the
// commands, until ctx ends, and then writes what the Locator reported last
// and fails the commands that it still had.
func (l *locationSync) run(ctx context.Context, deliver func(*pluginv1.ConnectResponse)) {
	defer func() {
		l.write()
		err := models.FailLocationCommands(l.w.s.db, l.w.session, "The Locator disconnected", l.w.s.clock.Now())
		if err != nil {
			slog.Warn("Plugins: cannot fail the location commands of a Locator", "error", err)
		}
	}()
	claim := l.w.s.clock.NewTicker(claimEvery)
	defer claim.Stop()
	var flush <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-claim.C():
			l.claim()
		case <-l.wakeSend:
			l.drainSend(ctx, deliver)
		case <-l.wakeWrite:
			if flush == nil {
				flush = l.w.s.clock.After(locationFlush)
			}
		case <-flush:
			flush = nil
			l.write()
		}
	}
}

func (l *locationSync) drainSend(ctx context.Context, deliver func(*pluginv1.ConnectResponse)) {
	l.mu.Lock()
	batch := make([]*pluginv1.ConnectResponse, 0, len(l.toSub)+len(l.toCmd))
	for r, m := range l.toSub {
		batch = append(batch, m)
		delete(l.toSub, r)
	}
	for r, m := range l.toCmd {
		batch = append(batch, m)
		delete(l.toCmd, r)
	}
	l.mu.Unlock()
	for _, m := range batch {
		if ctx.Err() != nil {
			return
		}
		deliver(m)
	}
}

func (l *locationSync) claim() {
	if !l.tracking.Load() {
		return
	}
	l.cancel()
	cmds, err := models.ClaimLocationCommands(l.w.s.db, l.w.p.ID, l.w.session, l.w.s.clock.Now(), claimBatch)
	if err != nil {
		slog.Error("Plugins: cannot claim location commands", "error", err)
	}
	for i := range cmds {
		c := &cmds[i]
		l.toPlugin(uint32(c.RadioID), true, &pluginv1.ConnectResponse{Message: &pluginv1.ConnectResponse_LocationCommand{LocationCommand: &pluginv1.LocationCommand{ //nolint:gosec // DMR IDs are 24 bits
			Radio: uint32(c.RadioID), Id: c.ID, Action: c.Action, ExpiresAt: c.ExpiresAt.UnixMilli(), //nolint:gosec // DMR IDs are 24 bits
		}}})
	}
}

// cancel tells the Locator of the commands that their owners cancelled after
// the Locator took them, once each.
func (l *locationSync) cancel() {
	now := l.w.s.clock.Now()
	rows, err := models.CancelledLocationCommands(l.w.s.db, l.w.session, now)
	if err != nil {
		slog.Error("Plugins: cannot list the cancelled location commands", "error", err)
		return
	}
	live := make(map[string]struct{}, len(rows))
	for i := range rows {
		c := &rows[i]
		live[c.ID] = struct{}{}
		if _, done := l.cancelled[c.ID]; done {
			continue
		}
		l.cancelled[c.ID] = struct{}{}
		l.toPlugin(uint32(c.RadioID), true, &pluginv1.ConnectResponse{Message: &pluginv1.ConnectResponse_LocationCommand{LocationCommand: &pluginv1.LocationCommand{ //nolint:gosec // DMR IDs are 24 bits
			Radio: uint32(c.RadioID), Id: c.ID, Action: models.LocationActionCancel, ExpiresAt: c.ExpiresAt.UnixMilli(), //nolint:gosec // DMR IDs are 24 bits
		}}})
	}
	for id := range l.cancelled {
		if _, ok := live[id]; !ok {
			delete(l.cancelled, id)
		}
	}
}

// write stores what the Locator reported since the last write.
func (l *locationSync) write() {
	l.mu.Lock()
	subs, cmds := l.subs, l.cmds
	l.subs, l.cmds = map[uint32]*pluginv1.LocationStatus{}, map[uint32]*pluginv1.LocationStatus{}
	l.mu.Unlock()
	now := l.w.s.clock.Now()
	db := l.w.s.db
	for radio, s := range subs {
		owner, ok, err := models.PositionOwner(db, uint(radio))
		if err != nil || !ok {
			continue
		}
		b, err := locationstatus.Encode(s)
		if err != nil {
			slog.Error("Plugins: cannot encode a location status", "radio", radio, "error", err)
			continue
		}
		if err := models.SaveLocationSubscription(db, uint(radio), owner, b, now); err != nil {
			slog.Error("Plugins: cannot store a location status", "radio", radio, "error", err)
		}
	}
	for radio, s := range cmds {
		cmd, found, err := models.FindLocationCommand(db, uint(radio))
		if err != nil || !found || cmd.ID != s.GetCommandId() {
			continue
		}
		o := &models.LocationCommandOutcome{
			Radio: uint(radio), Owner: cmd.UserID, ID: cmd.ID, Session: l.w.session,
			State: s.GetState(), Detail: s.GetDetail(), SentAt: locationstatus.WallTime(s.GetSentAt()),
		}
		if o.SentAt.IsZero() {
			o.SentAt = now
		}
		if _, err := models.SetLocationCommandOutcome(db, o, now); err != nil {
			slog.Error("Plugins: cannot store a location command outcome", "radio", radio, "error", err)
		}
	}
}
