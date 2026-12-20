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

package testutils_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/db"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/calltracker"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/hub"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/lookup"
	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/DMRHub/internal/pubsub"
	"github.com/USA-RedDragon/DMRHub/internal/testutils"
	"github.com/USA-RedDragon/DMRHub/internal/testutils/memdb"
	"github.com/USA-RedDragon/configulator/v2"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// TestRequireGroupBurstOutwaitsASlowTalkgroupLookup has the lookup of a
// new talkgroup take longer than lookup.Wait, as on a loaded machine. The
// one burst that RequireGroupBurst routes must still reach the repeater.
func TestRequireGroupBurstOutwaitsASlowTalkgroupLookup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg, err := configulator.New(config.ConfigSchema()).Default()
		require.NoError(t, err)
		memdb.Use(t, &cfg)
		database, err := db.MakeDB(&cfg)
		require.NoError(t, err)
		ps, err := pubsub.MakePubSub(context.Background(), &cfg)
		require.NoError(t, err)
		kvStore, err := kv.MakeKV(context.Background(), &cfg, kv.WithoutCallBound())
		require.NoError(t, err)
		ct := calltracker.NewCallTracker(database, ps, kvStore)
		h := hub.NewHub(database, kvStore, ps, ct)
		t.Cleanup(func() {
			h.Stop(context.Background())
			ct.Stop()
			sqlDB, _ := database.DB()
			_ = sqlDB.Close()
			_ = ps.Close()
			_ = kvStore.Close()
		})

		const id, tg = uint(300999901), uint(91)
		require.NoError(t, database.Create(&models.User{ID: 3009999, Callsign: "N0CALL", Username: "n0call", Approved: true}).Error)
		require.NoError(t, database.Create(&models.Talkgroup{ID: tg, Name: "TG91"}).Error)
		require.NoError(t, database.Create(&models.Repeater{
			RepeaterConfiguration: models.RepeaterConfiguration{ID: id, Callsign: "N0CALL"},
			OwnerID:               3009999,
			Type:                  models.RepeaterTypeMMDVM,
			TS1StaticTalkgroups:   []models.Talkgroup{{ID: tg}},
		}).Error)

		var armed atomic.Bool
		open := make(chan struct{})
		require.NoError(t, database.Callback().Query().After("gorm:query").Register("test:slow_talkgroups", func(tx *gorm.DB) {
			if armed.Load() && tx.Statement.Table == "talkgroups" {
				<-open
			}
		}))

		delivery := testutils.NewHubDelivery(t, h)
		h.ActivateRepeater(context.Background(), id)
		synctest.Wait()
		armed.Store(true)
		go func() {
			time.Sleep(2 * lookup.Wait)
			close(open)
		}()
		delivery.RequireGroupBurst(t, tg, id)
	})
}
