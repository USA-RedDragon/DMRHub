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

package apimodels

import "time"

// LocationSubscriptionPost is the body of a request to manage the LRRP
// location subscription of a radio.
type LocationSubscriptionPost struct {
	// Action is "subscribe" to send the triggered request again or start
	// it, "once" to ask for one position, "unsubscribe" to stop the
	// triggered request, or "cancel" to withdraw the command that waits.
	Action string `json:"action"`
}

// LocationSubscriptionState is the state of the triggered location request
// of a radio.
type LocationSubscriptionState struct {
	// State is one of configured, pending, accepted, reporting, stale,
	// stopping, stopped, stop_failed and failed.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// IntervalSeconds is the period that the request was sent with, which
	// differs from the one that the owner set while a change is on its way.
	IntervalSeconds uint32     `json:"interval_seconds"`
	SentAt          *time.Time `json:"sent_at,omitempty"`
	AcknowledgedAt  *time.Time `json:"acknowledged_at,omitempty"`
	ReportedAt      *time.Time `json:"reported_at,omitempty"`
}

// LocationSubscription is the location subscription of a radio, with the
// manual command that is queued or ran last.
type LocationSubscription struct {
	RadioID uint `json:"radio_id"`
	// Tracking is whether the owner turned position tracking on; the
	// commands need it.
	Tracking bool `json:"tracking"`
	// IntervalSeconds is the period that the owner set.
	IntervalSeconds uint32 `json:"interval_seconds"`
	// Available is whether a Locator is running to take commands.
	Available    bool                       `json:"available"`
	Subscription *LocationSubscriptionState `json:"subscription,omitempty"`
	Command      *LocationCommandView       `json:"command,omitempty"`
	// RetryAfterSeconds is how long until the radio takes the next
	// command, when it takes none now.
	RetryAfterSeconds uint32 `json:"retry_after_seconds,omitempty"`
}

// LocationCommandView is the command that is queued or ran last for a
// radio.
type LocationCommandView struct {
	// Action is subscribe, once or unsubscribe.
	Action string `json:"action"`
	// State is queued, pending, accepted, reported, stopped, failed or
	// cancelled.
	State     string     `json:"state"`
	Detail    string     `json:"detail,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
}
