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

package positions_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/DMRHub/internal/positions"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// interferingKV runs act right before the next renewal of the APRS-IS
// lease, once armed, as when the lease runs out or another replica takes
// it between the steps of a renewal.
type interferingKV struct {
	kv.KV
	armed atomic.Bool
	act   func(ctx context.Context, store kv.KV)
}

func (i *interferingKV) before(ctx context.Context, key string) {
	if key == positions.LeaseKey && i.armed.CompareAndSwap(true, false) {
		i.act(ctx, i.KV)
	}
}

func (i *interferingKV) Expire(ctx context.Context, key string, ttl time.Duration) error {
	i.before(ctx, key)
	return i.KV.Expire(ctx, key, ttl) //nolint:wrapcheck
}

func (i *interferingKV) ExpireIfEqual(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	i.before(ctx, key)
	return i.KV.ExpireIfEqual(ctx, key, value, ttl) //nolint:wrapcheck
}

func (g *gateway) interfering(act func(ctx context.Context, store kv.KV)) (*positions.Gateway, *interferingKV, *[]bool) {
	g.t.Helper()
	store := &interferingKV{KV: g.kv, act: act}
	gw := positions.NewGateway(g.db, g.cfg, store, g.ps, "1.2.3")
	connected := new([]bool)
	positions.Observe(gw, func(c bool) { *connected = append(*connected, c) }, nil, nil)
	g.t.Cleanup(func() { positions.Release(context.Background(), gw) })
	return gw, store, connected
}

// TestALeaseThatRunsOutInARenewalIsTakenAgain lets the lease of the only
// replica run out between the steps of a renewal. No other replica holds
// it, so the replica keeps its APRS-IS client.
func TestALeaseThatRunsOutInARenewalIsTakenAgain(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	gw, store, connected := g.interfering(func(ctx context.Context, s kv.KV) { require.NoError(t, s.Delete(ctx, positions.LeaseKey)) })
	ctx := context.Background()
	positions.Refresh(ctx, gw)
	require.Equal(t, []bool{true}, *connected)

	store.armed.Store(true)
	positions.Refresh(ctx, gw)
	require.False(t, store.armed.Load(), "the lease did not run out in the renewal")
	assert.Equal(t, []bool{true, true}, *connected, "the replica stopped its client though no other replica holds the lease")
	v, err := g.kv.Get(ctx, positions.LeaseKey)
	require.NoError(t, err, "the replica did not take the lease again")
	assert.Equal(t, positions.ID(gw), string(v))
}

// TestARenewalKeepsTheLeaseOfAReplicaThatTookIt lets another replica take
// the lease between the steps of a renewal. This replica must stop its client, so that
// two replicas never log in to APRS-IS together.
func TestARenewalKeepsTheLeaseOfAReplicaThatTookIt(t *testing.T) {
	t.Parallel()
	g := newGateway(t)
	gw, store, connected := g.interfering(func(ctx context.Context, s kv.KV) {
		require.NoError(t, s.Delete(ctx, positions.LeaseKey))
		ok, err := s.SetNX(ctx, positions.LeaseKey, "another replica", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
	})
	ctx := context.Background()
	positions.Refresh(ctx, gw)
	require.Equal(t, []bool{true}, *connected)

	store.armed.Store(true)
	positions.Refresh(ctx, gw)
	require.False(t, store.armed.Load(), "the other replica did not take the lease")
	assert.Equal(t, []bool{true, false}, *connected, "the replica kept its client though another replica holds the lease")
	v, err := g.kv.Get(ctx, positions.LeaseKey)
	require.NoError(t, err)
	assert.Equal(t, "another replica", string(v))
}
