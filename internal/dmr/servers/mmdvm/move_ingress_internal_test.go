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

package mmdvm

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/config"
	"github.com/USA-RedDragon/DMRHub/internal/db"
	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/calltracker"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/dmrconst"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/hub"
	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/DMRHub/internal/pubsub"
	"github.com/USA-RedDragon/DMRHub/internal/testutils/memdb"
	"github.com/USA-RedDragon/configulator/v2"
	"github.com/USA-RedDragon/dmrgo/v2/transport/dmrd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAMoveRoutesTheBurstThatCameBeforeIt has the listener of the replica
// that serves a repeater take a burst of it from the queue of the socket
// and wait, as on a starved machine, while another replica claims the
// repeater. The burst came before the move, so the replica must route it
// before it ends the session and hands the repeater over.
func TestAMoveRoutesTheBurstThatCameBeforeIt(t *testing.T) {
	t.Parallel()
	const repeater, radio = 100001, 1000001
	cfg, err := configulator.New(config.ConfigSchema()).Default()
	require.NoError(t, err)
	cfg.DMR.MMDVM.Bind = "127.0.0.1"
	cfg.DMR.MMDVM.Port = 0
	memdb.Use(t, &cfg)
	database, err := db.MakeDB(&cfg)
	require.NoError(t, err)
	memdb.CloseAtCleanup(t, database)
	require.NoError(t, database.Create(&models.Repeater{
		RepeaterConfiguration: models.RepeaterConfiguration{ID: repeater},
		Type:                  models.RepeaterTypeMMDVM,
	}).Error)
	kvStore, err := kv.MakeKV(context.Background(), &cfg, kv.WithoutCallBound())
	require.NoError(t, err)
	ps, err := pubsub.MakePubSub(context.Background(), &cfg)
	require.NoError(t, err)
	ct := calltracker.NewCallTracker(database, ps, kvStore)
	h := hub.NewHub(database, kvStore, ps, ct)
	s, err := MakeServer(&cfg, h, nil, ps, kvStore, "test", "test")
	require.NoError(t, err)
	require.NoError(t, s.Start(context.Background()))
	t.Cleanup(func() {
		_ = s.Stop(context.Background())
		h.Stop(context.Background())
		ct.Stop()
		_ = ps.Close()
		_ = kvStore.Close()
	})

	client, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	clientAddr, ok := client.LocalAddr().(*net.UDPAddr)
	require.True(t, ok)
	ep := udpEndpoint(*clientAddr)
	burst := models.Packet{
		Signature: "DMRD", Seq: 25, Src: radio, Dst: 2, Repeater: repeater, Slot: true, GroupCall: true,
		FrameType: dmrconst.FrameVoice, DTypeOrVSeq: dmrconst.VoiceB, StreamID: 8102,
	}
	raw := rawPacketFrom(ep, burst.Encode())
	raw.ReceivedAt = time.Now()

	s.mu.Lock()
	l, err := s.linkAt(ep, dmrd.DialectMMDVM)
	require.NoError(t, err)
	s.resumeLink(context.Background(), s.now(), l, repeater)
	require.Equal(t, l, s.byID[repeater], "the session of the repeater runs")
	require.True(t, s.records.MustAfter(repeater, func() {}), "the hub did not activate the repeater")
	s.incomingChan <- ingress{RawDMRPacket: raw}
	moved := make(chan struct{})
	go func() {
		defer close(moved)
		s.dropMoved(repeater, time.Now())
	}()
	s.mu.Unlock()
	awaitClosed(t, moved, "the replica did not hand the repeater over")

	_, routed := h.LastBurst(radio)
	assert.True(t, routed, "the replica dropped the burst that came before the move")
}
