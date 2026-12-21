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
//
// The source code is available at <https://github.com/USA-RedDragon/DMRHub>

package transcode_test

import (
	"net"
	"testing"

	"github.com/USA-RedDragon/DMRHub/internal/dmr/transcode"
	"github.com/USA-RedDragon/DMRHub/internal/testutils"
	"github.com/USA-RedDragon/dmrgo/v2/layer2"
	"github.com/USA-RedDragon/dmrgo/v2/vocoder/codec2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestACallThatMovesToAnotherServerStartsItWithoutTheFailuresOfTheOld lets
// a call that failed on one AMBE server lose its slot there to another call
// and move to a second server. The call must close its connection to the
// first server, and its next frame must dial the second server and get two
// tries there, as a frame of a new call does, so that one lost reply of the
// new server does not cost a frame.
func TestACallThatMovesToAnotherServerStartsItWithoutTheFailuresOfTheOld(t *testing.T) {
	t.Parallel()
	one, two := testutils.StartFakeAMBEServer(t), testutils.StartFakeAMBEServer(t)
	const scale = 25
	svc, probes := newProbedServers(t, memoryKV(t), transcode.ServerConfig{Addr: one.Addr(), Calls: 1}, transcode.ServerConfig{Addr: two.Addr(), Calls: 1})
	svc.SetTiming(scale*transcode.Budget, scale*transcode.AttemptTimeout)
	mc := newModelClock(scale * transcode.AttemptTimeout)
	transcode.SetClock(svc, mc)
	two.SetDropHook(mc.dropped)
	probes.probed(2)
	in := call(t, voiceLC(t, transcode.Codec2FID), codec2Frames(t, codec2.Mode2400, 4*layer2.VoiceSlotsPerBurst))

	st, err := svc.NewStream(transcode.CodecCodec2, transcode.CodecAMBE, codec2.ModeAuto)
	require.NoError(t, err)
	t.Cleanup(st.Close)
	r, ok := st.Convert(t.Context(), &in[1], mc.now().Add(st.Budget()))
	require.True(t, ok)
	require.False(t, r.Busy)
	require.Positive(t, one.Encodes(), "the call did not start on the first server")
	require.Zero(t, two.Encodes())
	old := transcode.AMBEConn(st)
	require.NotNil(t, old)

	require.NoError(t, transcode.LoseSlot(t.Context(), st))
	other, err := svc.NewStream(transcode.CodecCodec2, transcode.CodecAMBE, codec2.ModeAuto)
	require.NoError(t, err)
	t.Cleanup(other.Close)
	r, ok = other.Convert(t.Context(), &in[1], mc.now().Add(other.Budget()))
	require.True(t, ok)
	require.False(t, r.Busy, "the other call did not take the slot that ran out")
	transcode.MarkFailing(st)
	encodedOne := one.Encodes()
	two.DropNext(1)

	r, ok = st.Convert(t.Context(), &in[2], mc.now().Add(st.Budget()))
	require.True(t, ok)
	require.False(t, r.Busy, "the call found no slot on the second server")
	_, err = old.Write([]byte{0})
	require.ErrorIs(t, err, net.ErrClosed, "the connection to the first server stayed open")
	assert.Positive(t, two.Encodes(), "the frame did not go to the second server")
	assert.Equal(t, encodedOne, one.Encodes(), "the frame went to the first server")
	assert.Equal(t, 1, mc.drops(), "the second server did not drop a reply")
	assert.Zero(t, r.Missed, "the failures on the first server cost the first frame on the second its second try")
	failing, stale := transcode.Failing(st)
	assert.False(t, failing)
	assert.False(t, stale)
}
