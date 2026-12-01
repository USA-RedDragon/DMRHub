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
package migration

import (
	"fmt"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/go-gormigrate/gormigrate/v2"
	"gorm.io/gorm"
)

// add_location_subscriptions_migration_202612010100 adds the tables of the
// location subscription of each radio and of its last manual command.
func add_location_subscriptions_migration_202612010100(_ *gorm.DB, _ *config.Config) *gormigrate.Migration {
	type LocationSubscription struct {
		RadioID   uint `gorm:"primaryKey;autoIncrement:false"`
		UserID    uint `gorm:"index"`
		Snapshot  models.Blob
		UpdatedAt time.Time
	}
	type LocationCommand struct {
		RadioID   uint `gorm:"primaryKey;autoIncrement:false"`
		UserID    uint `gorm:"index"`
		ID        string
		Session   string `gorm:"size:32;not null;default:'';index:idx_location_command_dispatch,priority:1"`
		Action    string
		State     string `gorm:"index:idx_location_command_dispatch,priority:2"`
		Detail    string
		CreatedAt time.Time
		SentAt    *time.Time
		ExpiresAt time.Time `gorm:"index:idx_location_command_dispatch,priority:3"`
	}

	return &gormigrate.Migration{
		ID: "202612010100",
		Migrate: func(tx *gorm.DB) error {
			m := tx.Migrator()
			if !m.HasTable(&LocationSubscription{}) {
				if err := m.CreateTable(&LocationSubscription{}); err != nil {
					return fmt.Errorf("could not create the location_subscriptions table: %w", err)
				}
			}
			if !m.HasTable(&LocationCommand{}) {
				if err := m.CreateTable(&LocationCommand{}); err != nil {
					return fmt.Errorf("could not create the location_commands table: %w", err)
				}
			}
			return nil
		},
		Rollback: func(tx *gorm.DB) error {
			if err := tx.Migrator().DropTable(&LocationCommand{}, &LocationSubscription{}); err != nil {
				return fmt.Errorf("could not drop the location tables: %w", err)
			}
			return nil
		},
	}
}
