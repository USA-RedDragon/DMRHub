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

package positions

import (
	"net/http"
	"strconv"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/http/api/apimodels"
	"github.com/USA-RedDragon/DMRHub/internal/http/api/utils"
	"github.com/USA-RedDragon/DMRHub/internal/http/ratelimit"
	"github.com/USA-RedDragon/DMRHub/internal/locationstatus"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	subscriptionPostsPerWindow = 10
	subscriptionPostWindow     = time.Minute
)

// SubscriptionLimits caps the commands that a user may send to their radios.
type SubscriptionLimits struct {
	store *ratelimit.GORMStore
}

// NewSubscriptionLimits returns the limit of 10 commands per user and
// minute.
func NewSubscriptionLimits(db *gorm.DB) *SubscriptionLimits {
	return &SubscriptionLimits{store: ratelimit.NewGORMStore(&ratelimit.GORMOptions{DB: db, Rate: subscriptionPostWindow, Limit: subscriptionPostsPerWindow})}
}

// ownedRadio returns the radio of the path when the logged-in user owns it,
// and answers the request otherwise.
func ownedRadio(c *gin.Context) (db *gorm.DB, user models.User, radio uint, ok bool) {
	db, ok = utils.GetDB(c)
	if !ok {
		return nil, models.User{}, 0, false
	}
	user, ok = utils.GetSessionUser(c, db)
	if !ok {
		return nil, models.User{}, 0, false
	}
	radio, ok = radioParam(c)
	if !ok {
		return nil, models.User{}, 0, false
	}
	owner, owned, err := models.RadioIDOwner(db, radio)
	if err != nil {
		failed(c, "cannot find the owner of a radio ID", err)
		return nil, models.User{}, 0, false
	}
	if !owned || owner != user.ID {
		c.JSON(http.StatusNotFound, gin.H{errorKey: "You do not own this radio ID"})
		return nil, models.User{}, 0, false
	}
	return db, user, radio, true
}

// GETSubscription returns the LRRP location subscription of a radio that
// the logged-in user owns, and the manual command that waits or ran last.
func GETSubscription(c *gin.Context) {
	db, user, radio, ok := ownedRadio(c)
	if !ok {
		return
	}
	out, err := subscriptionView(db, user.ID, radio, time.Now())
	if err != nil {
		failed(c, "cannot read a location subscription", err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func subscriptionView(db *gorm.DB, user, radio uint, now time.Time) (apimodels.LocationSubscription, error) {
	out := apimodels.LocationSubscription{RadioID: radio}
	setting, found, err := models.FindPositionSetting(db, radio)
	if err != nil {
		return out, err //nolint:wrapcheck // wrapped by the models
	}
	if found && setting.UserID == user {
		out.Tracking, out.IntervalSeconds = setting.Tracking, uint32(setting.IntervalSeconds) //nolint:gosec // at most an hour
	}
	plugins, err := models.ListPlugins(db)
	if err != nil {
		return out, err //nolint:wrapcheck // wrapped by the models
	}
	for i := range plugins {
		p := &plugins[i]
		if p.Kind == models.PluginBuiltin && p.Builtin == "locator" && p.Enabled && p.Online(now) {
			out.Available = true
		}
	}
	if row, ok, err := models.FindLocationSubscription(db, radio, user); err != nil {
		return out, err //nolint:wrapcheck // wrapped by the models
	} else if ok && out.Tracking {
		out.Subscription = stateView(&row, now)
	}
	cmd, ok, err := models.FindLocationCommand(db, radio)
	if err != nil {
		return out, err //nolint:wrapcheck // wrapped by the models
	}
	if ok && cmd.UserID == user {
		v := commandView(&cmd, now)
		out.Command = &v
		if wait := cmd.ExpiresAt.Sub(now); wait > 0 && v.State != models.LocationCommandQueued && v.State != models.LocationCommandPending {
			out.RetryAfterSeconds = uint32(wait/time.Second) + 1 //nolint:gosec // at most the cooldown
		}
	}
	return out, nil
}

func stateView(row *models.LocationSubscription, now time.Time) *apimodels.LocationSubscriptionState {
	m, err := locationstatus.Decode(row.Snapshot)
	if err != nil {
		return nil
	}
	v := &apimodels.LocationSubscriptionState{
		State: m.GetState(), Detail: m.GetDetail(), IntervalSeconds: m.GetIntervalSeconds(),
		SentAt: millisTime(m.GetSentAt()), AcknowledgedAt: millisTime(m.GetAcknowledgedAt()), ReportedAt: millisTime(m.GetReportedAt()),
	}
	if sub, ok := locationstatus.Subscription(m); ok {
		if state := sub.Status(locationstatus.At(now), locationstatus.Params()); state.String() != v.State {
			v.State = state.String()
			v.Detail = locationstatus.Describe(state, &sub)
		}
	}
	return v
}

func millisTime(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	return &t
}

func commandView(cmd *models.LocationCommand, now time.Time) apimodels.LocationCommandView {
	v := apimodels.LocationCommandView{Action: cmd.Action, State: cmd.State, Detail: cmd.Detail, CreatedAt: cmd.CreatedAt, SentAt: cmd.SentAt}
	if (cmd.State == models.LocationCommandQueued || cmd.State == models.LocationCommandPending) && !now.Before(cmd.ExpiresAt) {
		v.State, v.Detail = models.LocationCommandFailed, "No answer in time"
	}
	return v
}

// POSTSubscription asks the Locator to subscribe, to ask for one position,
// or to unsubscribe for a radio that the logged-in user owns and tracks, or
// withdraws the command that waits. A radio takes one command at a time and
// waits a short while after one ends; a user sends a few a minute.
func POSTSubscription(limits *SubscriptionLimits) gin.HandlerFunc {
	return func(c *gin.Context) {
		db, user, radio, ok := ownedRadio(c)
		if !ok {
			return
		}
		var req apimodels.LocationSubscriptionPost
		if err := c.ShouldBindJSON(&req); err != nil {
			badRequest(c, "Send an action: subscribe, once, unsubscribe or cancel")
			return
		}
		if limits.store.Limit("location-subscription:user:"+strconv.FormatUint(uint64(user.ID), 10), c).RateLimited {
			c.JSON(http.StatusTooManyRequests, gin.H{errorKey: "Too many location commands. Try again in a minute"})
			return
		}
		now := time.Now()
		if req.Action == "cancel" {
			if _, err := models.CancelLocationCommand(db, radio, user.ID, now); err != nil {
				failed(c, "cannot cancel a location command", err)
				return
			}
			respond(c, db, user.ID, radio, http.StatusOK)
			return
		}
		switch req.Action {
		case models.LocationActionSubscribe, models.LocationActionOnce, models.LocationActionUnsubscribe:
		default:
			badRequest(c, "Send an action: subscribe, once, unsubscribe or cancel")
			return
		}
		setting, found, err := models.FindPositionSetting(db, radio)
		if err != nil {
			failed(c, "cannot read a position setting", err)
			return
		}
		if !found || !setting.Tracking || setting.UserID != user.ID {
			c.JSON(http.StatusConflict, gin.H{errorKey: "Turn on position tracking for this radio first"})
			return
		}
		_, queued, err := models.QueueLocationCommand(db, radio, user.ID, req.Action, now)
		if err != nil {
			failed(c, "cannot queue a location command", err)
			return
		}
		if !queued {
			respond(c, db, user.ID, radio, http.StatusTooManyRequests)
			return
		}
		respond(c, db, user.ID, radio, http.StatusAccepted)
	}
}

func respond(c *gin.Context, db *gorm.DB, user, radio uint, status int) {
	out, err := subscriptionView(db, user, radio, time.Now())
	if err != nil {
		failed(c, "cannot read a location subscription", err)
		return
	}
	c.JSON(status, out)
}
