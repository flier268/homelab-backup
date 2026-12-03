<script setup lang="ts">
// The shell of a settings card: the title with a status tag, one short
// line of description, optional content (a list), and the actions.
defineProps<{
  title: string
  tag?: string
  tagType?: 'primary' | 'success' | 'info' | 'warning' | 'danger'
}>()
</script>

<template>
  <section class="panel settings-card">
    <div class="settings-card__head">
      <h3>{{ title }}</h3>
      <el-tag v-if="tag" :type="tagType ?? 'info'">{{ tag }}</el-tag>
    </div>
    <p class="muted small settings-card__desc"><slot name="description" /></p>
    <slot />
    <div v-if="$slots.actions" class="button-row settings-card__actions"><slot name="actions" /></div>
  </section>
</template>
