<script setup>
import { computed, ref } from 'vue';
import { STAGE_LABELS } from '../fixtures/activity-and-agent.js';

const props = defineProps({
  rows: {
    type: Array,
    required: true,
  },
});

const emit = defineEmits(['open-detail', 'decide']);

const activeFilter = ref('all');
const density = ref('compact');

const filterOptions = [
  { key: 'all', label: 'All' },
  { key: 'waiting', label: 'Waiting on you' },
  { key: 'prs', label: 'With PRs' },
  { key: 'issues', label: 'Issues' },
];

function rowNeedsPerson(row) {
  if (row.manual_merge || row.operator_action_count > 0) return true;
  if (row.decision_needed && !row.decision_needed.resolved) return true;
  return (row.linked_prs || []).some((pr) => pr.decision_needed && !pr.decision_needed.resolved);
}

function rowDecisionPr(row) {
  return (row.linked_prs || []).find((pr) => pr.decision_needed && !pr.decision_needed.resolved) || null;
}

const filteredRows = computed(() => {
  return props.rows.filter((row) => {
    if (activeFilter.value === 'waiting') return rowNeedsPerson(row);
    if (activeFilter.value === 'prs') return row.kind === 'pr' || (row.linked_prs && row.linked_prs.length > 0);
    if (activeFilter.value === 'issues') return row.kind === 'issue';
    return true;
  });
});

function stageLabel(stage) {
  return STAGE_LABELS[stage] || `Stage ${stage}`;
}
</script>

<template>
  <section id="activity-monitor-section" class="space-y-3" :data-ham-density="density">
    <div class="flex items-center justify-between gap-2">
      <div class="text-xs text-muted">
        Showing {{ filteredRows.length }} of {{ rows.length }}
      </div>
      <div class="flex items-center gap-1">
        <UButton
          size="xs"
          :variant="density === 'compact' ? 'solid' : 'ghost'"
          :color="density === 'compact' ? 'neutral' : 'neutral'"
          class="min-h-11 px-3"
          data-action="hamDensitySet"
          data-ham-density-opt="compact"
          @click="density = 'compact'"
        >
          Compact
        </UButton>
        <UButton
          size="xs"
          :variant="density === 'comfortable' ? 'solid' : 'ghost'"
          color="neutral"
          class="min-h-11 px-3"
          data-action="hamDensitySet"
          data-ham-density-opt="comfortable"
          @click="density = 'comfortable'"
        >
          Comfy
        </UButton>
      </div>
    </div>

    <div class="flex flex-wrap gap-1.5">
      <UButton
        v-for="f in filterOptions"
        :key="f.key"
        size="sm"
        :color="activeFilter === f.key ? 'primary' : 'neutral'"
        :variant="activeFilter === f.key ? 'solid' : 'outline'"
        class="min-h-11 px-3"
        data-action="hamFilter"
        :data-filter="f.key"
        @click="activeFilter = f.key"
      >
        {{ f.label }}
      </UButton>
    </div>

    <div class="space-y-2.5">
      <UCard
        v-for="row in filteredRows"
        :key="`${row.repo}-${row.kind}-${row.number}`"
        class="w-full"
        :ui="{ body: density === 'comfortable' ? 'p-4 space-y-2.5' : 'p-3 space-y-2' }"
      >
        <div class="flex items-center justify-between gap-2 min-w-0">
          <div class="flex items-center gap-1.5 min-w-0">
            <UBadge color="neutral" variant="subtle" size="xs" class="shrink-0">
              {{ row.repo.split('/')[1] || row.repo }}
            </UBadge>
            <span class="text-xs font-semibold text-muted shrink-0">#{{ row.number }}</span>
          </div>
          <UBadge
            :color="rowNeedsPerson(row) ? 'warning' : 'neutral'"
            variant="soft"
            size="xs"
            class="shrink-0"
          >
            {{ rowDecisionPr(row) ? 'Needs decision' : row.manual_merge ? 'Manual merge' : stageLabel(row.stage) }}
          </UBadge>
        </div>

        <p
          class="font-medium leading-snug line-clamp-2"
          :class="density === 'comfortable' ? 'text-base' : 'text-sm'"
        >
          {{ row.title }}
        </p>

        <div v-if="row.linked_prs?.length" class="flex flex-wrap gap-1.5">
          <UBadge
            v-for="pr in row.linked_prs"
            :key="pr.number"
            :color="pr.decision_needed && !pr.decision_needed.resolved ? 'warning' : 'neutral'"
            variant="outline"
            size="xs"
          >
            PR #{{ pr.number }} · {{ stageLabel(pr.stage) }}
          </UBadge>
        </div>

        <div
          v-if="rowDecisionPr(row)"
          class="rounded-md bg-warning/10 border border-warning/30 px-2.5 py-2 text-xs space-y-1.5"
        >
          <div class="font-semibold text-warning">
            PR #{{ rowDecisionPr(row).number }}: {{ rowDecisionPr(row).decision_needed.question }}
          </div>
          <div class="flex flex-wrap gap-2">
            <UButton
              color="primary"
              size="sm"
              class="min-h-11 flex-1 justify-center"
              data-action="decideItem"
              :data-number="rowDecisionPr(row).number"
              data-decision="decide:approve"
              @click="emit('decide', { repo: row.repo, number: rowDecisionPr(row).number, option: { action: 'decide:approve', label: 'Approve admission edit' } })"
            >
              Approve
            </UButton>
            <UButton
              color="neutral"
              variant="outline"
              size="sm"
              class="min-h-11 flex-1 justify-center"
              data-action="openItemDetail"
              :data-number="row.number"
              @click="emit('open-detail', row)"
            >
              Options…
            </UButton>
          </div>
        </div>

        <div class="flex items-center justify-between gap-2 pt-0.5">
          <span class="text-xs text-muted truncate">
            {{ row.manual_merge ? 'Unblocked for manual merge' : row.operator_action_count ? 'Needs operator triage' : `${row.linked_prs?.length || 0} linked PRs` }}
          </span>
          <UButton
            color="neutral"
            variant="ghost"
            size="sm"
            class="min-h-11 shrink-0"
            data-action="openItemDetail"
            :data-number="row.number"
            @click="emit('open-detail', row)"
          >
            Inspect
          </UButton>
        </div>
      </UCard>
    </div>
  </section>
</template>
