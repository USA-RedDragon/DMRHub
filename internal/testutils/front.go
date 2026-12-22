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

package testutils

import (
	"bytes"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/ipv4"
)

// UDPFront is a UDP load balancer in front of the replicas of a test, as
// the UDP proxy of Envoy Gateway is in front of the pods. Each client gets
// a session with a socket of its own towards one backend, so a replica
// sees the address of that socket and not the client's. When the backend
// of a session drains, as Envoy Gateway marks a pod that is terminating,
// the next packet of the client opens a new session, from a new socket, to
// a backend that does not drain; the client first gets what the old
// session received before the kernel sent that packet on to the new
// backend, and nothing that came after, as Envoy swaps the session and
// writes the packet in one callback of its event loop. The front tells the
// two apart by the times that the kernel stamps, so no packet that the old
// backend sent after the new backend got the moving packet reaches the
// client, however late the machine runs the front. Where the kernel does
// not stamp what a socket sends, as under QEMU user emulation, the front
// ends what the old session passes on with a marker that it sends in the
// same sendmmsg call as the moving packet, right before it. When a backend is
// removed, its sessions end, and the next packet of each client opens a
// new one. Once a session ends, nothing more of it reaches the client.
type UDPFront struct {
	conn *net.UDPConn
	// marker marks the end of what a session that moves received.
	marker *net.UDPConn

	mu       sync.Mutex
	backends []*frontBackend
	sessions map[string]*frontSession
	moving   map[*frontSession]struct{}
	moves    int
	ended    map[string][]time.Time
	// holdUntil drops the packets of clients with no session until then,
	// and held until it closes.
	holdUntil time.Time
	held      <-chan struct{}
	wg        sync.WaitGroup
}

type frontBackend struct {
	addr     *net.UDPAddr
	draining bool
	sessions int
}

type frontSession struct {
	client  *net.UDPAddr
	up      *net.UDPConn
	backend *frontBackend
	// moved is whether the session moved and passes on what it received
	// before; marked is whether it got its marker, after which it passes
	// on nothing; done closes once it passed it on or ended; after is the
	// done of the session that it replaced.
	moved  bool
	marked bool
	done   chan struct{}
	after  <-chan struct{}
	// cut is when the kernel sent the packet that moved the session on to
	// the new backend, or zero when it did not tell, once cutSet closes.
	cut    time.Time
	cutSet chan struct{}
	// txStamps is whether the kernel stamps when the socket of the session
	// sends, and markFrom the address that the marker of a session that
	// moves comes from when it does not.
	txStamps bool
	markFrom string
	// reads gets a value for each packet that the session read from its
	// socket, before it decides whether to pass the packet on.
	reads chan struct{}
}

// NewUDPFront starts a UDPFront on a port of the loopback with no backend.
// The test stops it at its end.
func NewUDPFront(t *testing.T) *UDPFront {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	marker, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	f := &UDPFront{conn: conn, marker: marker, sessions: map[string]*frontSession{}, moving: map[*frontSession]struct{}{}, ended: map[string][]time.Time{}}
	f.wg.Add(1)
	go f.serve()
	t.Cleanup(f.close)
	return f
}

// Addr returns the address that the clients send to.
func (f *UDPFront) Addr() string {
	return f.conn.LocalAddr().String()
}

// Add adds the backend at addr.
func (f *UDPFront) Add(t *testing.T, addr string) {
	t.Helper()
	a, err := net.ResolveUDPAddr("udp", addr)
	require.NoError(t, err)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.backends = append(f.backends, &frontBackend{addr: a})
}

// Drain marks the backend at addr as draining: it gets no new session, and
// its sessions move at the next packet of their clients.
func (f *UDPFront) Drain(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.find(addr); b != nil {
		b.draining = true
	}
}

// Cut marks the backend at addr as draining and ends its sessions at
// once, as Envoy Gateway does with the sessions of a pod that leaves its
// endpoints, and drops the packets of their clients for hold before it
// opens them new sessions. What the backend sends meanwhile is lost.
func (f *UDPFront) Cut(addr string, hold time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.find(addr)
	if b == nil {
		return
	}
	b.draining = true
	for key, s := range f.sessions {
		if s.backend == b {
			f.end(key, s)
			b.sessions--
			f.moves++
		}
	}
	f.holdUntil = time.Now().Add(hold)
}

// CutUntil is Cut, but holds the clients off until release closes rather
// than for a time.
func (f *UDPFront) CutUntil(addr string, release <-chan struct{}) {
	f.Cut(addr, 0)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = release
}

// Remove removes the backend at addr and ends its sessions.
func (f *UDPFront) Remove(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.find(addr)
	if b == nil {
		return
	}
	for key, s := range f.sessions {
		if s.backend == b {
			f.end(key, s)
		}
	}
	for i, x := range f.backends {
		if x == b {
			f.backends = append(f.backends[:i], f.backends[i+1:]...)
			break
		}
	}
}

// end ends the session s of the client key. The caller holds f.mu.
func (f *UDPFront) end(key string, s *frontSession) {
	_ = s.up.Close()
	delete(f.sessions, key)
	f.ended[key] = append(f.ended[key], time.Now())
}

// move ends the session s of the client key at a move: s passes on what it
// receives until endMove. The caller holds f.mu.
func (f *UDPFront) move(key string, s *frontSession) {
	delete(f.sessions, key)
	f.ended[key] = append(f.ended[key], time.Now())
	s.moved = true
	s.cutSet = make(chan struct{})
	f.moving[s] = struct{}{}
}

// endMove sends s, which moved, a marker after which it passes on nothing
// and closes.
func (f *UDPFront) endMove(s *frontSession) {
	if a, ok := s.up.LocalAddr().(*net.UDPAddr); ok {
		if _, err := f.marker.WriteToUDP([]byte{0}, a); err == nil {
			return
		}
	}
	f.mu.Lock()
	delete(f.moving, s)
	f.mu.Unlock()
	_ = s.up.Close()
}

// Ended returns when the sessions of the client at addr ended, as at a
// move, oldest first.
func (f *UDPFront) Ended(addr string) []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Time(nil), f.ended[addr]...)
}

// Ends returns when any session ended, oldest first.
func (f *UDPFront) Ends() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []time.Time
	for _, ended := range f.ended {
		out = append(out, ended...)
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

// Moves returns how many sessions moved from a draining backend to another.
func (f *UDPFront) Moves() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.moves
}

func (f *UDPFront) find(addr string) *frontBackend {
	for _, b := range f.backends {
		if b.addr.String() == addr {
			return b
		}
	}
	return nil
}

func (f *UDPFront) pick() *frontBackend {
	var best *frontBackend
	for _, b := range f.backends {
		if !b.draining && (best == nil || b.sessions < best.sessions) {
			best = b
		}
	}
	return best
}

func (f *UDPFront) serve() {
	defer f.wg.Done()
	buf := make([]byte, 65535)
	for {
		n, client, err := f.conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s, old := f.sessionFor(client)
		marked := false
		if s != nil {
			marked = f.forward(s, old, buf[:n])
		}
		if old != nil && !marked {
			f.endMove(old)
		}
	}
}

// sessionFor returns the session of client for its next packet, and the
// session that it replaced at a move, which the caller ends with endMove
// once it passed the packet on.
func (f *UDPFront) sessionFor(client *net.UDPAddr) (*frontSession, *frontSession) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[client.String()]
	if ok && !s.backend.draining {
		return s, nil
	}
	if !ok && (time.Now().Before(f.holdUntil) || isOpen(f.held)) {
		return nil, nil
	}
	b := f.pick()
	if b == nil {
		return s, nil
	}
	up, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, nil
	}
	stampRx(up)
	txStamps := ok && stampTx(up)
	var old *frontSession
	var after <-chan struct{}
	if ok {
		f.moves++
		s.backend.sessions--
		f.move(client.String(), s)
		s.markFrom = up.LocalAddr().String()
		old, after = s, s.done
	}
	s = &frontSession{client: client, up: up, backend: b, done: make(chan struct{}), reads: make(chan struct{}, 64), after: after, txStamps: txStamps}
	b.sessions++
	f.sessions[client.String()] = s
	f.wg.Add(1)
	go f.back(s)
	return s, old
}

// forward passes b on in the session s. When b moved the client from the
// session old, it records when the kernel sent b as the cut of old, or,
// when the kernel does not tell, sends old its marker right before b and
// reports true.
func (f *UDPFront) forward(s, old *frontSession, b []byte) bool {
	if old == nil {
		_, _ = s.up.WriteToUDP(b, s.backend.addr)
		return false
	}
	var at time.Time
	ok, marked := false, false
	if s.txStamps {
		at, ok = sentAt(s.up, b, s.backend.addr)
	} else {
		marked = markThenSend(s, old, b)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if ok {
		old.cut = at
	}
	close(old.cutSet)
	return marked
}

// markThenSend sends old, which s replaced, its marker and then b to the
// backend of s in one sendmmsg call, and reports whether the marker went.
func markThenSend(s, old *frontSession, b []byte) bool {
	msgs := []ipv4.Message{
		{Buffers: [][]byte{{0}}, Addr: old.up.LocalAddr()},
		{Buffers: [][]byte{b}, Addr: s.backend.addr},
	}
	n, err := ipv4.NewPacketConn(s.up).WriteBatch(msgs, 0)
	if err != nil {
		n = 0
	}
	if n < len(msgs) {
		_, _ = s.up.WriteToUDP(b, s.backend.addr)
	}
	return n > 0
}

// passes reports whether s passes on a packet that came at the time at,
// as the kernel stamped it when stamped. The caller holds f.mu, which
// passes may release while it waits for the cut of s.
func (f *UDPFront) passes(s *frontSession, at time.Time, stamped bool) bool {
	if f.sessions[s.client.String()] == s {
		return true
	}
	if !s.moved || s.marked {
		return false
	}
	f.mu.Unlock()
	<-s.cutSet
	f.mu.Lock()
	return !stamped || s.cut.IsZero() || at.Before(s.cut)
}

type frontPacket struct {
	b       []byte
	from    *net.UDPAddr
	at      time.Time
	stamped bool
}

// back reads what arrives at the socket of s as soon as it comes, so that
// the kernel stamp of a packet is never later than the read of it, and
// hands each packet to handle in order. handle may wait for the cut of s,
// which does not hold up the read.
func (f *UDPFront) back(s *frontSession) {
	defer f.wg.Done()
	defer close(s.done)
	in := make(chan frontPacket, 1024)
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		for p := range in {
			f.handle(s, p)
		}
	}()
	defer func() {
		close(in)
		<-handled
	}()
	buf := make([]byte, 65535)
	oob := make([]byte, stampOOBLen)
	for {
		n, from, at, stamped, err := readStamped(s.up, buf, oob)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		select {
		case s.reads <- struct{}{}:
		default:
		}
		in <- frontPacket{b: bytes.Clone(buf[:n]), from: from, at: at, stamped: stamped}
	}
}

func (f *UDPFront) handle(s *frontSession, p frontPacket) {
	if s.after != nil {
		<-s.after
		s.after = nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch p.from.String() {
	case f.marker.LocalAddr().String(), s.markFrom:
		s.marked = true
		delete(f.moving, s)
		_ = s.up.Close()
	case s.backend.addr.String():
		if f.passes(s, p.at, p.stamped) {
			_, _ = f.conn.WriteToUDP(p.b, s.client)
		}
	}
}

func isOpen(c <-chan struct{}) bool {
	if c == nil {
		return false
	}
	select {
	case <-c:
		return false
	default:
		return true
	}
}

func (f *UDPFront) close() {
	_ = f.conn.Close()
	_ = f.marker.Close()
	f.mu.Lock()
	for _, s := range f.sessions {
		_ = s.up.Close()
	}
	for s := range f.moving {
		_ = s.up.Close()
	}
	f.mu.Unlock()
	f.wg.Wait()
}
