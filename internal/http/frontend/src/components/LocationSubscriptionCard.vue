<!--
  SPDX-License-Identifier: AGPL-3.0-or-later
  DMRHub - Run a DMR network server in a single binary
  Copyright (C) 2023-2026 Jacob McSwain

  This program is free software: you can redistribute it and/or modify
  it under the terms of the GNU Affero General Public License as published by
  the Free Software Foundation, either version 3 of the License, or
  (at your option) any later version.

  This program is distributed in the hope that it will be useful,
  but WITHOUT ANY WARRANTY; without even the implied warranty of
  MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
  GNU Affero General Public License for more details.

  You should have received a copy of the GNU Affero General Public License
  along with this program. If not, see <https://www.gnu.org/licenses/>.

-->

<template>
  <Card data-test="lrrp-card">
    <CardHeader>
      <CardTitle class="flex items-center justify-between gap-3">
        <span>LRRP subscription</span>
        <span v-if="data" class="rounded-full px-2 py-0.5 text-xs font-semibold" :class="TONES[badge.tone]" data-test="lrrp-badge">
          {{ badge.label }}
        </span>
      </CardTitle>
    </CardHeader>
    <CardContent class="flex flex-col gap-3">
      <p v-if="loading" class="text-sm text-muted-foreground">Loading.</p>
      <template v-if="data">
        <dl class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-[13px]" data-test="lrrp-details">
          <template v-for="row in rows" :key="row.label">
            <dt class="text-muted-foreground">{{ row.label }}</dt>
            <dd :class="row.bad ? 'text-destructive' : ''" :title="row.title">{{ row.value }}</dd>
          </template>
        </dl>
        <p v-if="noteText" class="text-[13px] text-muted-foreground" data-test="lrrp-note">{{ noteText }}</p>
        <div v-if="cmd" class="rounded-md bg-muted/50 p-2 text-[13px]" :class="cmd.bad ? 'text-destructive' : ''" data-test="lrrp-command">
          <template v-if="cmd.active">
            <b>{{ cmd.name }}</b
            >: {{ cmd.text }}
            <ShadButton type="button" variant="outline" size="sm" :disabled="busy" data-test="lrrp-cancel" @click="send('cancel')">
              Cancel
            </ShadButton>
          </template>
          <template v-else>{{ cmd.text }}</template>
        </div>
        <div v-if="actions.length" class="flex flex-wrap gap-2">
          <ShadButton
            v-for="b in actions"
            :key="b.action"
            type="button"
            size="sm"
            :variant="b.primary ? 'default' : 'outline'"
            :disabled="busy || !b.enabled"
            :title="cooling ? `The radio takes the next command in ${formatDuration(retry)}` : undefined"
            :data-test="`lrrp-${b.action}`"
            @click="send(b.action)"
          >
            {{ b.label }}<template v-if="cooling && !commandActiveNow"> ({{ formatDuration(retry) }})</template>
          </ShadButton>
        </div>
        <p v-if="cooling" class="text-xs text-muted-foreground">A radio takes one command at a time.</p>
      </template>
      <p v-if="error" class="text-[13px] text-destructive" role="alert" data-test="lrrp-error">
        {{ error }}
        <ShadButton type="button" variant="outline" size="sm" :disabled="busy" data-test="lrrp-refresh" @click="refresh">Refresh</ShadButton>
      </p>
      <div v-else-if="data && !polling" class="flex">
        <ShadButton type="button" variant="outline" size="sm" :disabled="busy" data-test="lrrp-refresh" @click="refresh">Refresh</ShadButton>
      </div>
    </CardContent>
  </Card>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useDocumentVisibility } from '@vueuse/core';

import { Button as ShadButton } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import {
  actionName,
  badgeOf,
  buttons,
  commandActive,
  intervalChanging,
  needsPolling,
  note,
  POLL_SECONDS,
  type Tone,
} from '@/lib/locationSubscription';
import {
  formatAge,
  formatDuration,
  getLocationSubscription,
  postLocationSubscription,
  type LocationAction,
  type LocationSubscription,
} from '@/services/positions';
import { errorText } from '@/services/settings';

const props = defineProps<{
  radio: number;
  /** changes when the tracking settings of the radio were saved */
  saved?: number;
}>();

const TONES: Record<Tone, string> = {
  ok: 'bg-green-100 text-green-800 dark:bg-green-900/40 dark:text-green-300',
  wait: 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900/40 dark:text-yellow-300',
  bad: 'bg-red-100 text-red-800 dark:bg-red-900/40 dark:text-red-300',
  idle: 'bg-muted text-muted-foreground',
  warn: 'bg-orange-100 text-orange-800 dark:bg-orange-900/40 dark:text-orange-300',
};

const data = ref<LocationSubscription | null>(null);
const loading = ref(true);
const busy = ref(false);
const error = ref('');
const fetchedAt = ref(Date.now());
const now = ref(Date.now());
const visibility = useDocumentVisibility();

let poll: ReturnType<typeof setInterval> | undefined;
let tick: ReturnType<typeof setInterval> | undefined;

const polling = computed(() => visibility.value === 'visible' && !error.value && needsPolling(data.value));

const elapsed = computed(() => Math.max(0, Math.floor((now.value - fetchedAt.value) / 1000)));
const retry = computed(() => Math.max(0, (data.value?.retry_after_seconds ?? 0) - elapsed.value));
const commandActiveNow = computed(() => commandActive(data.value?.command));
const cooling = computed(() => retry.value > 0);

const badge = computed(() => badgeOf(data.value as LocationSubscription));
const noteText = computed(() => (data.value ? note(data.value) : ''));
const actions = computed(() => (data.value ? buttons(data.value, cooling.value) : []));

const minutes = (seconds: number) => formatDuration(seconds);
const when = (iso: string) => formatAge(iso, now.value);
const exact = (iso: string) => new Date(iso).toLocaleString();

type Row = { label: string; value: string; bad?: boolean; title?: string };

const rows = computed<Row[]>(() => {
  const d = data.value;
  if (!d || !d.tracking || !d.available && !d.subscription) {
    return [];
  }
  const sub = d.subscription;
  const out: Row[] = [];
  const at = (label: string, iso: string | undefined, none: string) =>
    out.push(iso ? { label, value: when(iso), title: exact(iso) } : { label, value: none });
  if (!sub) {
    out.push({ label: 'Interval', value: `${minutes(d.interval_seconds)} (as set above)` });
    out.push({ label: 'Request', value: 'not sent yet' });
    return out;
  }
  if (sub.state === 'failed' || sub.state === 'stop_failed') {
    out.push({ label: 'Detail', value: sub.detail ?? '' });
  }
  if (intervalChanging(d)) {
    out.push({ label: 'Interval set', value: minutes(d.interval_seconds) });
    out.push({ label: 'Radio runs', value: `${minutes(sub.interval_seconds)} (not yet applied)`, bad: true });
  } else if (sub.state !== 'stopped' && sub.state !== 'stop_failed') {
    out.push({ label: 'Interval', value: minutes(sub.interval_seconds) });
  }
  switch (sub.state) {
    case 'pending':
      at('Sent', sub.sent_at, '');
      out.push({ label: 'Answer', value: 'waiting (fails after 1 min)' });
      break;
    case 'accepted':
      at('Accepted', sub.acknowledged_at, '');
      at('Last report', sub.reported_at, 'none yet');
      break;
    case 'reporting':
    case 'stale':
    case 'stopped':
      at('Last report', sub.reported_at, 'none yet');
      break;
    case 'stopping':
      at('Stop sent', sub.sent_at, '');
      break;
    default:
      break;
  }
  return out;
});

const cmd = computed(() => {
  const c = data.value?.command;
  if (!c || c.state === 'cancelled') {
    return null;
  }
  const name = actionName(c.action);
  const sent = c.sent_at ?? c.created_at;
  switch (c.state) {
    case 'queued':
      return { active: true, name, text: 'queued, waiting for the Locator (up to 10 min).', bad: false };
    case 'pending':
      return { active: true, name, text: `sent ${when(sent)}, waiting for the radio (fails after 1 min).`, bad: false };
    case 'failed':
      return { active: false, name, text: `${name} failed: ${c.detail ?? 'No answer in time'}.`, bad: true };
    default:
      return { active: false, name, text: `${name}: ${c.state} ${when(sent)}.`, bad: false };
  }
});

const refresh = async () => {
  try {
    data.value = await getLocationSubscription(props.radio);
    fetchedAt.value = Date.now();
    now.value = fetchedAt.value;
    error.value = '';
  } catch (err) {
    const age = data.value ? ` Showing the state from ${formatDuration((Date.now() - fetchedAt.value) / 1000)} ago.` : '';
    error.value = `Could not refresh (${errorText(err, 'network error')}).${age}`;
  } finally {
    loading.value = false;
  }
};

const send = async (action: LocationAction) => {
  busy.value = true;
  try {
    data.value = await postLocationSubscription(props.radio, action);
    fetchedAt.value = Date.now();
    now.value = fetchedAt.value;
    error.value = '';
  } catch (err) {
    error.value = errorText(err, 'Could not send the command. Try again later.');
  } finally {
    busy.value = false;
  }
};

const stopTimers = () => {
  clearInterval(poll);
  poll = undefined;
};

watch(
  polling,
  (on) => {
    stopTimers();
    if (on) {
      void refresh();
      poll = setInterval(() => void refresh(), POLL_SECONDS * 1000);
    }
  },
  { flush: 'post' },
);

watch(visibility, (v) => {
  if (v === 'visible' && !polling.value && data.value) {
    void refresh();
  }
});

watch(
  () => props.saved,
  () => void refresh(),
);

onMounted(() => {
  void refresh();
  tick = setInterval(() => {
    now.value = Date.now();
  }, 1000);
});

onBeforeUnmount(() => {
  stopTimers();
  clearInterval(tick);
});
</script>
