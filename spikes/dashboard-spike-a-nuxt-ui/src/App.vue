<script setup>
import { computed, ref } from 'vue';
import ActivityMonitor from './components/ActivityMonitor.vue';
import ActivityDetailSheet from './components/ActivityDetailSheet.vue';
import AgentCard from './components/AgentCard.vue';
import {
  FIXTURE_META,
  createInitialActivityRows,
  createInitialAgent,
} from './fixtures/activity-and-agent.js';

const activeTab = ref('activity');
const isDark = ref(false);
const moreOpen = ref(false);
const detailOpen = ref(false);
const selectedItem = ref(null);
const accountMenuOpen = ref(false);

const rows = ref(createInitialActivityRows());
const agent = ref(createInitialAgent());
const lastMockAction = ref('Fixture loaded (offline mock, no live API calls)');

const waitingOnYouCount = computed(() => {
  let count = 0;
  for (const row of rows.value) {
    const hasDecision =
      (row.decision_needed && !row.decision_needed.resolved) ||
      (row.linked_prs || []).some((pr) => pr.decision_needed && !pr.decision_needed.resolved);
    if (hasDecision || row.manual_merge || row.operator_action_count > 0) {
      count++;
    }
  }
  return count;
});

function toggleTheme() {
  isDark.value = !isDark.value;
  document.documentElement.classList.toggle('dark', isDark.value);
}

function openDetail(item) {
  selectedItem.value = item;
  detailOpen.value = true;
}

function handleTogglePause(agentName) {
  if (agent.value.name !== agentName) return;
  agent.value.paused = !agent.value.paused;
  agent.value.state = agent.value.paused ? 'paused' : 'running';
  lastMockAction.value = agent.value.paused
    ? `Mocked pause on ${agentName}`
    : `Mocked resume on ${agentName}`;
}

function handleDecide({ repo, number, option }) {
  for (const row of rows.value) {
    if (row.repo === repo && row.number === number && row.decision_needed) {
      row.decision_needed.resolved = option.label;
    }
    for (const pr of row.linked_prs || []) {
      if (row.repo === repo && pr.number === number && pr.decision_needed) {
        pr.decision_needed.resolved = option.label;
      }
    }
  }
  lastMockAction.value = `Mocked decision "${option.label}" on ${repo}#${number}`;
}
</script>

<template>
  <UApp>
    <div class="min-h-dvh flex flex-col bg-default text-default">
      <!-- Fixed phone top bar: hive name, Waiting on you count, theme & account -->
      <header class="sticky top-0 z-30 border-b border-default bg-default/95 backdrop-blur hive-safe-top">
        <div class="mx-auto flex max-w-2xl items-center justify-between gap-2 px-3 py-1.5">
          <div class="flex items-center gap-2 min-w-0">
            <span class="font-semibold text-sm truncate">🐝 hivecommons</span>
            <UBadge
              id="waiting-on-you-count"
              :color="waitingOnYouCount > 0 ? 'warning' : 'success'"
              variant="soft"
              size="sm"
              class="shrink-0"
              data-action="filterWaiting"
              @click="activeTab = 'review'"
            >
              Waiting: {{ waitingOnYouCount }}
            </UBadge>
          </div>

          <div class="flex items-center gap-1 shrink-0">
            <UButton
              color="neutral"
              variant="ghost"
              size="sm"
              class="min-h-11 min-w-11 justify-center"
              :aria-label="isDark ? 'Switch to light theme' : 'Switch to dark theme'"
              data-action="toggleTheme"
              @click="toggleTheme"
            >
              {{ isDark ? '☀️' : '🌙' }}
            </UButton>
            <UButton
              id="oc-gh-user-btn"
              color="neutral"
              variant="outline"
              size="sm"
              class="min-h-11 px-2.5"
              data-action="toggleAccountMenu"
              @click="accountMenuOpen = !accountMenuOpen"
            >
              @operator
            </UButton>
          </div>
        </div>
      </header>

      <!-- Main scrollable content -->
      <main class="mx-auto w-full max-w-2xl flex-1 px-3 py-3 pb-24 space-y-4">
        <div class="rounded-md bg-elevated px-3 py-2 text-xs text-muted flex items-center justify-between gap-2">
          <span class="truncate">{{ lastMockAction }}</span>
          <span class="shrink-0 font-mono">{{ FIXTURE_META.baseCommit }}</span>
        </div>

        <template v-if="activeTab === 'activity'">
          <AgentCard :agent="agent" @toggle-pause="handleTogglePause" />
          <ActivityMonitor
            :rows="rows"
            @open-detail="openDetail"
            @decide="handleDecide"
          />
        </template>

        <template v-else-if="activeTab === 'agents'">
          <AgentCard :agent="agent" @toggle-pause="handleTogglePause" />
        </template>

        <template v-else-if="activeTab === 'review'">
          <ActivityMonitor
            :rows="rows.filter(r => r.manual_merge || r.operator_action_count > 0 || (r.linked_prs || []).some(p => p.decision_needed && !p.decision_needed.resolved))"
            @open-detail="openDetail"
            @decide="handleDecide"
          />
        </template>
      </main>

      <!-- Fixed phone bottom navigation bar -->
      <nav
        aria-label="Primary"
        class="fixed bottom-0 inset-x-0 z-30 border-t border-default bg-default/95 backdrop-blur hive-safe-bottom"
      >
        <div class="mx-auto grid max-w-2xl grid-cols-4 gap-1 px-2 py-1">
          <UButton
            v-for="tab in [
              { key: 'activity', label: 'Activity' },
              { key: 'agents', label: 'Agents' },
              { key: 'review', label: `Review (${waitingOnYouCount})` },
              { key: 'more', label: 'More' },
            ]"
            :key="tab.key"
            :color="activeTab === tab.key ? 'primary' : 'neutral'"
            :variant="activeTab === tab.key ? 'soft' : 'ghost'"
            size="sm"
            class="min-h-11 justify-center text-xs"
            data-action="switchPhoneTab"
            :data-tab="tab.key"
            @click="tab.key === 'more' ? (moreOpen = true) : (activeTab = tab.key)"
          >
            {{ tab.label }}
          </UButton>
        </div>
      </nav>

      <ActivityDetailSheet
        v-model:open="detailOpen"
        :item="selectedItem"
        @decide="handleDecide"
      />

      <UDrawer v-model:open="moreOpen" title="Sections" description="Full dashboard navigation (spike preview)">
        <template #body>
          <div class="space-y-2 pb-4 text-sm">
            <p class="text-xs text-muted">
              Spike A implements Activity Monitor, Activity Detail Sheet, and Agent Pause/Resume.
              Other sections stay reachable here in the strangler-pattern shell.
            </p>
            <UButton
              block
              color="neutral"
              variant="outline"
              class="min-h-11"
              @click="activeTab = 'activity'; moreOpen = false"
            >
              Back to Activity &amp; Agent
            </UButton>
          </div>
        </template>
      </UDrawer>

      <UDrawer v-model:open="accountMenuOpen" title="Operator Account" description="Signed in as @operator (mock fixture)">
        <template #body>
          <div class="space-y-2 pb-4 text-sm">
            <p class="text-xs text-muted">Role: owner (mocked)</p>
            <UButton
              block
              color="neutral"
              variant="outline"
              class="min-h-11"
              @click="toggleTheme(); accountMenuOpen = false"
            >
              Toggle {{ isDark ? 'Light' : 'Dark' }} Theme
            </UButton>
          </div>
        </template>
      </UDrawer>
    </div>
  </UApp>
</template>
