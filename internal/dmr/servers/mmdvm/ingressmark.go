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
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"

	"github.com/USA-RedDragon/DMRHub/internal/db/models"
	"github.com/USA-RedDragon/DMRHub/internal/dmr/servers"
)

// ingress is a packet that the reader of a transport queued for the
// listener, or a marker of the socket, whose barrier the listener closes
// once it handled every packet queued before it.
type ingress struct {
	models.RawDMRPacket
	barrier chan struct{}
}

// ingressMarker sends markers to the UDP socket of the server from a
// socket of its own, so that a marker comes after every packet that the
// socket received before it was sent.
type ingressMarker struct {
	conn *net.UDPConn
	to   *net.UDPAddr
	from string
}

// listenMarker opens the socket of the markers to the UDP socket at addr.
// A socket on an unspecified address gets them on the loopback.
func listenMarker(addr net.UDPAddr) (*ingressMarker, error) {
	to := addr
	if to.IP == nil || to.IP.IsUnspecified() {
		to.IP = net.IPv4(127, 0, 0, 1)
		if addr.IP != nil && addr.IP.To4() == nil {
			to.IP = net.IPv6loopback
		}
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: to.IP})
	if err != nil {
		return nil, fmt.Errorf("error opening the ingress marker socket: %w", err)
	}
	return &ingressMarker{conn: conn, to: &to, from: conn.LocalAddr().String()}, nil
}

// marker returns the barrier of the marker p from remote, when it is one.
func (s *Server) marker(remote net.Addr, p []byte) (chan struct{}, bool) {
	if s.mark == nil || remote == nil || remote.String() != s.mark.from {
		return nil, false
	}
	if len(p) != 8 {
		return nil, true
	}
	ch, _ := s.marks.LoadAndDelete(binary.BigEndian.Uint64(p))
	return ch, true
}

// settleIngress returns once the listener handled every packet that the
// UDP socket of the server received before the call, or once the server
// stops or the drain limit passes, as when a flood filled the socket and
// it dropped the marker. A server that hands a repeater over to another replica calls it
// first, so that the bursts that came from the repeater before the move
// are routed here, before its session ends.
func (s *Server) settleIngress() {
	if s.mark == nil {
		return
	}
	token := s.markSeq.Add(1)
	ch := make(chan struct{})
	s.marks.Store(token, ch)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], token)
	if _, err := s.mark.conn.WriteToUDP(b[:], s.mark.to); err != nil {
		s.marks.Delete(token)
		slog.Warn("Error marking the end of the ingress of a repeater that moved", "error", err)
		return
	}
	t := s.clock.NewTimer(servers.DrainLimit(s.config))
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C():
		s.marks.Delete(token)
		slog.Warn("The bursts that came before a repeater moved were not handled in time")
	case <-s.done:
		s.marks.Delete(token)
	}
}
