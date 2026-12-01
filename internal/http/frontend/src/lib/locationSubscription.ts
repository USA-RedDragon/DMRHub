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
import type { LocationAction, LocationCommand, LocationSubscription } from '@/services/positions';

export type Tone = 'ok' | 'wait' | 'bad' | 'idle' | 'warn';

export type Badge = { label: string; tone: Tone };

export type ActionButton = {
  action: Exclude<LocationAction, 'cancel'>;
  label: string;
  primary: boolean;
  enabled: boolean;
};

export const POLL_SECONDS = 5;

const STATES: Record<string, Badge> = {
  configured: { label: 'Configured', tone: 'idle' },
  pending: { label: 'Pending', tone: 'wait' },
  accepted: { label: 'Accepted', tone: 'ok' },
  reporting: { label: 'Reporting', tone: 'ok' },
  stale: { label: 'Stale', tone: 'warn' },
  stopping: { label: 'Stopping', tone: 'wait' },
  stopped: { label: 'Stopped', tone: 'idle' },
  stop_failed: { label: 'Stop failed', tone: 'bad' },
  failed: { label: 'Failed', tone: 'bad' },
};

export function actionName(action: LocationCommand['action']): string {
  return { subscribe: 'Send subscription', once: 'Request position once', unsubscribe: 'Unsubscribe' }[action];
}

export function commandActive(c: LocationCommand | undefined): boolean {
  return !!c && (c.state === 'queued' || c.state === 'pending');
}

/** needsPolling is whether a state can still change by itself in the next seconds. */
export function needsPolling(s: LocationSubscription | null): boolean {
  if (!s) {
    return false;
  }
  return commandActive(s.command) || s.subscription?.state === 'pending' || s.subscription?.state === 'stopping';
}

export function badgeOf(s: LocationSubscription): Badge {
  if (!s.tracking) {
    return { label: 'Not tracking', tone: 'idle' };
  }
  if (!s.available) {
    return { label: 'Unavailable', tone: 'idle' };
  }
  const sub = s.subscription;
  if (!sub) {
    return STATES.configured;
  }
  const b = STATES[sub.state] ?? { label: sub.state, tone: 'idle' };
  if (sub.state === 'accepted' && !sub.reported_at && /gps/i.test(sub.detail ?? '')) {
    return { ...b, tone: 'wait' };
  }
  return b;
}

export function intervalChanging(s: LocationSubscription): boolean {
  const sub = s.subscription;
  return !!sub && s.tracking && sub.interval_seconds > 0 && sub.interval_seconds !== s.interval_seconds && sub.state !== 'stopped';
}

export function note(s: LocationSubscription): string {
  if (!s.tracking) {
    return 'Turn on position tracking above to manage the LRRP subscription.';
  }
  if (!s.available) {
    return 'The location service is not running, so commands cannot be sent. The stored state below is from the last time it ran.';
  }
  const sub = s.subscription;
  if (!sub) {
    return 'DMRHub sends the request when the radio registers or is next heard.';
  }
  switch (sub.state) {
    case 'accepted':
      return /gps/i.test(sub.detail ?? '') && !sub.reported_at
        ? 'The radio has no GPS fix yet (No GPS). It reports once it has one. This is not an error.'
        : 'The radio runs the request. A duplicate-request answer to a resend also shows here.';
    case 'stale':
      return 'No report or answer for 3 intervals. Resend the request, or check that the radio is on and in range.';
    case 'stopped':
      return 'The radio acknowledged the stop. Saved positions are kept.';
    case 'stop_failed':
      return 'The radio may still report. DMRHub stops it again when it does, or you can try Unsubscribe.';
    default:
      return '';
  }
}

export function buttons(s: LocationSubscription, cooling: boolean): ActionButton[] {
  const state = s.subscription?.state ?? 'configured';
  const idle = s.tracking && s.available && !commandActive(s.command) && !cooling;
  const free = (extra: boolean) => idle && extra;
  const fresh = state === 'configured' || state === 'stopped';
  const subscribe: ActionButton = {
    action: 'subscribe',
    label: fresh ? 'Send subscription' : 'Resend subscription',
    primary: fresh || state === 'stale' || state === 'failed',
    enabled: free(state !== 'pending' && state !== 'stopping'),
  };
  const once: ActionButton = { action: 'once', label: 'Request position once', primary: false, enabled: free(state !== 'stopping') };
  const unsubscribe: ActionButton = {
    action: 'unsubscribe',
    label: state === 'stop_failed' ? 'Unsubscribe again' : 'Unsubscribe',
    primary: state === 'stop_failed',
    enabled: free(['accepted', 'reporting', 'stale', 'stop_failed'].includes(state)),
  };
  if (!s.available) {
    return [];
  }
  if (!s.tracking) {
    return [subscribe, once];
  }
  if (state === 'stop_failed') {
    return [unsubscribe];
  }
  if (state === 'failed') {
    return [subscribe, once];
  }
  return [subscribe, once, unsubscribe];
}
