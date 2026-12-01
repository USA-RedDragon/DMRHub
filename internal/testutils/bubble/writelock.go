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

package bubble

import (
	"context"
	"database/sql"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

// HoldWriteLock returns a func that takes the write lock of a SQLite file
// from a goroutine outside the bubble and lets it go after hold of real
// time. SQLite waits for a lock in a system call of real time, so a
// statement that waits keeps synctest.Wait from returning until the lock
// goes. Call HoldWriteLock outside the bubble and the returned func in it,
// with the file of a database whose driver the test imports.
func HoldWriteLock(t testing.TB, hold time.Duration) func(file string) {
	t.Helper()
	files := make(chan string)
	locked := make(chan struct{})
	ctx := t.Context()
	keep := context.WithoutCancel(ctx)
	go func() {
		var file string
		select {
		case file = <-files:
		case <-ctx.Done():
			return
		}
		other, err := sql.Open("sqlite", file)
		if err != nil {
			t.Errorf("open the database of the lock: %v", err)
			close(locked)
			return
		}
		defer func() { _ = other.Close() }()
		conn, err := other.Conn(keep)
		if err != nil {
			t.Errorf("take a connection for the lock: %v", err)
			close(locked)
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(keep, "BEGIN IMMEDIATE"); err != nil {
			t.Errorf("take the write lock: %v", err)
			close(locked)
			return
		}
		close(locked)
		time.Sleep(hold)
		if _, err := conn.ExecContext(keep, "COMMIT"); err != nil {
			t.Errorf("let the write lock go: %v", err)
		}
	}()
	return func(file string) {
		files <- file
		<-locked
	}
}
