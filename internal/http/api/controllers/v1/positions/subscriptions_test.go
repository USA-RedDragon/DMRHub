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
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/http/api/apimodels"
	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	"github.com/USA-RedDragon/DMRHub/internal/testutils"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) post(jar testutils.CookieJar, path string, body any, out *apimodels.LocationSubscription) int {
	e.t.Helper()
	w := testutils.Do(e.t, e.router, jar, http.MethodPost, path, body)
	if out != nil && (w.Code == http.StatusOK || w.Code == http.StatusAccepted || w.Code == http.StatusTooManyRequests) {
		_ = json.Unmarshal(w.Body.Bytes(), out)
	}
	return w.Code
}

func action(a string) map[string]string { return map[string]string{"action": a} }

func TestOnlyTheOwnerManagesTheSubscription(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.track(owner)
	path := "/api/v1/positions/1000001/subscription"
	otherJar := testutils.Login(t, e.router, "other")
	assert.Equal(t, http.StatusNotFound, e.get(otherJar, path, nil))
	assert.Equal(t, http.StatusNotFound, e.post(otherJar, path, action("once"), nil))
	var rows int64
	require.NoError(t, e.db.Model(&models.LocationCommand{}).Count(&rows).Error)
	assert.Zero(t, rows)
	assert.Equal(t, http.StatusBadRequest, e.post(e.jar, "/api/v1/positions/x/subscription", action("once"), nil))
}

func TestACommandNeedsTracking(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	assert.Equal(t, http.StatusConflict, e.post(e.jar, "/api/v1/positions/1000001/subscription", action("subscribe"), nil))
	e.track(owner)
	assert.Equal(t, http.StatusBadRequest, e.post(e.jar, "/api/v1/positions/1000001/subscription", action("reboot"), nil))
	assert.Equal(t, http.StatusBadRequest, e.post(e.jar, "/api/v1/positions/1000001/subscription", nil, nil))
}

func TestACommandIsQueuedOnceAndTheSecondWaits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.track(owner)
	path := "/api/v1/positions/1000001/subscription"
	var out apimodels.LocationSubscription
	require.Equal(t, http.StatusAccepted, e.post(e.jar, path, action("once"), &out))
	require.NotNil(t, out.Command)
	assert.Equal(t, "queued", out.Command.State)
	assert.True(t, out.Tracking)
	assert.False(t, out.Available, "no Locator runs")

	var second apimodels.LocationSubscription
	require.Equal(t, http.StatusTooManyRequests, e.post(e.jar, path, action("subscribe"), &second))
	require.NotNil(t, second.Command)
	assert.Equal(t, "once", second.Command.Action, "the held command is shown, not the refused one")
	var rows int64
	require.NoError(t, e.db.Model(&models.LocationCommand{}).Count(&rows).Error)
	assert.EqualValues(t, 1, rows, "a refused command is not queued")

	require.Equal(t, http.StatusOK, e.post(e.jar, path, action("cancel"), &out))
	require.NotNil(t, out.Command)
	assert.Equal(t, "cancelled", out.Command.State)
	assert.Positive(t, out.RetryAfterSeconds)
	assert.Equal(t, http.StatusTooManyRequests, e.post(e.jar, path, action("once"), nil), "the cooldown holds after a cancel")
}

func TestAnOverdueCommandIsShownAsFailed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.track(owner)
	path := "/api/v1/positions/1000001/subscription"
	require.Equal(t, http.StatusAccepted, e.post(e.jar, path, action("once"), nil))
	require.NoError(t, e.db.Model(&models.LocationCommand{}).Where("radio_id = ?", owner).Update("expires_at", time.Now().Add(-time.Second)).Error)
	var out apimodels.LocationSubscription
	require.Equal(t, http.StatusOK, e.get(e.jar, path, &out))
	require.NotNil(t, out.Command)
	assert.Equal(t, "failed", out.Command.State)
}

func TestTheSubscriptionShowsTheStoredStateAndStaleness(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.track(owner)
	require.NoError(t, models.SetPositionOptions(e.db, owner, owner, models.PositionOptions{Interval: 10 * time.Minute, Retention: 24 * time.Hour}))
	sent := time.Now().Add(-time.Hour)
	b, err := locationstatus.Encode(&pluginv1.LocationStatus{
		Radio: uint32(owner), RequestId: []byte{1, 2, 3, 4}, IntervalSeconds: 600, State: "reporting",
		SentAt: sent.UnixMilli(), AcknowledgedAt: sent.UnixMilli(), ReportedAt: sent.UnixMilli(),
	})
	require.NoError(t, err)
	require.NoError(t, models.SaveLocationSubscription(e.db, owner, owner, b, time.Now()))
	var out apimodels.LocationSubscription
	require.Equal(t, http.StatusOK, e.get(e.jar, "/api/v1/positions/1000001/subscription", &out))
	require.NotNil(t, out.Subscription)
	assert.Equal(t, "stale", out.Subscription.State)
	assert.Equal(t, uint32(600), out.Subscription.IntervalSeconds)
	assert.Equal(t, uint32(600), out.IntervalSeconds)
	assert.Nil(t, out.Command)

	require.NoError(t, models.SetPositionTracking(e.db, owner, owner, false, time.Now()))
	var off apimodels.LocationSubscription
	require.Equal(t, http.StatusOK, e.get(e.jar, "/api/v1/positions/1000001/subscription", &off))
	assert.Nil(t, off.Subscription, "stopping tracking deletes the subscription")
}

func TestTheCommandsOfAUserAreRateLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.track(owner)
	path := "/api/v1/positions/1000001/subscription"
	codes := map[int]int{}
	for range 12 {
		codes[e.post(e.jar, path, action("cancel"), nil)]++
	}
	assert.Equal(t, 10, codes[http.StatusOK])
	assert.Equal(t, 2, codes[http.StatusTooManyRequests])
}
