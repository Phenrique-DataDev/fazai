<script setup lang="ts">
/** A screen capture from docs/images. A themed one has a -dark and a -light file; CSS shows the one that fits. */
defineProps<{ name: string; alt: string; width: number; height: number; themed?: boolean }>()
const files = import.meta.glob<string>('../../../docs/images/*.webp', { eager: true, query: '?url', import: 'default' })
const url = (file: string) => files[`../../../docs/images/${file}.webp`]
</script>

<template>
  <template v-if="themed">
    <img class="fz-on-dark" :src="url(`${name}-dark`)" :alt="alt" :width="width" :height="height" loading="lazy" decoding="async">
    <img class="fz-on-light" :src="url(`${name}-light`)" :alt="alt" :width="width" :height="height" loading="lazy" decoding="async">
  </template>
  <img v-else :src="url(name)" :alt="alt" :width="width" :height="height" loading="lazy" decoding="async">
</template>
