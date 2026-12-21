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

package hub

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/db"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/testutils/memdb"
	"github.com/USA-RedDragon/configulator/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestARefusedReloadLeavesNoEntryFromBeforeIt overlaps two reloads of a
// repeater, as an explicit reload and the reload of a change notice do:
// the first stores after the second began, so its store is refused. The
// entry from before both must not stay readable then.
func TestARefusedReloadLeavesNoEntryFromBeforeIt(t *testing.T) {
	t.Parallel()
	c := newRepeaterCache(clock.Real())
	tg := uint(11)
	now := time.Now()
	c.store(100001, &models.Repeater{TS2DynamicTalkgroupID: &tg}, c.generation(100001), now)

	first := c.bump(100001)
	second := c.bump(100001)
	c.store(100001, &models.Repeater{}, first, now)
	e, ok := c.entries.Load(100001)
	assert.False(t, ok && e.rpt != nil && e.rpt.TS2DynamicTalkgroupID != nil, "the entry from before the reloads stays readable after a refused store")

	c.store(100001, &models.Repeater{}, second, now)
	e, ok = c.entries.Load(100001)
	assert.True(t, ok && e.rpt != nil && e.rpt.TS2DynamicTalkgroupID == nil, "the last reload stores its load")
}

// TestAReloadOfAnotherRepeaterKeepsTheEntryOfARepeater reloads a
// repeater, as its activation does, while the hub reloads another
// repeater, as the activation of a peer does. The reload of the first
// repeater must keep its entry, so that a burst to it does not wait on a
// slow database and get dropped.
func TestAReloadOfAnotherRepeaterKeepsTheEntryOfARepeater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg, err := configulator.New(config.ConfigSchema()).Default()
		require.NoError(t, err)
		memdb.Use(t, &cfg)
		database, err := db.MakeDB(&cfg)
		require.NoError(t, err)
		t.Cleanup(func() {
			sqlDB, _ := database.DB()
			_ = sqlDB.Close()
		})
		require.NoError(t, database.Create(&models.User{ID: 1000001, Callsign: "N0CALL", Username: "n0call", Approved: true}).Error)
		for _, id := range []uint{100001, 200001} {
			require.NoError(t, database.Create(&models.Repeater{
				RepeaterConfiguration: models.RepeaterConfiguration{ID: id},
				OwnerID:               1000001,
				Type:                  models.RepeaterTypeMMDVM,
			}).Error)
		}

		var hold, held atomic.Bool
		entered, release := make(chan struct{}), make(chan struct{})
		require.NoError(t, database.Callback().Query().After("gorm:query").Register("hold_repeater", func(tx *gorm.DB) {
			if hold.Load() && tx.Statement.Table == "repeaters" && held.CompareAndSwap(false, true) {
				close(entered)
				<-release
			}
		}))

		h := NewHub(database, nil, nil, nil)
		t.Cleanup(func() { h.Stop(context.Background()) })
		_, err = h.waitRepeater(100001)
		require.NoError(t, err)
		hold.Store(true)
		reloaded := make(chan struct{})
		go func() {
			h.reloadRepeater(100001)
			close(reloaded)
		}()
		<-entered
		h.reloadRepeater(200001)
		close(release)
		<-reloaded

		e, ok := h.repeaters.entries.Load(100001)
		assert.True(t, ok && e.rpt != nil, "the reload of another repeater dropped the entry of the repeater")
	})
}
