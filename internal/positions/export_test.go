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
	"context"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/aprs"
	"github.com/USA-RedDragon/DMRHub/internal/clock"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
)

// SetClock sets how often g checks its lease and the clock of g.
func SetClock(g *Gateway, every time.Duration, c clock.Clock) {
	g.every, g.clock = every, c
}

// Observe sets the funcs that g calls after each lease check, with
// whether g has an APRS-IS client; after each position, with whether g
// sent it; and with each login reply to its clients. Call it before Start.
func Observe(g *Gateway, refreshed func(connected bool), handled func(p models.Position, sent bool), login func(verified bool)) {
	g.obs = observer{refreshed: refreshed, handled: handled, login: login}
}

// ObserveMessages sets the func that g calls after each APRS message, with
// whether g sent it. Call it before Start.
func ObserveMessages(g *Gateway, message func(m aprs.Message, sent bool)) {
	g.obs.message = message
}

// LeaseKey is the KV key of the APRS-IS lease.
const LeaseKey = leaseKey

// ID returns the lease value of g.
func ID(g *Gateway) string {
	return g.id
}

// Release is release.
func Release(ctx context.Context, g *Gateway) {
	g.release(ctx)
}

// Refresh is refresh.
func Refresh(ctx context.Context, g *Gateway) {
	g.refresh(ctx)
}
