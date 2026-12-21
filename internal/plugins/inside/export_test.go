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

package inside

import (
	"context"
	"time"
)

// LeaseKey is leaseKey for the tests.
func LeaseKey(id uint) string {
	return leaseKey(id)
}

// OnReconcile makes m call fn after each pass of its reconcile, with the
// time on its clock at which the pass started.
func OnReconcile(m *Manager, fn func(time.Time)) {
	m.reconciled.Store(&fn)
}

// Hold is hold for the tests.
func Hold(ctx context.Context, m *Manager, id uint) bool {
	return m.hold(ctx, id)
}
