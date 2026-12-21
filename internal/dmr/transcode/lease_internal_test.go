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

package transcode

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/configulator/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func leaseStore(t *testing.T) kv.KV {
	t.Helper()
	cfg, err := configulator.New(config.ConfigSchema()).Default()
	require.NoError(t, err)
	store, err := kv.MakeKV(context.Background(), &cfg, kv.WithoutCallBound())
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestARenewalAfterTheTTLTakesTheSlotAgain renews a lease after its slot
// ran out. No other call took the slot, so the call holds it again and a
// second call finds the server full.
func TestARenewalAfterTheTTLTakesTheSlotAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		ls := newLeases(leaseStore(t), ServerConfig{Addr: "ambe:2460", Calls: 1})
		l, ok := ls.take(ctx)
		require.True(t, ok)
		time.Sleep(LeaseTTL + time.Second)
		require.Zero(t, ls.count(ctx), "the slot did not run out")
		l.renew(ctx)
		assert.Equal(t, 1, ls.count(ctx), "the renewal did not take the slot again")
		_, ok = ls.take(ctx)
		assert.False(t, ok, "a second call took the slot of a call that still transcodes")
	})
}

// TestARenewalDoesNotExtendTheSlotOfAnotherCall renews a lease whose slot
// went to another call after it ran out. The slot of the other call must
// run out at its own TTL.
func TestARenewalDoesNotExtendTheSlotOfAnotherCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		ls := newLeases(leaseStore(t), ServerConfig{Addr: "ambe:2460", Calls: 1})
		first, ok := ls.take(ctx)
		require.True(t, ok)
		time.Sleep(LeaseTTL + time.Second)
		_, ok = ls.take(ctx)
		require.True(t, ok, "the other call did not get the slot that ran out")
		time.Sleep(LeaseTTL / 2)
		first.renew(ctx)
		time.Sleep(LeaseTTL/2 + time.Second)
		assert.Zero(t, ls.count(ctx), "the renewal extended the slot of another call")
	})
}

func newHoldingStream(ls *leases) *Stream {
	srv := &server{leases: ls}
	return &Stream{servers: []*server{srv}, refused: &atomic.Uint64{}}
}

// TestACallWhoseSlotWentToAnotherCallStopsUsingTheServer lets another call
// take the only slot of a server after the slot of a call ran out. The
// next burst of the first call finds the server busy, as it would at its
// first burst.
func TestACallWhoseSlotWentToAnotherCallStopsUsingTheServer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		ls := newLeases(leaseStore(t), ServerConfig{Addr: "ambe:2460", Calls: 1})
		st := newHoldingStream(ls)
		require.True(t, st.hold(ctx))
		time.Sleep(LeaseTTL + time.Second)
		_, ok := ls.take(ctx)
		require.True(t, ok)
		time.Sleep(LeaseTTL / 2)
		assert.False(t, st.hold(ctx), "the call kept using a server whose only slot another call holds")
		assert.Equal(t, 1, ls.count(ctx))
		assert.Equal(t, uint64(1), st.refused.Load())
	})
}

// TestACallWhoseSlotWentToAnotherCallMovesToAFreeSlot is the same with a
// second slot that is free, which the call takes.
func TestACallWhoseSlotWentToAnotherCallMovesToAFreeSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		ls := newLeases(leaseStore(t), ServerConfig{Addr: "ambe:2460", Calls: 2})
		st := newHoldingStream(ls)
		require.True(t, st.hold(ctx))
		time.Sleep(LeaseTTL + time.Second)
		_, ok := ls.take(ctx)
		require.True(t, ok)
		time.Sleep(LeaseTTL / 2)
		assert.True(t, st.hold(ctx))
		assert.Equal(t, 2, ls.count(ctx), "the call holds no slot of its own")
		_, ok = ls.take(ctx)
		assert.False(t, ok, "the server takes more calls than its limit")
	})
}
