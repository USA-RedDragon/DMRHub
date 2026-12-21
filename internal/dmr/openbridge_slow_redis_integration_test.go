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

package dmr_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/DMRHub/internal/kv"
	"github.com/USA-RedDragon/DMRHub/internal/pubsub"
	"github.com/USA-RedDragon/DMRHub/internal/testutils"
	"github.com/USA-RedDragon/dmrgo/v2/transport/dmrd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowRedis makes the KV calls on the keys with prefix, unless it is
// empty, and the publishes to topics wait for release while held, ignoring
// their contexts, as a hung Redis does.
type slowRedis struct {
	prefix string
	topics []string
	mu     sync.Mutex
	gate   chan struct{}
	held   atomic.Int64
	keys   []string
	sent   map[string]int
}

func (s *slowRedis) wait(slow bool, what string) {
	if !slow {
		return
	}
	s.mu.Lock()
	gate := s.gate
	if gate != nil {
		s.keys = append(s.keys, what)
	}
	s.mu.Unlock()
	if gate != nil {
		s.held.Add(1)
		<-gate
		s.held.Add(-1)
	}
}

// hold makes the slow calls from now on wait for release.
func (s *slowRedis) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate == nil {
		s.gate = make(chan struct{})
	}
}

// release lets the held calls go, and holds no more.
func (s *slowRedis) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate != nil {
		close(s.gate)
		s.gate = nil
	}
}

func (s *slowRedis) heldKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.keys)
}

func (s *slowRedis) published(topic string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sent[topic]
}

func (s *slowRedis) holdsKey(key string) bool {
	return s.prefix != "" && strings.HasPrefix(key, s.prefix)
}

type slowRedisKV struct {
	kv.KV
	s *slowRedis
}

func (k slowRedisKV) Has(ctx context.Context, key string) (bool, error) {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.Has(ctx, key) //nolint:wrapcheck
}

func (k slowRedisKV) Get(ctx context.Context, key string) ([]byte, error) {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.Get(ctx, key) //nolint:wrapcheck
}

func (k slowRedisKV) Set(ctx context.Context, key string, value []byte) error {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.Set(ctx, key, value) //nolint:wrapcheck
}

func (k slowRedisKV) Expire(ctx context.Context, key string, ttl time.Duration) error {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.Expire(ctx, key, ttl) //nolint:wrapcheck
}

func (k slowRedisKV) ExpireIfEqual(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.ExpireIfEqual(ctx, key, value, ttl) //nolint:wrapcheck
}

func (k slowRedisKV) Delete(ctx context.Context, key string) error {
	k.s.wait(k.s.holdsKey(key), key)
	return k.KV.Delete(ctx, key) //nolint:wrapcheck
}

type slowRedisPubSub struct {
	pubsub.PubSub
	s *slowRedis
}

func (p slowRedisPubSub) Publish(topic string, message []byte) error {
	p.s.wait(slices.Contains(p.s.topics, topic), topic)
	err := p.PubSub.Publish(topic, message)
	p.s.mu.Lock()
	if p.s.sent == nil {
		p.s.sent = map[string]int{}
	}
	p.s.sent[topic]++
	p.s.mu.Unlock()
	return err //nolint:wrapcheck
}

func forAllSlowRedisBackends(t *testing.T, prefix string, topics []string, f func(t *testing.T, stack *testutils.IntegrationStack, slow *slowRedis)) {
	t.Helper()
	for _, be := range allBackends() {
		t.Run(be.Name, func(t *testing.T) {
			t.Parallel()
			slow := &slowRedis{prefix: prefix, topics: topics}
			be.WrapKV = func(k kv.KV) kv.KV { return slowRedisKV{KV: k, s: slow} }
			be.WrapPubSub = func(p pubsub.PubSub) pubsub.PubSub { return slowRedisPubSub{PubSub: p, s: slow} }
			be.BoundedWaits = true
			stack := testutils.SetupIntegrationStack(t, be)
			t.Cleanup(slow.release)
			f(t, stack, slow)
		})
	}
}

// TestOpenBridgeSlowRedisHoldsNoBurst sends calls from an OpenBridge peer
// and from a local repeater, and a BCSQ, while Redis holds the source
// quenches and the peer events. Every burst must reach the other peer and
// the repeater while Redis holds a peer event of the call, and a BCSQ
// right after another must stop its stream at once.
func TestOpenBridgeSlowRedisHoldsNoBurst(t *testing.T) {
	t.Parallel()
	forAllSlowRedisBackends(t, "", []string{"hub:events:peers", "openbridge:egress", "openbridge:quench"}, func(t *testing.T, stack *testutils.IntegrationStack, slow *slowRedis) {
		stack.SeedUser(t, 1000001, "N0CALL")
		stack.SeedTalkgroup(t, 1, "TG1")
		stack.SeedMMDVMRepeater(t, 100001, 1000001, testPassword)
		stack.AssignTS1StaticTG(t, 100001, 1)
		const fromPassword = "from-peer-password"
		stack.SeedPeer(t, 500001, 1000001, fromPassword, "127.0.0.1", 0, true, false)
		stack.SeedPeerRule(t, 500001, true, 1, 1)
		stack.StartServers(t)

		mc := testutils.NewMMDVMClient(100001, "", testPassword)
		t.Cleanup(mc.Close)
		require.NoError(t, mc.Connect(stack.MMDVMAddr))
		require.NoError(t, mc.WaitReady(handshakeWait))

		from := testutils.NewOpenBridgeClient(500001, fromPassword)
		t.Cleanup(from.Close)
		require.NoError(t, from.Connect(stack.OpenBridgeAddr))
		to := testutils.NewOpenBridgeClient(500002, obPassword(t))
		t.Cleanup(to.Close)
		require.NoError(t, to.Connect(stack.OpenBridgeAddr))
		addr := to.LocalAddr()
		stack.SeedPeer(t, 500002, 1000001, obPassword(t), addr.IP.String(), addr.Port, false, true)
		stack.SeedPeerRule(t, 500002, false, 1, 9999999)

		send := func(fromPeer bool) func(uint) []time.Time {
			return func(stream uint) []time.Time {
				sent := make([]time.Time, 0, 8)
				start := time.Now()
				for i := range 8 {
					p := makeGroupVoicePacket(1000001, 1, stream, false)
					p.Seq = uint(i)
					due := start.Add(time.Duration(i) * burstPeriod)
					time.Sleep(time.Until(due))
					sent = append(sent, due)
					if fromPeer {
						p.Repeater = 500001
						require.NoError(t, from.SendRawPacket(p))
					} else {
						require.NoError(t, mc.SendDMRD(p))
					}
				}
				return sent
			}
		}

		allBurstsArrive(t, 8101, send(true), to.ReceivedPackets(), mc.ReceivedPackets())
		allBurstsArrive(t, 8102, send(false), to.ReceivedPackets())
		waitFor(t, "the peer events of the first call are published", func() bool { return slow.published("hub:events:peers") >= 8 })

		slow.hold()
		allBurstsArrive(t, 8103, send(true), to.ReceivedPackets(), mc.ReceivedPackets())
		allBurstsArrive(t, 8104, send(false), to.ReceivedPackets())
		assert.Positive(t, slow.held.Load(), "the calls sent no peer event for Redis to hold")
		t.Logf("the calls passed while Redis held %d calls", slow.held.Load())

		require.NoError(t, to.SendControl(dmrd.BridgeControl{Command: dmrd.CommandBCSQ, TalkGroup: 1, Stream: 8105}))
		require.NoError(t, to.SendControl(dmrd.BridgeControl{Command: dmrd.CommandBCSQ, TalkGroup: 1, Stream: 8106}))
		waitFor(t, "the second BCSQ quenches its stream", func() bool { return stack.OpenBridgeServer.IsQuenched(500002, 8106) })
		require.NoError(t, mc.SendDMRD(makeGroupVoicePacket(1000001, 1, 8106, false)))
		var quenched int
		for _, p := range to.Drain(drainWait) {
			if p.StreamID == 8106 {
				quenched++
			}
		}
		assert.Zero(t, quenched, "a BCSQ behind another waited on Redis")
	})
}

// TestOpenBridgeSlowRedisHoldsNoBurstOnTheOtherReplica sends a call from
// an OpenBridge peer to the replica that does not hold the egress lease,
// while Redis holds its hand-offs to the holder. The bursts must reach the
// repeaters on both replicas while Redis holds a hand-off of the call.
func TestOpenBridgeSlowRedisHoldsNoBurstOnTheOtherReplica(t *testing.T) {
	t.Parallel()
	forAllSlowRedisBackends(t, "", []string{"hub:events:peers", "openbridge:egress"}, func(t *testing.T, stack *testutils.IntegrationStack, slow *slowRedis) {
		r := startReplicaOB(t, stack)
		_, _, otherAddr := r.leader(t)
		stack.SeedPeer(t, 500001, 1000001, obPassword(t), "127.0.0.1", 0, true, false)
		stack.SeedPeerRule(t, 500001, true, 1, 1)
		stack.SeedPeerRule(t, 500002, false, 1, 9999999)
		from := testutils.NewOpenBridgeClient(500001, obPassword(t))
		t.Cleanup(from.Close)
		require.NoError(t, from.Connect(otherAddr))
		r.peerNoticeTaken(t)

		send := func(stream uint) []time.Time {
			sent := make([]time.Time, 0, 8)
			start := time.Now()
			for i := range 8 {
				p := makeGroupVoicePacket(1000001, 1, stream, false)
				p.Seq = uint(i)
				p.Repeater = 500001
				due := start.Add(time.Duration(i) * burstPeriod)
				time.Sleep(time.Until(due))
				sent = append(sent, due)
				require.NoError(t, from.SendRawPacket(p))
			}
			return sent
		}
		allBurstsArrive(t, 8201, send, r.on1.ReceivedPackets(), r.on2.ReceivedPackets())
		waitFor(t, "the peer events and hand-offs of the first call are published", func() bool {
			return slow.published("hub:events:peers") >= 8 && slow.published("openbridge:egress") >= 8
		})

		slow.hold()
		allBurstsArrive(t, 8202, send, r.on1.ReceivedPackets(), r.on2.ReceivedPackets())
		assert.Positive(t, slow.held.Load(), "the call sent no hand-off for Redis to hold")
		t.Logf("the call passed while Redis held %d calls", slow.held.Load())
	})
}
