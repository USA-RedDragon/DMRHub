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
	"net"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/clock"
)

// SetClock makes the streams that s opens later measure the time left in
// the budget of a burst on c.
func SetClock(s *Service, c clock.Clock) {
	tm := *s.timing.Load()
	tm.clock = c
	s.timing.Store(&tm)
}

// StreamNow returns the time on the clock of s.
func StreamNow(s *Stream) time.Time {
	return s.clock.Now()
}

// LoseSlot makes the call of st lose its slot on its server without
// another call holding it yet, and lets its next burst renew the lease.
func LoseSlot(ctx context.Context, st *Stream) error {
	st.lease.renewed = time.Time{}
	return st.lease.ls.kv.Delete(ctx, st.lease.key) //nolint:wrapcheck
}

// MarkFailing makes st record failures of its AMBE server.
func MarkFailing(st *Stream) {
	st.failing, st.stale = true, true
}

// Failing reports the failures that st records of its AMBE server.
func Failing(st *Stream) (failing, stale bool) {
	return st.failing, st.stale
}

// AMBEConn returns the connection of st to its AMBE server.
func AMBEConn(st *Stream) net.Conn {
	return st.conn
}
