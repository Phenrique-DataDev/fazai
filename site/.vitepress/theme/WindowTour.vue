<script setup lang="ts">
/** The pages of fazai's window: pick one on the left, see its screen capture on the right. */
import { ref } from 'vue'
import Shot from './Shot.vue'

defineProps<{ pages: { name: string; image: string; alt: string; details: string }[] }>()
const active = ref(0)
</script>

<template>
  <div class="fz-tour">
    <ul class="fz-tour-pages">
      <li v-for="(p, i) in pages" :key="p.name">
        <button type="button" :aria-pressed="i === active" @click="active = i"><strong>{{ p.name }}</strong><span>{{ p.details }}</span></button>
      </li>
    </ul>
    <div class="fz-tour-shot">
      <div v-for="(p, i) in pages" v-show="i === active" :key="p.name"><Shot :name="p.image" :alt="p.alt" :width="1000" :height="690" themed /></div>
    </div>
  </div>
</template>
