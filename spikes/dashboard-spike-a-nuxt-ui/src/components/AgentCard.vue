<script setup>
const props = defineProps({
  agent: {
    type: Object,
    required: true,
  },
});

const emit = defineEmits(['toggle-pause']);
</script>

<template>
  <UCard
    :id="`agent-card-${agent.name}`"
    class="w-full"
    :ui="{ body: 'p-4 space-y-3' }"
  >
    <div class="flex items-start justify-between gap-3">
      <div class="flex items-center gap-2.5 min-w-0">
        <span
          class="inline-block size-2.5 shrink-0 rounded-full"
          :class="agent.paused ? 'bg-error-500' : agent.busy === 'working' ? 'bg-primary-500 animate-pulse' : 'bg-success-500'"
          :data-status="agent.paused ? 'paused' : agent.busy"
          aria-hidden="true"
        />
        <span class="text-base font-semibold truncate">
          {{ agent.emoji }} {{ agent.displayName }}
        </span>
        <UBadge
          v-if="agent.sandboxed"
          color="neutral"
          variant="subtle"
          size="xs"
        >
          sandboxed
        </UBadge>
      </div>

      <UBadge
        :color="agent.paused ? 'error' : 'success'"
        variant="soft"
        size="sm"
        class="shrink-0"
      >
        {{ agent.paused ? 'Paused' : agent.busy === 'working' ? 'Working' : 'Idle' }}
      </UBadge>
    </div>

    <div class="grid grid-cols-2 gap-2 text-xs">
      <div class="rounded-md bg-elevated px-2.5 py-2 min-w-0">
        <div class="text-muted">CLI / Model</div>
        <div class="font-medium truncate">{{ agent.cli }} · {{ agent.model }}</div>
      </div>
      <div class="rounded-md bg-elevated px-2.5 py-2 min-w-0">
        <div class="text-muted">Next kick</div>
        <div class="font-medium truncate">
          {{ agent.paused ? 'paused' : `${agent.nextKick} (${agent.interval})` }}
        </div>
      </div>
    </div>

    <p class="text-xs text-muted truncate">
      Last: {{ agent.lastAction }} · {{ agent.lastActionAt }}
    </p>

    <div class="flex items-center gap-2 pt-1">
      <UButton
        :color="agent.paused ? 'error' : 'neutral'"
        :variant="agent.paused ? 'solid' : 'outline'"
        size="md"
        class="flex-1 min-h-11 justify-center"
        data-action="toggleAgent"
        :data-agent="agent.name"
        :data-paused="String(agent.paused)"
        @click="emit('toggle-pause', agent.name)"
      >
        {{ agent.paused ? '▶ Resume' : '⏸ Pause' }}
      </UButton>
    </div>
  </UCard>
</template>
