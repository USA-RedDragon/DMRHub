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

package hub_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/hub"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/lookup"
	"github.com/USA-RedDragon/DMRHub/internal/testutils/bubble"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	slowStatement = 300 * time.Millisecond
	burstPeriod   = 60 * time.Millisecond
)

// slowDB makes every statement of a database take a while when on, or
// wait for release while held.
type slowDB struct {
	on   atomic.Bool
	by   atomic.Int64
	mu   sync.Mutex
	gate chan struct{}
	held atomic.Int64
}

// slowDBs holds the slowDB of each database that registerSlow prepared.
var slowDBs sync.Map //nolint:gochecknoglobals // the slowDB of the database of each test of the process

// hold makes every statement from now on wait for release.
func (s *slowDB) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate == nil {
		s.gate = make(chan struct{})
	}
}

// release lets the held statements go, and holds no more.
func (s *slowDB) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate != nil {
		close(s.gate)
		s.gate = nil
	}
}

func slowDown(t *testing.T, database *gorm.DB) *slowDB {
	t.Helper()
	return slowDownBy(t, database, slowStatement)
}

// slowDownBy returns the slowDB of database, whose statements take d when
// it is on.
func slowDownBy(t *testing.T, database *gorm.DB, d time.Duration) *slowDB {
	t.Helper()
	v, ok := slowDBs.Load(database)
	require.True(t, ok, "the database of the test hub has no slowDB")
	s, _ := v.(*slowDB)
	s.by.Store(int64(d))
	t.Cleanup(s.release)
	return s
}

// registerSlow registers the callbacks of a slowDB on database. gorm
// changes its callbacks without a lock, so they go in before any goroutine
// uses database.
func registerSlow(t testing.TB, database *gorm.DB) {
	t.Helper()
	s := &slowDB{}
	wait := func(*gorm.DB) {
		s.mu.Lock()
		gate := s.gate
		s.mu.Unlock()
		if gate != nil {
			s.held.Add(1)
			<-gate
			s.held.Add(-1)
			return
		}
		if s.on.Load() {
			time.Sleep(time.Duration(s.by.Load()))
		}
	}
	cb := database.Callback()
	require.NoError(t, cb.Query().Before("gorm:query").Register("test:slow_query", wait))
	require.NoError(t, cb.Row().Before("gorm:row").Register("test:slow_row", wait))
	require.NoError(t, cb.Raw().Before("gorm:raw").Register("test:slow_raw", wait))
	require.NoError(t, cb.Create().Before("gorm:create").Register("test:slow_create", wait))
	require.NoError(t, cb.Update().Before("gorm:update").Register("test:slow_update", wait))
	require.NoError(t, cb.Delete().Before("gorm:delete").Register("test:slow_delete", wait))
	slowDBs.Store(database, s)
	t.Cleanup(func() { slowDBs.Delete(database) })
}

type arrival struct {
	server string
	rp     hub.RoutedPacket
	at     time.Time
}

func collect(t testing.TB, handles map[string]*hub.ServerHandle) <-chan arrival {
	out := make(chan arrival, 1000)
	for name, handle := range handles {
		go func() {
			for {
				select {
				case rp, ok := <-handle.Packets:
					if !ok {
						return
					}
					select {
					case out <- arrival{server: name, rp: rp, at: time.Now()}:
					case <-t.Context().Done():
						return
					}
				case <-t.Context().Done():
					return
				}
			}
		}()
	}
	return out
}

func sendStream(h *hub.Hub, dst, stream uint, group bool, n int) []time.Time {
	sent := make([]time.Time, n)
	for i := range n {
		pkt := makeVoicePacket(dst, stream, group, false)
		pkt.Seq = uint(i)
		sent[i] = time.Now()
		h.RoutePacket(context.Background(), pkt, models.RepeaterTypeMMDVM)
		time.Sleep(burstPeriod)
	}
	return sent
}

func worstDelay(t *testing.T, arrivals <-chan arrival, stream uint, sent []time.Time, targets ...string) time.Duration {
	t.Helper()
	got := map[string]int{}
	var worst time.Duration
	within := time.Duration(len(sent))*burstPeriod + 30*time.Second
	for {
		done := true
		for _, target := range targets {
			done = done && got[target] == len(sent)
		}
		if done {
			return worst
		}
		a := bubble.Receive(t, arrivals, within, "stream %d: deliveries %v, want %d on each of %v", stream, got, len(sent), targets)
		if a.rp.Packet.StreamID != stream {
			continue
		}
		target := fmt.Sprintf("%s:%d", a.server, a.rp.RepeaterID)
		if !slices.Contains(targets, target) {
			continue
		}
		got[target]++
		if d := a.at.Sub(sent[a.rp.Packet.Seq]); d > worst {
			worst = d
		}
	}
}

// TestSlowDatabaseHoldsNoBurst starts calls of each kind while the
// database holds every statement, after the hub has routed calls of the
// same kinds once. Routing must not wait on the database: each burst
// reaches its targets while the database holds a statement of the calls,
// and the statements run when the database lets them go.
func TestSlowDatabaseHoldsNoBurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, database := makeTestHub(t)
		slow := slowDown(t, database)
		endLookups := h.HoldLookupWaits()
		t.Cleanup(endLookups)

		seedUser(t, database, testSrcID, "CALLER")
		seedUser(t, database, 1000002, "TARGET")
		seedRepeater(t, database, testRepeaterID, testSrcID)
		seedRepeater(t, database, 100002, 1000002)
		seedTalkgroup(t, database, 1, "TG1")
		var rpt2 models.Repeater
		require.NoError(t, database.First(&rpt2, 100002).Error)
		require.NoError(t, database.Model(&rpt2).Association("TS1StaticTalkgroups").Append(&models.Talkgroup{ID: 1}))
		require.NoError(t, database.Create(&models.Peer{ID: 3002500, OwnerID: testSrcID, Egress: true}).Error)
		require.NoError(t, database.Create(&models.PeerRule{PeerID: 3002500, SubjectIDMin: 1, SubjectIDMax: 9999999}).Error)
		h.PeerChanged(3002500)

		arrivals := collect(t, map[string]*hub.ServerHandle{
			"mmdvm": h.RegisterServer(hub.ServerConfig{Name: models.RepeaterTypeMMDVM, Role: hub.RoleRepeater}),
			"peers": h.RegisterServer(hub.ServerConfig{Name: "openbridge", Role: hub.RolePeer}),
		})
		h.ActivateRepeater(context.Background(), testRepeaterID)
		h.ActivateRepeater(context.Background(), 100002)
		time.Sleep(100 * time.Millisecond)

		const bursts = 8
		calls := []struct {
			name    string
			dst     uint
			group   bool
			targets []string
		}{
			{"group", 1, true, []string{"mmdvm:100002", "peers:3002500"}},
			{"private to a repeater", 100002, false, []string{"mmdvm:100002", "peers:3002500"}},
			{"private to a radio", 1000002, false, []string{"mmdvm:100002", "peers:3002500"}},
		}
		userCall := models.Call{UserID: new(uint(1000002)), RepeaterID: new(uint(100002)), IngressID: 100002, CreatedAt: time.Now()}
		require.NoError(t, database.Create(&userCall).Error)

		stream := uint(70000)
		for _, c := range calls {
			stream++
			worstDelay(t, arrivals, stream, sendStream(h, c.dst, stream, c.group, bursts), c.targets...)
		}
		endLookups()

		slow.hold()
		for _, c := range calls {
			stream++
			worstDelay(t, arrivals, stream, sendStream(h, c.dst, stream, c.group, bursts), c.targets...)
		}
		bubble.Eventually(t, func() bool { return slow.held.Load() > 0 }, time.Minute, 10*time.Millisecond, "the calls ran no statement for the database to hold")
		t.Logf("the calls passed while the database held %d statements", slow.held.Load())
		slow.release()
		bubble.Eventually(t, func() bool { return slow.held.Load() == 0 }, time.Minute, 10*time.Millisecond, "the held statements did not run when the database let them go")
	})
}

func TestAStalledDatabaseHoldsNoBurstOfANewCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, database := makeTestHub(t)
		slow := slowDownBy(t, database, 3*time.Second)

		seedUser(t, database, testSrcID, "CALLER")
		seedUser(t, database, 1000002, "TARGET")
		seedRepeater(t, database, testRepeaterID, testSrcID)
		seedRepeater(t, database, 100002, 1000002)
		require.NoError(t, database.Create(&models.Call{UserID: new(uint(1000002)), RepeaterID: new(uint(100002)), IngressID: 100002, CreatedAt: time.Now()}).Error)
		arrivals := collect(t, map[string]*hub.ServerHandle{
			"mmdvm": h.RegisterServer(hub.ServerConfig{Name: models.RepeaterTypeMMDVM, Role: hub.RoleRepeater}),
		})
		h.ActivateRepeater(context.Background(), 100002)
		time.Sleep(100 * time.Millisecond)

		slow.on.Store(true)
		const stream = 70100
		sent := sendStream(h, 1000002, stream, false, 8)
		var worst time.Duration
		unstall := time.After(4 * time.Second)
		end := time.After(15 * time.Second)
		for waiting := true; waiting; {
			select {
			case a := <-arrivals:
				if a.rp.Packet.StreamID == stream {
					worst = max(worst, a.at.Sub(sent[a.rp.Packet.Seq]))
				}
			case <-unstall:
				slow.on.Store(false)
			case <-end:
				waiting = false
			}
		}
		assert.Less(t, worst, lookup.Wait+slowStatement, "a burst of a call to a radio waited on a stalled database")

		worstDelay(t, arrivals, stream+1, sendStream(h, 1000002, stream+1, false, 8), "mmdvm:100002")
	})
}

// TestAStalledDatabaseRefusesNoRadioForTheOnAirCode sends a call from a
// radio whose owner the hub knows already, while the database stalls the
// read of whether the owner turned the on-air code on. The hub must carry
// the call, as it does when it cannot find the owner, and not refuse it
// as a locked radio.
func TestAStalledDatabaseRefusesNoRadioForTheOnAirCode(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, database := makeTestHub(t)
		slow := slowDownBy(t, database, 3*time.Second)

		seedUser(t, database, testSrcID, "CALLER")
		seedUser(t, database, 1000002, "TARGET")
		seedRepeater(t, database, testRepeaterID, testSrcID)
		seedRepeater(t, database, 100002, 1000002)
		arrivals := collect(t, map[string]*hub.ServerHandle{
			"mmdvm": h.RegisterServer(hub.ServerConfig{Name: models.RepeaterTypeMMDVM, Role: hub.RoleRepeater}),
		})
		h.ActivateRepeater(context.Background(), testRepeaterID)
		h.ActivateRepeater(context.Background(), 100002)
		time.Sleep(100 * time.Millisecond)

		warm := makeVoicePacket(testSrcID, 70200, false, false)
		warm.Src, warm.Repeater = 1000002, 100002
		h.RoutePacket(context.Background(), warm, models.RepeaterTypeMMDVM)
		time.Sleep(time.Second)
		for len(arrivals) > 0 {
			<-arrivals
		}

		slow.on.Store(true)
		const stream = 70201
		sendStream(h, 100002, stream, false, 8)
		got := 0
		unstall := time.After(4 * time.Second)
		end := time.After(15 * time.Second)
		for waiting := true; waiting; {
			select {
			case a := <-arrivals:
				if a.rp.Packet.StreamID == stream {
					got++
				}
			case <-unstall:
				slow.on.Store(false)
			case <-end:
				waiting = false
			}
		}
		assert.Equal(t, 8, got, "a radio of a user without an on-air code was refused while the database stalled")
	})
}

// TestAStalledDatabaseRefusesTheRadiosOfOnAirCodeUsersOnly sends a call
// from a radio, with no unlock, while the database stalls every read. The
// hub forgot its answers for the owner of the radio and the on-air code of
// that user, so it cannot read them. From what it saw before, it must refuse the
// radio of a user with the on-air code on, and carry the radio of a user
// without it.
func TestAStalledDatabaseRefusesTheRadiosOfOnAirCodeUsersOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		enrolled bool
		want     int
	}{{"on-air code on", true, 0}, {"no on-air code", false, 8}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, stalledCallBursts(t, tc.enrolled))
		})
	}
}

func stalledCallBursts(t *testing.T, enrolled bool) int {
	t.Helper()
	got := 0
	synctest.Test(t, func(t *testing.T) {
		h, database := makeTestHub(t)
		slow := slowDownBy(t, database, 3*time.Second)

		seedUser(t, database, testSrcID, "CALLER")
		seedUser(t, database, 1000002, "TARGET")
		if enrolled {
			require.NoError(t, models.SetTOTPSecret(database, testSrcID, "v1:sealed"))
			h.UserChanged(testSrcID)
		}
		seedRepeater(t, database, testRepeaterID, testSrcID)
		seedRepeater(t, database, 100002, 1000002)
		arrivals := collect(t, map[string]*hub.ServerHandle{
			"mmdvm": h.RegisterServer(hub.ServerConfig{Name: models.RepeaterTypeMMDVM, Role: hub.RoleRepeater}),
		})
		h.ActivateRepeater(context.Background(), testRepeaterID)
		h.ActivateRepeater(context.Background(), 100002)
		time.Sleep(100 * time.Millisecond)

		sendStream(h, 100002, 70300, false, 2)
		time.Sleep(time.Second)
		h.ForgetOwnerAnswers(testSrcID)
		for len(arrivals) > 0 {
			<-arrivals
		}

		slow.on.Store(true)
		const stream = 70301
		sendStream(h, 100002, stream, false, 8)
		got = 0
		unstall := time.After(4 * time.Second)
		end := time.After(15 * time.Second)
		for waiting := true; waiting; {
			select {
			case a := <-arrivals:
				if a.rp.Packet.StreamID == stream {
					got++
				}
			case <-unstall:
				slow.on.Store(false)
			case <-end:
				waiting = false
			}
		}
	})
	return got
}
