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

package models

import (
	"crypto/rand"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The actions of a LocationCommand.
const (
	// LocationActionSubscribe sends the triggered location request of the
	// radio again, or starts it.
	LocationActionSubscribe = "subscribe"
	// LocationActionOnce asks the radio for one position.
	LocationActionOnce = "once"
	// LocationActionUnsubscribe stops the triggered location request of
	// the radio.
	LocationActionUnsubscribe = "unsubscribe"
	// LocationActionCancel is the action of the message that tells the
	// Locator that the owner cancelled the command with the same ID. It is
	// no action of a queued command.
	LocationActionCancel = "cancel"
)

// The states of a LocationCommand.
const (
	// LocationCommandQueued is a command that no Locator took yet.
	LocationCommandQueued = "queued"
	// LocationCommandPending is a command that the Locator sent to the
	// radio, which did not answer yet.
	LocationCommandPending = "pending"
	// LocationCommandAccepted is a command that the radio accepted.
	LocationCommandAccepted = "accepted"
	// LocationCommandReported is a one-time request that the radio
	// answered with a position.
	LocationCommandReported = "reported"
	// LocationCommandStopped is an unsubscribe that the radio accepted.
	LocationCommandStopped = "stopped"
	// LocationCommandFailed is a command that failed or ran out of time.
	LocationCommandFailed = "failed"
	// LocationCommandCancelled is a command that its owner cancelled.
	LocationCommandCancelled = "cancelled"
)

const (
	// LocationCommandLifetime is how long a command waits for a Locator
	// to take it, and for a route to its radio.
	LocationCommandLifetime = 10 * time.Minute
	// LocationCommandAnswerWait is how long a command that was sent
	// waits for the answer of its radio.
	LocationCommandAnswerWait = time.Minute
	// LocationCommandCooldown is how long after a command ended its radio
	// takes no other command.
	LocationCommandCooldown = 30 * time.Second
)

const (
	colState     = "state"
	colDetail    = "detail"
	colSession   = "session"
	colSentAt    = "sent_at"
	colUserID    = "user_id"
	colExpiresAt = "expires_at"
)

// LocationSubscription holds the last state that the Locator reported of the
// triggered location request of a radio, for the owner who tracks it.
type LocationSubscription struct {
	RadioID uint `gorm:"primaryKey;autoIncrement:false"`
	UserID  uint `gorm:"index"`
	// Snapshot is a pluginv1.LocationStatus in the protobuf wire format.
	Snapshot Blob
	// UpdatedAt is when the hub stored the snapshot.
	UpdatedAt time.Time
}

// LocationCommand is the last manual location command of a radio. A radio has at
// most one row, so that it takes one command at a time.
type LocationCommand struct {
	RadioID uint `gorm:"primaryKey;autoIncrement:false" json:"-"`
	UserID  uint `gorm:"index" json:"-"`
	// ID names the command in the messages to the Locator.
	ID string `json:"-"`
	// Session is the session of the Locator plugin that took the command,
	// or empty while it is queued.
	Session string `gorm:"size:32;not null;default:'';index:idx_location_command_dispatch,priority:1" json:"-"`
	Action  string `json:"action"`
	State   string `gorm:"index:idx_location_command_dispatch,priority:2" json:"state"`
	Detail  string `json:"detail,omitempty"`
	// CreatedAt is when the owner queued the command.
	CreatedAt time.Time  `json:"created_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	// ExpiresAt is when a queued or pending command fails, and for a
	// command that ended, when its radio takes the next one.
	ExpiresAt time.Time `gorm:"index:idx_location_command_dispatch,priority:3" json:"-"`
}

// QueueLocationCommand queues a command of action for the radio, which the
// user owner owns, and reports whether it did. A radio takes one command at
// a time: it is not queued, and the command that holds the radio is
// returned, while an earlier command of the same user has not expired or
// ended and cooled down. The check and the write are one statement each,
// so that two requests at once queue one command on every database: a
// conditional UPDATE of the row of the radio, else an INSERT that does
// nothing on a conflict, with the rows affected telling which of them won.
func QueueLocationCommand(db *gorm.DB, radio, owner uint, action string, now time.Time) (LocationCommand, bool, error) {
	now = now.UTC()
	cmd := LocationCommand{
		RadioID: radio, UserID: owner, ID: rand.Text(), Action: action,
		State: LocationCommandQueued, CreatedAt: now, ExpiresAt: now.Add(LocationCommandLifetime),
	}
	reuse := db.Model(&LocationCommand{}).Where("radio_id = ? AND (expires_at <= ? OR user_id <> ?)", radio, now, owner).
		Updates(map[string]any{
			colUserID: owner, "id": cmd.ID, colSession: "", "action": action, colState: cmd.State,
			colDetail: "", "created_at": cmd.CreatedAt, colSentAt: nil, colExpiresAt: cmd.ExpiresAt,
		})
	if reuse.Error != nil {
		return LocationCommand{}, false, fmt.Errorf("could not reuse the location command of %d: %w", radio, reuse.Error)
	}
	if reuse.RowsAffected > 0 {
		return cmd, true, nil
	}
	insert := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&cmd)
	if insert.Error != nil {
		return LocationCommand{}, false, fmt.Errorf("could not queue the location command of %d: %w", radio, insert.Error)
	}
	if insert.RowsAffected > 0 {
		return cmd, true, nil
	}
	held, _, err := FindLocationCommand(db, radio)
	return held, false, err
}

// FindLocationCommand returns the command of the radio, and false when it
// has none.
func FindLocationCommand(db *gorm.DB, radio uint) (LocationCommand, bool, error) {
	var rows []LocationCommand
	if err := db.Where("radio_id = ?", radio).Limit(1).Find(&rows).Error; err != nil {
		return LocationCommand{}, false, fmt.Errorf("could not read the location command of %d: %w", radio, err)
	}
	if len(rows) == 0 {
		return LocationCommand{}, false, nil
	}
	return rows[0], true, nil
}

// CancelLocationCommand ends the queued or pending command of the radio
// that the user owner queued, as cancelled by its owner, and frees the radio
// for the next command after the cooldown. It reports whether there was one.
func CancelLocationCommand(db *gorm.DB, radio, owner uint, now time.Time) (bool, error) {
	now = now.UTC()
	res := db.Model(&LocationCommand{}).
		Where("radio_id = ? AND user_id = ? AND state IN ?", radio, owner, []string{LocationCommandQueued, LocationCommandPending}).
		Updates(map[string]any{colState: LocationCommandCancelled, colDetail: "Cancelled", colExpiresAt: now.Add(LocationCommandCooldown)})
	if res.Error != nil {
		return false, fmt.Errorf("could not cancel the location command of %d: %w", radio, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// ClaimLocationCommands gives the queued commands of the radios that are
// tracked, oldest first, at most limit, to the session of the plugin
// pluginID, and returns them. Each claim is one conditional UPDATE, which
// holds only while the plugin still has that session, so that two Locators
// take no command twice and a replaced Locator takes none.
func ClaimLocationCommands(db *gorm.DB, pluginID uint, session string, now time.Time, limit int) ([]LocationCommand, error) {
	now = now.UTC()
	var queued []LocationCommand
	err := db.Model(&LocationCommand{}).
		Joins("JOIN position_settings ON position_settings.radio_id = location_commands.radio_id AND position_settings.user_id = location_commands.user_id").
		Where("position_settings.tracking = ? AND location_commands.state = ? AND location_commands.session = '' AND location_commands.expires_at > ?", true, LocationCommandQueued, now).
		Order("location_commands.created_at").Limit(limit).Find(&queued).Error
	if err != nil {
		return nil, fmt.Errorf("could not list the queued location commands: %w", err)
	}
	var claimed []LocationCommand
	for i := range queued {
		cmd := &queued[i]
		owner, owned, err := RadioIDOwner(db, cmd.RadioID)
		if err != nil {
			return claimed, err
		}
		if !owned || owner != cmd.UserID {
			continue
		}
		active := db.Model(&Plugin{}).Select("id").Where("id = ? AND session = ? AND enabled = ?", pluginID, session, true)
		res := db.Model(&LocationCommand{}).
			Where("radio_id = ? AND id = ? AND session = '' AND state = ? AND EXISTS (?)", cmd.RadioID, cmd.ID, LocationCommandQueued, active).
			Update(colSession, session)
		if res.Error != nil {
			return claimed, fmt.Errorf("could not claim the location command of %d: %w", cmd.RadioID, res.Error)
		}
		if res.RowsAffected > 0 {
			cmd.Session = session
			claimed = append(claimed, *cmd)
		}
	}
	return claimed, nil
}

// CancelledLocationCommands returns the commands that their owners cancelled
// after the Locator of session took them, and that have not cooled down, so
// that the Locator can drop those it has not sent yet.
func CancelledLocationCommands(db *gorm.DB, session string, now time.Time) ([]LocationCommand, error) {
	var rows []LocationCommand
	err := db.Where("session = ? AND state = ? AND expires_at > ?", session, LocationCommandCancelled, now.UTC()).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("could not list the cancelled location commands: %w", err)
	}
	return rows, nil
}

// LocationCommandOutcome is what the Locator of a session reported of a
// command.
type LocationCommandOutcome struct {
	// Radio, Owner, ID and Session name the command.
	Radio, Owner uint
	ID, Session  string
	// State is the reported state, such as LocationCommandPending, and
	// Detail the text for the owner.
	State, Detail string
	// SentAt is when the Locator sent the request to the radio, for a
	// pending command.
	SentAt time.Time
}

// SetLocationCommandOutcome records o. A command that is not queued or
// pending any more, or that another session took, is left as it is. It
// reports whether it changed one.
func SetLocationCommandOutcome(db *gorm.DB, o *LocationCommandOutcome, now time.Time) (bool, error) {
	now = now.UTC()
	fields := map[string]any{colState: o.State, colDetail: o.Detail}
	if o.State == LocationCommandPending {
		fields[colSentAt] = o.SentAt.UTC()
		fields[colExpiresAt] = now.Add(LocationCommandAnswerWait)
	} else {
		fields[colExpiresAt] = now.Add(LocationCommandCooldown)
	}
	res := db.Model(&LocationCommand{}).
		Where("radio_id = ? AND user_id = ? AND id = ? AND session = ? AND state IN ?", o.Radio, o.Owner, o.ID, o.Session, []string{LocationCommandQueued, LocationCommandPending}).
		Updates(fields)
	if res.Error != nil {
		return false, fmt.Errorf("could not record the location command of %d: %w", o.Radio, res.Error)
	}
	return res.RowsAffected > 0, nil
}

// FailLocationCommands fails the queued and pending commands that session
// took, with detail, for a Locator that went away; each radio takes the next
// command after the cooldown.
func FailLocationCommands(db *gorm.DB, session, detail string, now time.Time) error {
	err := db.Model(&LocationCommand{}).
		Where("session = ? AND state IN ?", session, []string{LocationCommandQueued, LocationCommandPending}).
		Updates(map[string]any{colState: LocationCommandFailed, colDetail: detail, colExpiresAt: now.UTC().Add(LocationCommandCooldown)}).Error
	if err != nil {
		return fmt.Errorf("could not fail the location commands of a session: %w", err)
	}
	return nil
}

// FindLocationSubscription returns the stored state of the triggered
// location request of the radio for the user, and false when there is none.
func FindLocationSubscription(db *gorm.DB, radio, user uint) (LocationSubscription, bool, error) {
	var rows []LocationSubscription
	if err := db.Where("radio_id = ? AND user_id = ?", radio, user).Limit(1).Find(&rows).Error; err != nil {
		return LocationSubscription{}, false, fmt.Errorf("could not read the location subscription of %d: %w", radio, err)
	}
	if len(rows) == 0 {
		return LocationSubscription{}, false, nil
	}
	return rows[0], true, nil
}

// SaveLocationSubscription stores the snapshot of the triggered location
// request of the radio for the user, in place of the one before.
func SaveLocationSubscription(db *gorm.DB, radio, user uint, snapshot []byte, now time.Time) error {
	row := LocationSubscription{RadioID: radio, UserID: user, Snapshot: snapshot, UpdatedAt: now.UTC()}
	err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error
	if err != nil {
		return fmt.Errorf("could not store the location subscription of %d: %w", radio, err)
	}
	return nil
}

// TrackedLocationSubscriptions returns the stored states of the radios whose
// owner tracks them, for a Locator that connects.
func TrackedLocationSubscriptions(db *gorm.DB) ([]LocationSubscription, error) {
	var rows []LocationSubscription
	err := db.Model(&LocationSubscription{}).
		Joins("JOIN position_settings ON position_settings.radio_id = location_subscriptions.radio_id AND position_settings.user_id = location_subscriptions.user_id").
		Where("position_settings.tracking = ?", true).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("could not list the location subscriptions: %w", err)
	}
	return rows, nil
}

// DeleteLocationState deletes the location subscription and the location
// command of the radio, for a radio that no longer belongs to its user or
// whose tracking ended.
func DeleteLocationState(db *gorm.DB, radio uint) error {
	if err := db.Where("radio_id = ?", radio).Delete(&LocationCommand{}).Error; err != nil {
		return fmt.Errorf("could not delete the location command of %d: %w", radio, err)
	}
	if err := db.Where("radio_id = ?", radio).Delete(&LocationSubscription{}).Error; err != nil {
		return fmt.Errorf("could not delete the location subscription of %d: %w", radio, err)
	}
	return nil
}
