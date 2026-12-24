import { copyFileSync, existsSync, mkdirSync, readdirSync, readFileSync } from 'node:fs'
import { dirname, join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vitepress'
import { collectPages, pageURL, repositoryUrl, resolveRepoLink, siteOnlyPages } from '../../scripts/doc-links.mjs'

// The repository's Markdown is the single source of the site: VitePress reads docs/*.md in place
// (srcDir is the repository root) and the rewrites give each file a clean URL. See
// scripts/doc-links.mjs for which files are pages.
const root = fileURLToPath(new URL('../..', import.meta.url))
const { pages, excluded } = collectPages(root)
const rewrites = Object.fromEntries([...pages].filter(([src, page]) => src !== page))
const toPosix = (p: string) => p.split('\\').join('/')
const base = '/fazai/'

// Copy the pages into the output as .md files at their URLs, so llms.txt (and agents following
// the install prompt) can read plain Markdown.
function copyMarkdown(outDir: string) {
  for (const [src, page] of pages) {
    if (siteOnlyPages.has(src)) continue
    const url = pageURL(page)
    const out = join(outDir, url.endsWith('/') ? `${url}index.md` : `${url}.md`)
    mkdirSync(dirname(out), { recursive: true })
    copyFileSync(join(root, src), out)
  }
  // The pictures those files point to, at the same relative address.
  const images = join(root, 'docs', 'images')
  mkdirSync(join(outDir, 'images'), { recursive: true })
  for (const f of readdirSync(images)) if (f.endsWith('.webp')) copyFileSync(join(images, f), join(outDir, 'images', f))
}

/** The size of a lossy WebP, which is what docs/images holds. */
function webpSize(file: string) {
  const b = readFileSync(file)
  if (b.toString('latin1', 12, 16) !== 'VP8 ') throw new Error(`${file}: not a lossy WebP`)
  return { width: b.readUInt16LE(26) & 0x3fff, height: b.readUInt16LE(28) & 0x3fff }
}

export default defineConfig({
  title: 'fazai',
  description: 'Say what you want; fazai does it on your Linux desktop. Voice computer use for Wayland, on your Claude Code subscription.',
  srcDir: '..',
  srcExclude: excluded,
  rewrites,
  base,
  cleanUrls: true,
  lastUpdated: true,
  // The capsule is always dark, and so is the site by default; the switch still offers light.
  appearance: 'dark',
  head: [
    ['link', { rel: 'icon', type: 'image/svg+xml', href: `${base}favicon.svg` }],
    ['meta', { name: 'theme-color', content: '#080808' }],
    ['meta', { property: 'og:title', content: 'fazai' }],
    ['meta', { property: 'og:description', content: 'Say what you want; fazai does it on your Linux desktop.' }],
    ['meta', { property: 'og:image', content: 'https://nathabonfim59.github.io/fazai/og.jpg' }],
    ['meta', { name: 'twitter:card', content: 'summary_large_image' }],
  ],
  buildEnd: ({ outDir }) => copyMarkdown(outDir),
  vite: {
    publicDir: join(root, 'docs', 'public'),
    // The brand replaces two default-theme components; the theme's slots and data stay the same.
    resolve: {
      alias: [
        { find: /^.*\/VPHomeHero\.vue$/, replacement: fileURLToPath(new URL('./theme/HomeHero.vue', import.meta.url)) },
        { find: /^.*\/VPHomeFeatures\.vue$/, replacement: fileURLToPath(new URL('./theme/HomeSections.vue', import.meta.url)) },
      ],
    },
  },
  markdown: {
    theme: { light: 'github-light', dark: 'github-dark-dimmed' },
    // Links are written for GitHub, relative to the file. Resolve each one from the file's real
    // location: to the page's URL when the target is a page, otherwise to the file on GitHub.
    config(md) {
      // Screen captures are taken at 2x. One named -dark shows its -light twin on the light theme;
      // GitHub shows the dark one. A title becomes the caption.
      const image = md.renderer.rules.image!
      md.renderer.rules.image = (tokens, i, options, env, self) => {
        const src = tokens[i].attrGet('src') ?? ''
        const file = join(dirname((env.realPath ?? env.path) as string), src)
        if (!src.startsWith('./images/') || !existsSync(file)) return image(tokens, i, options, env, self)
        const esc = md.utils.escapeHtml
        const { width, height } = webpSize(file)
        const alt = esc(self.renderInlineAsText(tokens[i].children ?? [], options, env))
        const img = (url: string, cls: string) =>
          `<img class="${cls}" src="${esc(url)}" alt="${alt}" width="${width / 2}" height="${height / 2}" loading="lazy" decoding="async">`
        const themed = src.includes('-dark.')
        const title = tokens[i].attrGet('title')
        return `<span class="fz-shot">${themed ? img(src, 'fz-on-dark') + img(src.replace('-dark.', '-light.'), 'fz-on-light') : img(src, 'fz-capture')}${
          title ? `<span class="fz-caption">${esc(title)}</span>` : ''}</span>`
      }
      md.core.ruler.push('fazai-repo-links', (state) => {
        const file = (state.env?.realPath ?? state.env?.path) as string | undefined
        if (!file) return
        const source = toPosix(relative(root, file))
        for (const block of state.tokens) {
          for (const token of block.children ?? []) {
            if (token.type !== 'link_open') continue
            const href = token.attrGet('href')
            const resolved = href && resolveRepoLink(root, pages, source, href)
            if (resolved) token.attrSet('href', resolved)
          }
        }
      })
    },
  },
  themeConfig: {
    logo: { src: '/mark.svg', alt: '' },
    nav: [
      { text: 'Docs', link: '/get-started', activeMatch: '^/(?!$)' },
      { text: 'Releases', link: `${repositoryUrl}/releases` },
    ],
    sidebar: [
      {
        text: 'Start',
        items: [
          { text: 'Get started', link: '/get-started' },
          { text: 'Install with an agent', link: '/agent-install' },
          { text: 'fazai on Windows', link: '/windows' },
          { text: 'fazai on macOS', link: '/macos' },
        ],
      },
      {
        text: 'Use it',
        items: [
          { text: 'Using fazai', link: '/using' },
          { text: 'Settings', link: '/settings' },
          { text: 'Command line', link: '/cli' },
          { text: 'Browser extension', link: '/browser' },
        ],
      },
      {
        text: 'Reference',
        items: [
          { text: 'What Claude can do', link: '/tools' },
          { text: 'Safety and privacy', link: '/safety' },
          { text: 'Troubleshooting', link: '/troubleshooting' },
        ],
      },
      {
        text: 'Develop',
        items: [
          { text: 'Building and testing', link: '/development' },
          { text: 'Design system', link: '/design' },
        ],
      },
    ],
    socialLinks: [{ icon: 'github', link: repositoryUrl }],
    editLink: {
      // Runs in the browser, so it cannot use the constants above.
      pattern: ({ filePath }) => `https://github.com/nathabonfim59/fazai/edit/main/${filePath}`,
      text: 'Edit this page on GitHub',
    },
    search: { provider: 'local' },
    outline: { label: 'On this page', level: [2, 3] },
    footer: { message: 'Released under the MIT License.' },
  },
})
