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
//
// The source code is available at <https://github.com/USA-RedDragon/DMRHub>

package inside_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/DMRHub/internal/plugins/inside"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// takingKV lets another replica take a plugin lease that has run out right
// before the next renewal of it, as when a renewal comes late and the
// other replica comes in between its steps.
type takingKV struct {
	kv.KV
	taker string
	ttl   time.Duration
	take  atomic.Bool
}

func (k *takingKV) takeOver(ctx context.Context, key string) {
	if k.take.CompareAndSwap(true, false) {
		_ = k.Delete(ctx, key)
		_, _ = k.SetNX(ctx, key, k.taker, k.ttl)
	}
}

func (k *takingKV) Expire(ctx context.Context, key string, ttl time.Duration) error {
	k.takeOver(ctx, key)
	return k.KV.Expire(ctx, key, ttl) //nolint:wrapcheck
}

func (k *takingKV) ExpireIfEqual(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	k.takeOver(ctx, key)
	return k.KV.ExpireIfEqual(ctx, key, value, ttl) //nolint:wrapcheck
}

func TestAHolderWhoseLeaseWasTakenInARenewalDoesNotExtendIt(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Now())
	c := newClusterOn(t, fake)
	timing := fast()
	taking := &takingKV{KV: c.kv, taker: "b", ttl: timing.Lease / 2}
	m := inside.NewManager(inside.Deps{KV: taking, Instance: "a", Timing: timing, Clock: fake})
	ctx := context.Background()
	require.True(t, inside.Hold(ctx, m, 7))

	taking.take.Store(true)
	assert.False(t, inside.Hold(ctx, m, 7), "the holder reports the lease of another replica as its own")
	require.False(t, taking.take.Load(), "the other replica did not take the lease")
	v, err := c.kv.Get(ctx, inside.LeaseKey(7))
	require.NoError(t, err)
	assert.Equal(t, "b", string(v))
	fake.Advance(timing.Lease/2 + time.Millisecond)
	_, err = c.kv.Get(ctx, inside.LeaseKey(7))
	assert.ErrorIs(t, err, kv.ErrNotFound, "the holder extended the lease of another replica")
}
