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

//go:build !tinygo

package locationstatus

import (
	"fmt"

	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"google.golang.org/protobuf/proto"
)

// Encode returns m in the protobuf wire format, as the hub stores it.
func Encode(m *pluginv1.LocationStatus) ([]byte, error) {
	b, err := proto.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("could not encode a location status: %w", err)
	}
	return b, nil
}

// Decode returns the LocationStatus that b holds.
func Decode(b []byte) (*pluginv1.LocationStatus, error) {
	var m pluginv1.LocationStatus
	if err := proto.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("could not decode a location status: %w", err)
	}
	return &m, nil
}
