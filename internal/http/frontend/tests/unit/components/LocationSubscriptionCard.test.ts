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
import { describe, it, expect, vi, beforeEach, afterEach, type Mock } from 'vitest';
import { flushPromises, mount } from '@vue/test-utils';

vi.mock('@/services/API', () => ({
  default: {
    get: vi.fn(),
    post: vi.fn(),
  },
}));

import API from '@/services/API';
import LocationSubscriptionCard from '@/components/LocationSubscriptionCard.vue';
import { formatDuration } from '@/services/positions';

const mockAPI = API as unknown as { get: Mock; post: Mock };

const iso = (secondsAgo: number) => new Date(Date.now() - secondsAgo * 1000).toISOString();

function view(over: Record<string, unknown> = {}) {
  return {
    radio_id: 3009999,
    tracking: true,
    interval_seconds: 600,
    available: true,
    subscription: { state: 'reporting', interval_seconds: 600, reported_at: iso(180) },
    ...over,
  };
}

async function card(data: unknown) {
  mockAPI.get.mockResolvedValue({ data });
  const wrapper = mount(LocationSubscriptionCard, { props: { radio: 3009999 } });
  await flushPromises();
  return wrapper;
}

describe('formatDuration', () => {
  it('writes whole units', () => {
    expect(formatDuration(45)).toBe('45 s');
    expect(formatDuration(600)).toBe('10 min');
    expect(formatDuration(3900)).toBe('1 h 5 min');
    expect(formatDuration(90)).toBe('1 min 30 s');
  });
});

describe('LocationSubscriptionCard', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it('shows a reporting subscription with its interval and last report', async () => {
    const w = await card(view());
    expect(w.get('[data-test=lrrp-badge]').text()).toBe('Reporting');
    expect(w.get('[data-test=lrrp-details]').text()).toContain('10 min');
    expect(w.get('[data-test=lrrp-details]').text()).toContain('3 min ago');
    expect(w.find('[data-test=lrrp-unsubscribe]').attributes('disabled')).toBeUndefined();
    expect(w.get('[data-test=lrrp-subscribe]').text()).toBe('Resend subscription');
  });

  it('offers only the first request of a radio that has none', async () => {
    const w = await card(view({ subscription: undefined }));
    expect(w.get('[data-test=lrrp-badge]').text()).toBe('Configured');
    expect(w.get('[data-test=lrrp-subscribe]').text()).toBe('Send subscription');
    expect(w.get('[data-test=lrrp-unsubscribe]').attributes('disabled')).toBeDefined();
  });

  it('asks to turn tracking on when it is off', async () => {
    const w = await card(view({ tracking: false, subscription: undefined }));
    expect(w.get('[data-test=lrrp-badge]').text()).toBe('Not tracking');
    expect(w.get('[data-test=lrrp-note]').text()).toContain('Turn on position tracking');
    expect(w.get('[data-test=lrrp-subscribe]').attributes('disabled')).toBeDefined();
  });

  it('shows a changing interval only while the radio runs another one', async () => {
    const w = await card(view({ interval_seconds: 1800 }));
    expect(w.get('[data-test=lrrp-details]').text()).toContain('30 min');
    expect(w.get('[data-test=lrrp-details]').text()).toContain('10 min (not yet applied)');
  });

  it('shows the cooldown on the buttons and counts it down', async () => {
    const w = await card(view({ retry_after_seconds: 22, command: { action: 'once', state: 'reported', created_at: iso(30), sent_at: iso(20) } }));
    expect(w.get('[data-test=lrrp-once]').text()).toContain('(22 s)');
    expect(w.get('[data-test=lrrp-once]').attributes('disabled')).toBeDefined();
    await vi.advanceTimersByTimeAsync(23000);
    expect(w.get('[data-test=lrrp-once]').attributes('disabled')).toBeUndefined();
  });

  it('polls while a command waits and stops when it ends', async () => {
    const waiting = view({ command: { action: 'once', state: 'pending', created_at: iso(9), sent_at: iso(8) } });
    mockAPI.get.mockResolvedValue({ data: waiting });
    const w = mount(LocationSubscriptionCard, { props: { radio: 3009999 } });
    await flushPromises();
    const first = mockAPI.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(5000);
    expect(mockAPI.get.mock.calls.length).toBeGreaterThan(first);
    expect(w.find('[data-test=lrrp-cancel]').exists()).toBe(true);

    mockAPI.get.mockResolvedValue({ data: view({ command: { action: 'once', state: 'reported', created_at: iso(30), sent_at: iso(20) } }) });
    await vi.advanceTimersByTimeAsync(5000);
    const settled = mockAPI.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(30000);
    expect(mockAPI.get.mock.calls.length).toBe(settled);
    expect(w.find('[data-test=lrrp-refresh]').exists()).toBe(true);
  });

  it('does not poll a settled state', async () => {
    await card(view());
    const n = mockAPI.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(30000);
    expect(mockAPI.get.mock.calls.length).toBe(n);
  });

  it('stops polling while the tab is hidden', async () => {
    const w = await card(view({ command: { action: 'once', state: 'pending', created_at: iso(9), sent_at: iso(8) } }));
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
    document.dispatchEvent(new Event('visibilitychange'));
    await flushPromises();
    const n = mockAPI.get.mock.calls.length;
    await vi.advanceTimersByTimeAsync(30000);
    expect(mockAPI.get.mock.calls.length).toBe(n);
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
    document.dispatchEvent(new Event('visibilitychange'));
    await flushPromises();
    expect(mockAPI.get.mock.calls.length).toBeGreaterThan(n);
    w.unmount();
  });

  it('keeps the state and shows an error when a refresh fails', async () => {
    const w = await card(view());
    mockAPI.get.mockRejectedValue(new Error('offline'));
    await w.get('[data-test=lrrp-refresh]').trigger('click');
    await flushPromises();
    expect(w.get('[data-test=lrrp-error]').text()).toContain('Could not refresh (network error)');
    expect(w.get('[data-test=lrrp-badge]').text()).toBe('Reporting');
  });

  it('sends a command and shows the answer', async () => {
    const w = await card(view());
    const queued = { data: view({ command: { action: 'once', state: 'queued', created_at: iso(0) } }) };
    mockAPI.post.mockResolvedValue(queued);
    mockAPI.get.mockResolvedValue(queued);
    await w.get('[data-test=lrrp-once]').trigger('click');
    await flushPromises();
    expect(mockAPI.post).toHaveBeenCalledWith('/positions/3009999/subscription', { action: 'once' });
    expect(w.get('[data-test=lrrp-command]').text()).toContain('queued, waiting for the Locator');
  });

  it('cancels a waiting command', async () => {
    const w = await card(view({ command: { action: 'once', state: 'queued', created_at: iso(5) } }));
    const cancelled = { data: view({ command: { action: 'once', state: 'cancelled', created_at: iso(5) } }) };
    mockAPI.post.mockResolvedValue(cancelled);
    mockAPI.get.mockResolvedValue(cancelled);
    await w.get('[data-test=lrrp-cancel]').trigger('click');
    await flushPromises();
    expect(mockAPI.post).toHaveBeenCalledWith('/positions/3009999/subscription', { action: 'cancel' });
    expect(w.find('[data-test=lrrp-command]').exists()).toBe(false);
  });

  it('shows the server error of a refused command', async () => {
    const w = await card(view());
    mockAPI.post.mockRejectedValue({ response: { status: 429, data: { error: 'Too many location commands. Try again in a minute' } } });
    await w.get('[data-test=lrrp-once]').trigger('click');
    await flushPromises();
    expect(w.get('[data-test=lrrp-error]').text()).toContain('Too many location commands');
  });

  it('takes the 429 of a busy radio as its state', async () => {
    const w = await card(view());
    mockAPI.post.mockRejectedValue({ response: { status: 429, data: view({ retry_after_seconds: 12 }) } });
    await w.get('[data-test=lrrp-once]').trigger('click');
    await flushPromises();
    expect(w.find('[data-test=lrrp-error]').exists()).toBe(false);
    expect(w.get('[data-test=lrrp-once]').text()).toContain('(12 s)');
  });

  it('marks a missing location service as unavailable', async () => {
    const w = await card(view({ available: false }));
    expect(w.get('[data-test=lrrp-badge]').text()).toBe('Unavailable');
    expect(w.find('[data-test=lrrp-once]').exists()).toBe(false);
  });
});
