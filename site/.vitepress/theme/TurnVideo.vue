<script setup lang="ts">
/**
 * The hero's recording of one turn, with its steps below. The steps follow the video and a click
 * jumps to one. With reduced motion it waits for the reader to press play.
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import video from '../../../docs/images/demo.mp4'
import poster from '../../../docs/images/demo-poster.webp'

interface Step { title: string; state: string; at: number; details: string }
const props = defineProps<{ steps: Step[]; note: string }>()

const el = ref<HTMLVideoElement>()
const time = ref(0)
const length = ref(15)
const playing = ref(false)
/** Paused by the reader, so scrolling back must not start it again. */
let held = false
let observer: IntersectionObserver | undefined

const current = computed(() => props.steps.findLastIndex((s) => time.value >= s.at))
const filled = (i: number) => {
  const from = props.steps[i].at
  const to = props.steps[i + 1]?.at ?? length.value
  return Math.min(1, Math.max(0, (time.value - from) / (to - from)))
}

const play = () => el.value?.play().catch(() => {}) // a browser may refuse to autoplay
function toggle() {
  held = playing.value
  if (held) el.value?.pause()
  else play()
}
function jump(at: number) {
  if (!el.value) return
  el.value.currentTime = at + 0.05
  time.value = at + 0.05
  held = false
  play()
}

onMounted(() => {
  held = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  observer = new IntersectionObserver(([e]) => {
    if (!e.isIntersecting) el.value?.pause()
    else if (!held) play()
  }, { threshold: 0.25 })
  if (el.value) observer.observe(el.value)
})
onBeforeUnmount(() => observer?.disconnect())
</script>

<template>
  <div class="fz-turn">
    <div class="fz-turn-frame">
      <video
        ref="el" :src="video" :poster="poster" width="1920" height="1200" muted loop playsinline preload="metadata"
        aria-label="Recording of a fazai turn. The capsule at the top of the screen hears “open the fazai repo on GitHub and star it”, looks at the screen, opens the browser and the page, asks before starring, and after a No answers “Okay, I didn't star it.”"
        @timeupdate="time = el?.currentTime ?? 0" @loadedmetadata="length = el?.duration || 15"
        @play="playing = true" @pause="playing = false"
      />
      <button type="button" class="fz-turn-toggle" @click="toggle">{{ playing ? 'Pause' : 'Play' }}</button>
    </div>
    <ol class="fz-turn-steps">
      <li v-for="(s, i) in steps" :key="s.title">
        <button type="button" :aria-current="i === current ? 'step' : undefined" @click="jump(s.at)">
          <span class="fz-turn-bar"><i :class="`fz-state-${s.state}`" :style="{ transform: `scaleX(${filled(i)})` }" /></span>
          <strong>{{ s.title }}</strong>
          <span>{{ s.details }}</span>
        </button>
      </li>
    </ol>
    <p class="fz-turn-note">{{ note }}</p>
  </div>
</template>
