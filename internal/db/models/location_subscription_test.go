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

package models_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const (
	locRadio = 3002068
	locOwner = 3002068
	locOther = 3002198
)

func locNow() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }

func TestQueueLocationCommandCooldown(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		first, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, models.LocationCommandQueued, first.State)
		assert.Equal(t, locNow().Add(models.LocationCommandLifetime), first.ExpiresAt)

		held, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionSubscribe, locNow().Add(time.Second))
		require.NoError(t, err)
		require.False(t, ok, "a second command while the first waits")
		assert.Equal(t, first.ID, held.ID)
		assert.Equal(t, models.LocationActionOnce, held.Action)

		var rows int64
		require.NoError(t, database.Model(&models.LocationCommand{}).Count(&rows).Error)
		assert.EqualValues(t, 1, rows)

		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionSubscribe, locNow().Add(models.LocationCommandLifetime-time.Second))
		require.NoError(t, err)
		assert.False(t, ok, "right before it expires")
		second, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionSubscribe, locNow().Add(models.LocationCommandLifetime))
		require.NoError(t, err)
		require.True(t, ok, "when it expires")
		assert.NotEqual(t, first.ID, second.ID)
		stored, found, err := models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, second.ID, stored.ID)
		assert.Equal(t, models.LocationActionSubscribe, stored.Action)
		assert.Empty(t, stored.Session)
		assert.Nil(t, stored.SentAt)
	})
}

func TestLocationCommandCooldownAfterAnOutcome(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		cmd, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionSubscribe, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		done := locNow().Add(5 * time.Second)
		o := &models.LocationCommandOutcome{Radio: locRadio, Owner: locOwner, ID: cmd.ID, Session: "", State: models.LocationCommandAccepted}
		changed, err := models.SetLocationCommandOutcome(database, o, done)
		require.NoError(t, err)
		require.True(t, changed)

		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, done.Add(models.LocationCommandCooldown-time.Second))
		require.NoError(t, err)
		assert.False(t, ok, "during the cooldown")
		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, done.Add(models.LocationCommandCooldown))
		require.NoError(t, err)
		assert.True(t, ok, "after the cooldown")
	})
}

func TestLocationCommandOfAnotherOwnerIsReplaced(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		_, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		next, ok, err := models.QueueLocationCommand(database, locRadio, locOther, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok, "the radio belongs to another user now")
		assert.Equal(t, uint(locOther), next.UserID)
		_, ok, err = models.QueueLocationCommand(database, locRadio, locOther, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		assert.False(t, ok)
	})
}

func TestLocationCommandsAtOnceQueueOne(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		const callers = 12
		race := func(radio uint, at time.Time) int {
			var queued atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range callers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, ok, err := models.QueueLocationCommand(database, radio, locOwner, models.LocationActionOnce, at)
					assert.NoError(t, err)
					if ok {
						queued.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()
			return int(queued.Load())
		}
		assert.Equal(t, 1, race(locRadio, locNow()), "a radio with no command")
		assert.Equal(t, 1, race(locRadio, locNow().Add(models.LocationCommandLifetime+time.Second)), "a radio whose command expired")
		var rows int64
		require.NoError(t, database.Model(&models.LocationCommand{}).Where("radio_id = ?", locRadio).Count(&rows).Error)
		assert.EqualValues(t, 1, rows)
	})
}

func TestCancelLocationCommand(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		cancelled, err := models.CancelLocationCommand(database, locRadio, locOwner, locNow())
		require.NoError(t, err)
		assert.False(t, cancelled, "no command")
		_, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionUnsubscribe, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		cancelled, err = models.CancelLocationCommand(database, locRadio, locOther, locNow())
		require.NoError(t, err)
		assert.False(t, cancelled, "another user")
		cancelled, err = models.CancelLocationCommand(database, locRadio, locOwner, locNow())
		require.NoError(t, err)
		assert.True(t, cancelled)
		cmd, _, err := models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		assert.Equal(t, models.LocationCommandCancelled, cmd.State)
		cancelled, err = models.CancelLocationCommand(database, locRadio, locOwner, locNow())
		require.NoError(t, err)
		assert.False(t, cancelled, "an ended command")
		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow().Add(models.LocationCommandCooldown))
		require.NoError(t, err)
		assert.True(t, ok, "after the cooldown of the cancel")
	})
}

func seedLocator(t *testing.T, database *gorm.DB, session string) models.Plugin {
	t.Helper()
	require.NoError(t, database.Create(&models.User{ID: locOwner, Callsign: "N0CALL", Username: "owner", Approved: true}).Error)
	require.NoError(t, models.SetPositionTracking(database, locOwner, locRadio, true, locNow().Add(-time.Hour)))
	p := models.Plugin{Name: "Location", TokenHash: []byte("0123456789abcdef0123456789abcdef"), TokenCreatedAt: locNow(), Enabled: true, Session: session, Builtin: "locator", Kind: models.PluginBuiltin}
	require.NoError(t, database.Omit("Ranges", "Hosts").Create(&p).Error)
	return p
}

func TestClaimLocationCommands(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		p := seedLocator(t, database, "session-a")
		cmd, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)

		got, err := models.ClaimLocationCommands(database, p.ID, "session-b", locNow(), 8)
		require.NoError(t, err)
		assert.Empty(t, got, "a replaced session claims nothing")
		got, err = models.ClaimLocationCommands(database, p.ID, "session-a", locNow().Add(models.LocationCommandLifetime), 8)
		require.NoError(t, err)
		assert.Empty(t, got, "an expired command")
		got, err = models.ClaimLocationCommands(database, p.ID, "session-a", locNow(), 8)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, cmd.ID, got[0].ID)
		assert.Equal(t, "session-a", got[0].Session)
		got, err = models.ClaimLocationCommands(database, p.ID, "session-a", locNow(), 8)
		require.NoError(t, err)
		assert.Empty(t, got, "a command is claimed once")

		o := &models.LocationCommandOutcome{Radio: locRadio, Owner: locOwner, ID: cmd.ID, Session: "session-b", State: models.LocationCommandFailed}
		changed, err := models.SetLocationCommandOutcome(database, o, locNow())
		require.NoError(t, err)
		assert.False(t, changed, "the outcome of another session")
		o.Session, o.State, o.SentAt = "session-a", models.LocationCommandPending, locNow().Add(time.Second)
		changed, err = models.SetLocationCommandOutcome(database, o, locNow().Add(time.Second))
		require.NoError(t, err)
		require.True(t, changed)
		stored, _, err := models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		assert.Equal(t, models.LocationCommandPending, stored.State)
		require.NotNil(t, stored.SentAt)
		assert.Equal(t, locNow().Add(time.Second).Unix(), stored.SentAt.Unix())
		assert.Equal(t, locNow().Add(time.Second+models.LocationCommandAnswerWait).Unix(), stored.ExpiresAt.Unix())

		require.NoError(t, models.FailLocationCommands(database, "session-a", "gone", locNow().Add(2*time.Second)))
		stored, _, err = models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		assert.Equal(t, models.LocationCommandFailed, stored.State)
		assert.Equal(t, "gone", stored.Detail)
		o.State = models.LocationCommandAccepted
		changed, err = models.SetLocationCommandOutcome(database, o, locNow())
		require.NoError(t, err)
		assert.False(t, changed, "an outcome after the command ended")
	})
}

func TestCancelledLocationCommandsOfASession(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		p := seedLocator(t, database, "session-a")
		_, ok, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		cancelled, err := models.CancelLocationCommand(database, locRadio, locOwner, locNow())
		require.NoError(t, err)
		require.True(t, cancelled)
		got, err := models.CancelledLocationCommands(database, "session-a", locNow())
		require.NoError(t, err)
		assert.Empty(t, got, "a command that no Locator took has nobody to tell")

		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow().Add(models.LocationCommandCooldown))
		require.NoError(t, err)
		require.True(t, ok)
		later := locNow().Add(models.LocationCommandCooldown)
		claimed, err := models.ClaimLocationCommands(database, p.ID, "session-a", later, 8)
		require.NoError(t, err)
		require.Len(t, claimed, 1)
		cmd := claimed[0]
		cancelled, err = models.CancelLocationCommand(database, locRadio, locOwner, later)
		require.NoError(t, err)
		require.True(t, cancelled)

		got, err = models.CancelledLocationCommands(database, "session-b", later)
		require.NoError(t, err)
		assert.Empty(t, got, "another session")
		got, err = models.CancelledLocationCommands(database, "session-a", later)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, cmd.ID, got[0].ID)
		got, err = models.CancelledLocationCommands(database, "session-a", later.Add(models.LocationCommandCooldown))
		require.NoError(t, err)
		assert.Empty(t, got, "after the cooldown")
	})
}

func TestClaimSkipsARadioThatIsNotTrackedByTheSender(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		p := seedLocator(t, database, "session-a")
		_, ok, err := models.QueueLocationCommand(database, locRadio, locOther, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		got, err := models.ClaimLocationCommands(database, p.ID, "session-a", locNow(), 8)
		require.NoError(t, err)
		assert.Empty(t, got, "a command of a user who does not own the radio")
		require.NoError(t, models.SetPositionTracking(database, locOwner, locRadio, false, locNow()))
		_, ok, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.True(t, ok)
		got, err = models.ClaimLocationCommands(database, p.ID, "session-a", locNow(), 8)
		require.NoError(t, err)
		assert.Empty(t, got, "a radio that is not tracked")
	})
}

func TestLocationSubscriptionRows(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		seedLocator(t, database, "s")
		require.NoError(t, models.SaveLocationSubscription(database, locRadio, locOwner, []byte{1, 2, 3}, locNow()))
		require.NoError(t, models.SaveLocationSubscription(database, locRadio, locOwner, []byte{4, 5, 0, 6}, locNow().Add(time.Second)))
		row, ok, err := models.FindLocationSubscription(database, locRadio, locOwner)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, models.Blob{4, 5, 0, 6}, row.Snapshot)
		_, ok, err = models.FindLocationSubscription(database, locRadio, locOther)
		require.NoError(t, err)
		assert.False(t, ok, "another user")
		all, err := models.TrackedLocationSubscriptions(database)
		require.NoError(t, err)
		assert.Len(t, all, 1)

		_, _, err = models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.NoError(t, models.DeleteLocationState(database, locRadio))
		_, ok, err = models.FindLocationSubscription(database, locRadio, locOwner)
		require.NoError(t, err)
		assert.False(t, ok)
		_, ok, err = models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		assert.False(t, ok)
	})
}

func TestTurningTrackingOffDeletesTheLocationRows(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		seedLocator(t, database, "s")
		require.NoError(t, models.SaveLocationSubscription(database, locRadio, locOwner, []byte{1}, locNow()))
		_, _, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.NoError(t, models.SetPositionTracking(database, locOwner, locRadio, false, locNow()))
		_, ok, err := models.FindLocationSubscription(database, locRadio, locOwner)
		require.NoError(t, err)
		assert.False(t, ok)
		_, ok, err = models.FindLocationCommand(database, locRadio)
		require.NoError(t, err)
		assert.False(t, ok)
	})
}

func TestDeletingAUserDeletesTheirLocationRows(t *testing.T) {
	t.Parallel()
	forAllBackends(t, func(t *testing.T, database *gorm.DB) {
		seedLocator(t, database, "s")
		require.NoError(t, models.SaveLocationSubscription(database, locRadio, locOwner, []byte{1}, locNow()))
		_, _, err := models.QueueLocationCommand(database, locRadio, locOwner, models.LocationActionOnce, locNow())
		require.NoError(t, err)
		require.NoError(t, models.DeleteUser(database, locOwner))
		var rows int64
		require.NoError(t, database.Model(&models.LocationSubscription{}).Count(&rows).Error)
		assert.Zero(t, rows)
		require.NoError(t, database.Model(&models.LocationCommand{}).Count(&rows).Error)
		assert.Zero(t, rows)
	})
}
