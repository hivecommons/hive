<script setup>
import { computed } from 'vue';
import { STAGE_LABELS } from '../fixtures/activity-and-agent.js';

const props = defineProps({
  open: {
    type: Boolean,
    default: false,
  },
  item: {
    type: Object,
    default: null,
  },
});

const emit = defineEmits(['update:open', 'decide']);

const isOpen = computed({
  get: () => props.open,
  set: (v) => emit('update:open', v),
});

function stageLabel(stage) {
  return STAGE_LABELS[stage] || `Stage ${stage}`;
}
</script>

<template>
  <UDrawer
    v-model:open="isOpen"
    :title="item ? `${item.repo} #${item.number}` : 'Activity detail'"
    :description="item ? item.title : ''"
  >
    <template #body>
      <div v-if="item" class="space-y-4 pb-4">
        <div class="flex flex-wrap items-center gap-2">
          <UBadge color="neutral" variant="subtle" size="sm">
            {{ item.kind.toUpperCase() }}
          </UBadge>
          <UBadge color="primary" variant="soft" size="sm">
            {{ stageLabel(item.stage) }}
          </UBadge>
          <UBadge v-if="item.manual_merge" color="warning" variant="soft" size="sm">
            Manual merge · {{ item.human_merge_reason_text || 'review required' }}
          </UBadge>
          <UBadge v-if="item.operator_action_count" color="warning" variant="soft" size="sm">
            {{ item.operator_action_count }} operator action
          </UBadge>
        </div>

        <p v-if="item.reason" class="text-sm text-muted">
          {{ item.reason }}
        </p>

        <div v-if="item.decision_needed" class="rounded-lg border border-warning/40 bg-warning/10 p-3 space-y-2.5">
          <div class="text-xs font-semibold uppercase tracking-wide text-warning">
            Decision needed
          </div>
          <p class="text-sm font-medium">{{ item.decision_needed.question }}</p>
          <p v-if="item.decision_needed.blocker" class="text-xs text-muted">
            {{ item.decision_needed.blocker }}
          </p>
          <div v-if="item.decision_needed.resolved" class="text-xs font-medium text-success">
            Mocked decision recorded: {{ item.decision_needed.resolved }}
          </div>
          <div v-else class="flex flex-col gap-2 pt-1">
            <UButton
              v-for="opt in item.decision_needed.options"
              :key="opt.action"
              :color="opt.color || 'neutral'"
              :variant="opt.color === 'primary' ? 'solid' : 'outline'"
              size="md"
              class="min-h-11 justify-center"
              data-action="decideItem"
              :data-number="item.number"
              :data-decision="opt.action"
              @click="emit('decide', { repo: item.repo, number: item.number, option: opt })"
            >
              {{ opt.label }}
            </UButton>
          </div>
        </div>

        <div v-if="item.linked_prs?.length" class="space-y-3">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
            Linked Pull Requests ({{ item.linked_prs.length }})
          </h3>

          <div
            v-for="pr in item.linked_prs"
            :key="pr.number"
            class="rounded-lg border border-default p-3 space-y-2"
          >
            <div class="flex items-center justify-between gap-2">
              <span class="text-xs font-semibold">#{{ pr.number }} · {{ pr.base_ref }}</span>
              <UBadge
                :color="pr.decision_needed && !pr.decision_needed.resolved ? 'warning' : 'neutral'"
                variant="soft"
                size="xs"
              >
                {{ stageLabel(pr.stage) }}
              </UBadge>
            </div>
            <p class="text-sm font-medium leading-snug">{{ pr.title }}</p>
            <div class="flex flex-wrap gap-1.5 text-xs">
              <UBadge v-if="pr.ci_activity" :color="pr.ci_activity.state === 'passing' ? 'success' : pr.ci_activity.state === 'failing' ? 'error' : 'neutral'" variant="subtle" size="xs">
                {{ pr.ci_activity.caption }}
              </UBadge>
              <UBadge v-if="pr.review_activity" :color="pr.review_activity.state === 'approved' ? 'success' : 'warning'" variant="subtle" size="xs">
                {{ pr.review_activity.caption }}
              </UBadge>
            </div>
            <p v-if="pr.caption || pr.reason" class="text-xs text-muted">
              {{ pr.reason || pr.caption }}
            </p>

            <div v-if="pr.decision_needed" class="rounded-md bg-warning/10 p-2.5 space-y-2">
              <p class="text-xs font-semibold text-warning">{{ pr.decision_needed.question }}</p>
              <div v-if="pr.decision_needed.resolved" class="text-xs font-medium text-success">
                Mocked decision recorded: {{ pr.decision_needed.resolved }}
              </div>
              <div v-else class="flex flex-col gap-2">
                <UButton
                  v-for="opt in pr.decision_needed.options"
                  :key="opt.action"
                  :color="opt.color || 'neutral'"
                  :variant="opt.color === 'primary' ? 'solid' : 'outline'"
                  size="sm"
                  class="min-h-11 justify-center"
                  data-action="decideItem"
                  :data-number="pr.number"
                  :data-decision="opt.action"
                  @click="emit('decide', { repo: item.repo, number: pr.number, option: opt })"
                >
                  {{ opt.label }}
                </UButton>
              </div>
            </div>
          </div>
        </div>
      </div>
    </template>
  </UDrawer>
</template>
