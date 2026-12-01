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

package locator_test

import (
	"encoding/binary"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/USA-RedDragon/DMRHub/plugins/locator"
	pluginv1 "github.com/USA-RedDragon/DMRHub/sdk/plugin/v1"
	"github.com/USA-RedDragon/dmrgo/v2/ip"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/ars"
	"github.com/USA-RedDragon/dmrgo/v2/mototrbo/lrrp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type statuses struct {
	mu  sync.Mutex
	all []*pluginv1.LocationStatus
}

func (s *statuses) add(m *pluginv1.LocationStatus) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.all = append(s.all, m)
	return nil
}

func (s *statuses) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.all)
}

func (s *statuses) last(command string) *pluginv1.LocationStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.all) - 1; i >= 0; i-- {
		if s.all[i].GetCommandId() == command {
			return s.all[i]
		}
	}
	return nil
}

func withStatus(l *locator.Locator) *statuses {
	s := new(statuses)
	l.OnStatus(s.add)
	return s
}

func heard(l *locator.Locator) {
	l.Heard(&pluginv1.Heard{Radio: radio, Slot: 2, ColorCode: 3})
}

func idOf(n uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], n)
	return b[:]
}

func answerFrom(t *testing.T, id []byte, code lrrp.ResultCode) []byte {
	t.Helper()
	m := lrrp.Message{Document: lrrp.DocumentTriggeredAnswer}
	m.Report.RequestID, m.Report.HasRequestID = id, true
	m.Report.Result, m.Report.HasResult = code, true
	payload, err := m.AppendBinary(nil)
	require.NoError(t, err)
	return datagram(t, ip.PortLRRP, payload)
}

func successFrom(t *testing.T, id []byte) []byte {
	t.Helper()
	m := lrrp.Message{Document: lrrp.DocumentStopAnswer}
	m.Report.RequestID, m.Report.HasRequestID = id, true
	m.Report.Success = true
	payload, err := m.AppendBinary(nil)
	require.NoError(t, err)
	return datagram(t, ip.PortLRRP, payload)
}

func immediateReport(t *testing.T, id []byte) []byte {
	t.Helper()
	m := lrrp.Message{Document: lrrp.DocumentImmediateReport}
	m.Report.RequestID, m.Report.HasRequestID = id, true
	m.Report.Circle2D, m.Report.HasCircle2D = lrrp.Circle2D{Latitude: 30.2672, Longitude: -97.7431, Radius: 10}, true
	payload, err := m.AppendBinary(nil)
	require.NoError(t, err)
	return datagram(t, ip.PortLRRP, payload)
}

func command(id, action string, l *locator.Locator) {
	l.Command(&pluginv1.LocationCommand{Radio: radio, Id: id, Action: action, ExpiresAt: time.Now().Add(10 * time.Minute).UnixMilli()})
}

func TestADuplicateAnswerToAResentRequestIsAccepted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		st := withStatus(l)
		heard(l)
		id := req.Request.RequestID
		command("c1", "subscribe", l)
		got := waitAnswers(t, o, 3)
		require.Len(t, got, 3)
		assert.Equal(t, lrrp.DocumentTriggeredRequest, got[2].lrrp.Document)
		assert.Equal(t, id, got[2].lrrp.Request.RequestID, "a plain resend keeps the ID")
		assert.Equal(t, "pending", st.last("c1").GetState())

		handle(l, radioBursts(t, answerFrom(t, id, lrrp.ResultDuplicateRequest), false))
		require.Eventually(t, func() bool { return st.last("c1").GetState() == "accepted" }, 5*time.Second, 50*time.Millisecond)
		assert.Empty(t, st.last("c1").GetDetail())
		assert.Equal(t, "accepted", st.last("").GetState())
	})
}

func TestNoGPSOnATriggeredAnswerIsTemporary(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		st := withStatus(l)
		handle(l, radioBursts(t, answerFrom(t, req.Request.RequestID, lrrp.ResultNoGPS), false))
		require.Eventually(t, func() bool { return st.last("") != nil }, 5*time.Second, 50*time.Millisecond)
		last := st.last("")
		assert.Equal(t, "accepted", last.GetState())
		assert.Equal(t, "No GPS", last.GetDetail())
		require.NotNil(t, last.Result)
		assert.Equal(t, uint32(lrrp.ResultNoGPS), last.GetResult())
		assert.Len(t, answers(t, o.sent()), 2, "nothing is sent again")
	})
}

func TestAFatalAnswerFailsTheRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, _, req := registered(t, 600)
		st := withStatus(l)
		handle(l, radioBursts(t, answerFrom(t, req.Request.RequestID, lrrp.ResultInvalidCommand), false))
		require.Eventually(t, func() bool { return st.last("") != nil }, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, "failed", st.last("").GetState())
		assert.Equal(t, "Invalid Command", st.last("").GetDetail())
	})
}

func TestAShortRequestIDMatchesTheLongOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, _ := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		l.Restore(&pluginv1.LocationStatus{Radio: radio, RequestId: idOf(7), Service: service, IntervalSeconds: 600, Slot: 2, ColorCode: 3, State: "pending", SentAt: time.Now().UnixMilli()})
		short := lrrp.Message{Document: lrrp.DocumentTriggeredAnswer}
		short.Report.ShortRequestID, short.Report.HasShortRequestID = 7, true
		short.Report.Success = true
		payload, err := short.AppendBinary(nil)
		require.NoError(t, err)
		handle(l, radioBursts(t, datagram(t, ip.PortLRRP, payload), false))
		require.Eventually(t, func() bool { return st.last("") != nil }, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, "accepted", st.last("").GetState())
	})
}

func TestAnIntervalChangeStopsAndStartsWithAFreshID(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		st := withStatus(l)
		l.SetTracking(tracking(true, 1800))
		got := waitAnswers(t, o, 4)
		require.Len(t, got, 4)
		assert.Equal(t, lrrp.DocumentStopRequest, got[2].lrrp.Document)
		assert.Equal(t, req.Request.RequestID, got[2].lrrp.Request.RequestID)
		assert.Equal(t, uint32(1800), got[3].lrrp.Request.Interval)
		assert.NotEqual(t, req.Request.RequestID, got[3].lrrp.Request.RequestID, "the stop and the request never share an ID")
		last := st.last("")
		assert.Equal(t, uint32(1800), last.GetIntervalSeconds(), "the status carries the interval that was sent")
		assert.Equal(t, got[3].lrrp.Request.RequestID, last.GetRequestId())
	})
}

func TestAnUnsubscribeStopsAndTheStopAnswerEndsIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		st := withStatus(l)
		heard(l)
		command("c2", "unsubscribe", l)
		got := waitAnswers(t, o, 3)
		require.Len(t, got, 3)
		assert.Equal(t, lrrp.DocumentStopRequest, got[2].lrrp.Document)
		assert.Equal(t, "stopping", st.last("").GetState())
		handle(l, radioBursts(t, successFrom(t, req.Request.RequestID), false))
		require.Eventually(t, func() bool { return st.last("c2").GetState() == "stopped" }, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, "stopped", st.last("").GetState())

		time.Sleep(10 * time.Minute)
		assert.Len(t, answers(t, o.sent()), 3, "a stopped request is not renewed")
	})
}

func TestAStopThatIsNotAnsweredFailsToStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, _ := registered(t, 600)
		st := withStatus(l)
		heard(l)
		command("c3", "unsubscribe", l)
		waitAnswers(t, o, 3)
		time.Sleep(2 * time.Minute)
		require.Eventually(t, func() bool { return st.last("c3").GetState() == "failed" }, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, "stop_failed", st.last("").GetState())
	})
}

func TestARestartAfterAStopUsesAFreshID(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		withStatus(l)
		heard(l)
		command("c4", "unsubscribe", l)
		waitAnswers(t, o, 3)
		handle(l, radioBursts(t, successFrom(t, req.Request.RequestID), false))
		time.Sleep(time.Minute)
		command("c5", "subscribe", l)
		got := waitAnswers(t, o, 4)
		require.Len(t, got, 4)
		assert.Equal(t, lrrp.DocumentTriggeredRequest, got[3].lrrp.Document)
		assert.NotEqual(t, req.Request.RequestID, got[3].lrrp.Request.RequestID)
	})
}

func TestAOneTimeRequestIsReported(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		heard(l)
		command("c6", "once", l)
		got := waitAnswers(t, o, 1)
		require.Len(t, got, 1)
		assert.Equal(t, lrrp.DocumentImmediateRequest, got[0].lrrp.Document)
		id := got[0].lrrp.Request.RequestID
		handle(l, radioBursts(t, immediateReport(t, id), false))
		require.Eventually(t, func() bool { return st.last("c6").GetState() == "reported" }, 5*time.Second, 50*time.Millisecond)
	})
}

func TestACommandForAnUntrackedRadioFailsFast(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		heard(l)
		command("c7", "once", l)
		require.Eventually(t, func() bool { return st.last("c7") != nil && st.last("c7").GetState() == "failed" }, 30*time.Second, time.Second)
		assert.Contains(t, st.last("c7").GetDetail(), "does not track")
		assert.Empty(t, o.sent())
	})
}

func TestARestoredRequestIsKeptAndResent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		l.Restore(&pluginv1.LocationStatus{
			Radio: radio, RequestId: idOf(0xFFFF0001), Service: service, IntervalSeconds: 600, Slot: 2, ColorCode: 3, State: "reporting",
			SentAt: time.Now().UnixMilli(), ReportedAt: time.Now().UnixMilli(),
		})
		handle(l, radioBursts(t, registration(t, ars.TypeDeviceRegistration), false))
		got := waitAnswers(t, o, 2)
		require.Len(t, got, 2)
		assert.Equal(t, lrrp.DocumentTriggeredRequest, got[1].lrrp.Document)
		assert.Equal(t, idOf(0xFFFF0001), got[1].lrrp.Request.RequestID, "the restored ID is reused for a resend")
		assert.NotNil(t, st.last(""))
		heard(l)
		command("c8", "unsubscribe", l)
		got = waitAnswers(t, o, 3)
		assert.Equal(t, idOf(0xFFFF0001), got[2].lrrp.Request.RequestID)
		handle(l, radioBursts(t, successFrom(t, idOf(0xFFFF0001)), false))
		time.Sleep(time.Minute)
		command("c9", "subscribe", l)
		got = waitAnswers(t, o, 4)
		require.Len(t, got, 4)
		assert.NotEqual(t, idOf(0xFFFF0001), got[3].lrrp.Request.RequestID, "a restart after a stop has a fresh ID")
	})
}

func TestAReportOfAnUnheldRequestOfATrackedRadioIsStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		handle(l, radioBursts(t, report(t, 30.2672, -97.7431, 0x777), false))
		got := waitAnswers(t, o, 3)
		require.Len(t, got, 3)
		assert.Equal(t, lrrp.DocumentStopRequest, got[2].lrrp.Document)
		assert.Equal(t, idOf(0x777), got[2].lrrp.Request.RequestID)
		assert.NotEqual(t, req.Request.RequestID, got[2].lrrp.Request.RequestID)
	})
}

func TestAnAnswerOfAnUntrackedRadioIsStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		handle(l, radioBursts(t, answerFrom(t, idOf(9), lrrp.ResultSuccess), false))
		got := waitAnswers(t, o, 1)
		require.Len(t, got, 1)
		assert.Equal(t, lrrp.DocumentStopRequest, got[0].lrrp.Document)
	})
}

func cancelCommand(id string, l *locator.Locator) {
	l.Command(&pluginv1.LocationCommand{Radio: radio, Id: id, Action: "cancel"})
}

func TestACancelledCommandThatWasNotSentIsDropped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		command("c10", "once", l)
		cancelCommand("c10", l)
		heard(l)
		time.Sleep(11 * time.Minute)
		for _, a := range answers(t, o.sent()) {
			if a.lrrp != nil {
				assert.NotEqual(t, lrrp.DocumentImmediateRequest, a.lrrp.Document, "a cancelled command sends no request")
			}
		}
		assert.Nil(t, st.last("c10"), "a cancelled command reports no outcome, not even a failure at its expiry")
	})
}

func TestACancelOfAnotherCommandKeepsTheCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		track(l, 600)
		command("c11", "once", l)
		cancelCommand("c12", l)
		heard(l)
		got := waitAnswers(t, o, 1)
		require.Len(t, got, 1)
		assert.Equal(t, lrrp.DocumentImmediateRequest, got[0].lrrp.Document)
	})
}

func TestACancelOfACommandThatWasSentDoesNotRecallIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		heard(l)
		command("c13", "once", l)
		got := waitAnswers(t, o, 1)
		require.Len(t, got, 1)
		cancelCommand("c13", l)
		handle(l, radioBursts(t, immediateReport(t, got[0].lrrp.Request.RequestID), false))
		require.Eventually(t, func() bool { return st.last("c13").GetState() == "reported" }, 5*time.Second, 50*time.Millisecond)
	})
}

func TestARestoredRequestOfAnotherIntervalIsReplaced(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		st := withStatus(l)
		track(l, 600)
		l.Restore(&pluginv1.LocationStatus{
			Radio: radio, RequestId: idOf(0xFFFF0002), Service: service, IntervalSeconds: 1800, Slot: 2, ColorCode: 3, State: "reporting",
			SentAt: time.Now().UnixMilli(), ReportedAt: time.Now().UnixMilli(),
		})
		got := waitAnswers(t, o, 2)
		require.Len(t, got, 2)
		assert.Equal(t, lrrp.DocumentStopRequest, got[0].lrrp.Document)
		assert.Equal(t, idOf(0xFFFF0002), got[0].lrrp.Request.RequestID)
		assert.Equal(t, lrrp.DocumentTriggeredRequest, got[1].lrrp.Document)
		assert.Equal(t, uint32(600), got[1].lrrp.Request.Interval)
		assert.NotEqual(t, idOf(0xFFFF0002), got[1].lrrp.Request.RequestID, "the stop and the request never share an ID")
		assert.Equal(t, uint32(600), st.last("").GetIntervalSeconds())
	})
}

func TestARestoredRequestAfterTheTrackedRadiosKeepsItsInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o := newLocator(t)
		l.Restore(&pluginv1.LocationStatus{
			Radio: radio, RequestId: idOf(0xFFFF0003), Service: service, IntervalSeconds: 1800, Slot: 2, ColorCode: 3, State: "reporting",
			SentAt: time.Now().UnixMilli(), ReportedAt: time.Now().UnixMilli(),
		})
		track(l, 600)
		got := waitAnswers(t, o, 2)
		require.Len(t, got, 2)
		assert.Equal(t, lrrp.DocumentStopRequest, got[0].lrrp.Document)
		assert.Equal(t, idOf(0xFFFF0003), got[0].lrrp.Request.RequestID)
		assert.Equal(t, uint32(600), got[1].lrrp.Request.Interval)
	})
}

func TestAnIntervalChangeDuringACommandWaitsForTheCommand(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, o, req := registered(t, 600)
		st := withStatus(l)
		heard(l)
		id := req.Request.RequestID
		command("c14", "subscribe", l)
		got := waitAnswers(t, o, 3)
		require.Len(t, got, 3)
		l.SetTracking(tracking(true, 1800))
		time.Sleep(time.Second)
		assert.Len(t, answers(t, o.sent()), 3, "the request of the command is not replaced under it")

		handle(l, radioBursts(t, answerFrom(t, id, lrrp.ResultDuplicateRequest), false))
		require.Eventually(t, func() bool { return st.last("c14").GetState() == "accepted" }, 5*time.Second, 50*time.Millisecond)
		got = waitAnswers(t, o, 5)
		require.Len(t, got, 5)
		assert.Equal(t, lrrp.DocumentStopRequest, got[3].lrrp.Document)
		assert.Equal(t, id, got[3].lrrp.Request.RequestID)
		assert.Equal(t, uint32(1800), got[4].lrrp.Request.Interval, "the interval applies after the command")
	})
}

func TestTriggeredReportsPublishOnlyWhenTheStatusMoves(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, _, req := registered(t, 600)
		st := withStatus(l)
		id := binary.BigEndian.Uint32(req.Request.RequestID)
		handle(l, radioBursts(t, report(t, 30.2672, -97.7431, id), false))
		require.Eventually(t, func() bool { return st.count() == 1 }, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, "reporting", st.last("").GetState())

		for range 3 {
			time.Sleep(5 * time.Second)
			handle(l, radioBursts(t, report(t, 30.2672, -97.7431, id), false))
		}
		time.Sleep(time.Second)
		assert.Equal(t, 1, st.count(), "reports within the step change nothing that the hub shows")

		time.Sleep(time.Minute)
		handle(l, radioBursts(t, report(t, 30.2672, -97.7431, id), false))
		require.Eventually(t, func() bool { return st.count() == 2 }, 5*time.Second, 50*time.Millisecond)
	})
}
