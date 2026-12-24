<script setup lang="ts">
/** Replaces VitePress's VPHomeFeatures (aliased in config.mts): everything under the hero. */
import { useData } from 'vitepress'
import CopyButton from './CopyButton.vue'
import HomeLink from './HomeLink.vue'
import Shot from './Shot.vue'
import WindowTour from './WindowTour.vue'

const { frontmatter: fm } = useData()
</script>

<template>
  <div v-if="fm.control" class="fz-sections">
    <section class="fz-wrap fz-asks">
      <div class="fz-asks-shot"><Shot name="approval" :alt="fm.asks.alt" :width="500" :height="230" /></div>
      <div>
        <h2>{{ fm.asks.title }}</h2>
        <p>{{ fm.asks.text }}</p>
        <dl>
          <div v-for="c in fm.asks.choices" :key="c.name"><dt>{{ c.name }}</dt><dd>{{ c.details }}</dd></div>
        </dl>
        <HomeLink :to="fm.asks.link" />
      </div>
    </section>

    <section class="fz-control">
      <div class="fz-wrap">
        <div class="fz-control-lead">
          <h2>{{ fm.control.title }}</h2>
          <div>
            <p>{{ fm.control.text }}</p>
            <HomeLink :to="fm.control.link" />
          </div>
        </div>
        <ul class="fz-facts">
          <li v-for="f in fm.control.facts" :key="f.title"><h3>{{ f.title }}</h3><p>{{ f.details }}</p></li>
        </ul>
      </div>
    </section>

    <section class="fz-wrap fz-window">
      <h2>{{ fm.window.title }}</h2>
      <WindowTour :pages="fm.window.pages" />
    </section>

    <section class="fz-wrap fz-examples">
      <div>
        <h2>{{ fm.examples.title }}</h2>
        <HomeLink :to="fm.examples.link" />
      </div>
      <ul>
        <li v-for="e in fm.examples.items" :key="e">“{{ e }}”</li>
      </ul>
    </section>

    <section class="fz-wrap fz-start">
      <div>
        <h2>{{ fm.start.title }}</h2>
        <p class="fz-start-text">{{ fm.start.text }} <HomeLink :to="fm.start.link" /></p>
        <dl>
          <div v-for="n in fm.start.needs" :key="n.title"><dt>{{ n.title }}</dt><dd>{{ n.details }}</dd></div>
        </dl>
      </div>
      <div>
        <ol>
          <li v-for="s in fm.start.steps" :key="s.command">
            <h3>{{ s.title }}</h3>
            <div class="fz-command"><code tabindex="0">{{ s.command }}</code><CopyButton :text="s.command" :label="`Copy ${s.command}`" /></div>
          </li>
        </ol>
      </div>
    </section>
  </div>
</template>
