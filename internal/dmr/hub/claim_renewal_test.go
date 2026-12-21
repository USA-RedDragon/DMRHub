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

package hub_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/hub"
	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/configulator/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// takingClaimKV lets another source take a stream claim that has run out
// right before the next renewal of it, as when a renewal comes late and
// the other source comes in between its steps.
type takingClaimKV struct {
	kv.KV
	taker string
	ttl   time.Duration
	take  atomic.Bool
}

func (k *takingClaimKV) takeOver(ctx context.Context, key string) {
	if k.take.CompareAndSwap(true, false) {
		_ = k.Delete(ctx, key)
		_, _ = k.SetNX(ctx, key, k.taker, k.ttl)
	}
}

func (k *takingClaimKV) Expire(ctx context.Context, key string, ttl time.Duration) error {
	k.takeOver(ctx, key)
	return k.KV.Expire(ctx, key, ttl) //nolint:wrapcheck
}

func (k *takingClaimKV) ExpireIfEqual(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	k.takeOver(ctx, key)
	return k.KV.ExpireIfEqual(ctx, key, value, ttl) //nolint:wrapcheck
}

// TestAClaimTakenInARenewalIsNotExtendedOrReportedAsOurs lets another
// source take the claim of a stream between the steps of a renewal, with
// the claim cached as ours and not. The renewal must leave the claim of
// the other source as it is, and report the other source as the owner.
func TestAClaimTakenInARenewalIsNotExtendedOrReportedAsOurs(t *testing.T) {
	t.Parallel()
	for _, owned := range []bool{true, false} {
		t.Run(map[bool]string{true: "cached", false: "read"}[owned], func(t *testing.T) {
			t.Parallel()
			cfg, err := configulator.New(config.ConfigSchema()).Default()
			require.NoError(t, err)
			ctx := context.Background()
			fake := clock.NewFake(time.Unix(0, 0))
			store, err := kv.MakeKV(ctx, &cfg, kv.WithoutCallBound(), kv.WithClock(fake))
			require.NoError(t, err)
			t.Cleanup(func() { _ = store.Close() })
			const ttl = 10 * time.Second
			taking := &takingClaimKV{KV: store, taker: "other/2", ttl: ttl / 2}
			h := hub.NewClaimHub(taking)
			server, repeater, err := h.SharedClaim(ctx, 5, 1, "mine", 1, false, ttl)
			require.NoError(t, err)
			require.Equal(t, "mine", server)
			require.Equal(t, uint(1), repeater)

			taking.take.Store(true)
			server, repeater, err = h.SharedClaim(ctx, 5, 1, "mine", 1, owned, ttl)
			require.NoError(t, err)
			require.False(t, taking.take.Load(), "the other source did not take the claim")
			assert.Equal(t, "other", server, "the claim of another source is reported as ours")
			assert.Equal(t, uint(2), repeater)
			fake.Advance(ttl/2 + time.Millisecond)
			_, err = store.Get(ctx, hub.ClaimKey(5, 1))
			assert.ErrorIs(t, err, kv.ErrNotFound, "the renewal extended the claim of another source")
		})
	}
}
