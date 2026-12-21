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

package models_test

import (
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCodec2RepeaterIDsAreInIDOrder makes two timeslots Codec2, the
// repeater with the higher ID first, so that Postgres stores the row of
// the lower ID after it. The list must still be in ID order, as the hub
// takes the Codec2 mode of a call from its first repeater.
func TestCodec2RepeaterIDsAreInIDOrder(t *testing.T) {
	t.Parallel()
	for _, be := range localGroupBackends() {
		t.Run(be.Name, func(t *testing.T) {
			t.Parallel()
			database := localGroupDB(t, be)
			at := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
			require.NoError(t, models.SetRepeaterHeardCodec(database, 990388, false, models.CodecCodec2, 3200, at))
			require.NoError(t, models.SetRepeaterHeardCodec(database, 311889, false, models.CodecCodec2, 2400, at))
			ids, err := models.Codec2RepeaterIDs(database)
			require.NoError(t, err)
			assert.Equal(t, []uint{311889, 990388}, ids)
		})
	}
}
