<template>
  <div
    class="glass-seg"
    :class="[`glass-seg--${size}`, { 'glass-seg--block': block, 'glass-seg--disabled': disabled }]"
    :style="{ '--seg-count': options.length, '--seg-index': activeIndex }"
    role="radiogroup"
    :aria-label="ariaLabel"
  >
    <div v-if="activeIndex >= 0" class="glass-seg-pill" aria-hidden="true"></div>
    <button
      v-for="opt in options"
      :key="String(opt.value)"
      type="button"
      role="radio"
      class="glass-seg-btn"
      :class="{ active: modelValue === opt.value }"
      :aria-checked="modelValue === opt.value"
      :disabled="disabled"
      @click="select(opt.value)"
    >
      <span v-if="opt.icon" class="glass-seg-icon" aria-hidden="true">
        <svg v-if="opt.icon === 'auto'" viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <rect x="3" y="4" width="18" height="12" rx="2" />
          <path d="M8 20h8" />
          <path d="M12 16v4" />
        </svg>
        <svg v-else-if="opt.icon === 'light'" viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <circle cx="12" cy="12" r="4" />
          <path d="M12 2v2m0 16v2M4.93 4.93l1.41 1.41m11.32 11.32 1.41 1.41M2 12h2m16 0h2M4.93 19.07l1.41-1.41m11.32-11.32 1.41-1.41" />
        </svg>
        <svg v-else-if="opt.icon === 'dark'" viewBox="0 0 24 24" width="15" height="15" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">
          <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79Z" />
        </svg>
      </span>
      <span class="glass-seg-label">{{ opt.label }}</span>
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'

export interface SegmentedOption<T extends string | number = string | number> {
  label: string
  value: T
  icon?: 'auto' | 'light' | 'dark'
}

const props = withDefaults(
  defineProps<{
    modelValue: string | number
    options: SegmentedOption[]
    size?: 'sm' | 'md'
    block?: boolean
    disabled?: boolean
    ariaLabel?: string
  }>(),
  {
    size: 'md',
    block: false,
    disabled: false,
    ariaLabel: '',
  },
)

const emit = defineEmits<{
  'update:modelValue': [value: any]
}>()

const activeIndex = computed(() => props.options.findIndex((o) => o.value === props.modelValue))

function select(val: string | number) {
  if (props.disabled || val === props.modelValue) return
  emit('update:modelValue', val)
}
</script>
