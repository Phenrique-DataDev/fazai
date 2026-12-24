<script setup lang="ts">
/**
 * Replaces VitePress's VPHomeHero (aliased in config.mts): the headline beside the install tabs,
 * then the recording on fazai's blue. Copy lives in docs/index.md.
 */
import { useData } from 'vitepress'
import InstallBox from './InstallBox.vue'
import TurnVideo from './TurnVideo.vue'

const { frontmatter: fm } = useData()
</script>

<template>
  <section v-if="fm.hero" class="fz-hero">
    <div class="fz-wrap fz-hero-top">
      <div>
        <p class="fz-hero-name">{{ fm.hero.name }}<span class="fz-hero-gloss">{{ fm.hero.gloss }}</span></p>
        <h1 class="fz-hero-title">{{ fm.hero.text }}</h1>
      </div>
      <div class="fz-hero-side">
        <p class="fz-hero-tagline">{{ fm.hero.tagline }}</p>
        <InstallBox />
      </div>
    </div>
    <div class="fz-stage">
      <TurnVideo class="fz-wrap" :steps="fm.steps" :note="fm.recording" />
    </div>
  </section>
</template>
