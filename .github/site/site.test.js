import assert from 'node:assert/strict';
import test from 'node:test';

import { BENCH_STATIONS, LAYERS, PROJECTIONS, STOCK_NAMES, computeLayerPositions, nextStock, progressForStage, projectionSpec, stageForProgress } from './assembly.js';
import { THEMES, projectPoint, themePalette } from './engine3d.js';
import { layout, pageName, pages } from './layout.js';
import { fallbackCopy, selectCommand, toggleSound } from './site.js';

test('fallbackCopy copies the full command passed to it', () => {
  const expected = "./bin/machinist run --command=task-to-pr --repo=/path/to/repo --prompt='Complete issue #123'";
  let input;
  let removed = false;

  const fakeDocument = {
    body: {
      appendChild(element) {
        input = element;
      },
    },
    createElement() {
      return {
        value: '',
        style: {},
        setAttribute() {},
        select() {},
        remove() { removed = true; },
      };
    },
    execCommand(command) {
      assert.equal(command, 'copy');
      assert.equal(input.value, expected);
      return true;
    },
  };

  assert.equal(fallbackCopy(expected, fakeDocument), true);
  assert.equal(removed, true);
});

test('fallbackCopy removes its temporary input when copying throws', () => {
  let removed = false;
  const fakeDocument = {
    body: { appendChild() {} },
    createElement() {
      return { value: '', style: {}, setAttribute() {}, select() {}, remove() { removed = true; } };
    },
    execCommand() { throw new Error('copy unavailable'); },
  };

  assert.throws(() => fallbackCopy('command', fakeDocument), /copy unavailable/);
  assert.equal(removed, true);
});

test('selectCommand exposes and selects the full data-copy value', () => {
  const code = { textContent: 'machinist run ...' };
  const button = { dataset: { copy: 'machinist run --command=task-to-pr --repo=/path/to/repo' }, querySelector: () => code };
  let selectedNode;
  const range = { selectNodeContents(node) { selectedNode = node; } };
  const fakeDocument = { createRange: () => range };
  const ranges = [];
  const selection = { removeAllRanges() { ranges.length = 0; }, addRange(value) { ranges.push(value); } };

  selectCommand(button, fakeDocument, selection);

  assert.equal(code.textContent, button.dataset.copy);
  assert.equal(selectedNode, code);
  assert.deepEqual(ranges, [range]);
});

test('toggleSound unmutes and restarts the explainer, then mutes it again', () => {
  let played = 0;
  const video = { muted: true, currentTime: 12, play() { played += 1; } };
  const attributes = {};
  const button = { textContent: 'Sound on', setAttribute(name, value) { attributes[name] = value; } };

  assert.equal(toggleSound(video, button), true);
  assert.equal(video.muted, false);
  assert.equal(video.currentTime, 0);
  assert.equal(played, 1);
  assert.equal(button.textContent, 'Sound off');
  assert.equal(attributes['aria-pressed'], 'true');

  video.currentTime = 7;
  assert.equal(toggleSound(video, button), false);
  assert.equal(video.muted, true);
  assert.equal(video.currentTime, 7);
  assert.equal(played, 1);
  assert.equal(button.textContent, 'Sound on');
  assert.equal(attributes['aria-pressed'], 'false');
});

const read = (path) => import('node:fs/promises').then(({ readFile }) => readFile(new URL(path, import.meta.url), 'utf8'));
// rendered is a page as it is served: with the shared header and footer.
const rendered = async (file) => layout(await read(`./${file}`), { header: await read('./partials/header.html'), footer: await read('./partials/footer.html') });

test('setup snippets match the quick start in the README', async () => {
  const source = await read('./get-started/index.html');
  const readme = await read('../../README.md');
  const copied = [...source.matchAll(/data-copy="([^"]+)"/g)].map(([, value]) => value.replaceAll('&amp;', '&').replaceAll('&quot;', '"'));
  assert.deepEqual(copied, [
    'curl -fsSL https://machinist.sh/install.sh | sh',
    'machinist init --repo owner/name --handle "$(gh api user --jq .login)" --login',
    'machinist token create "$USER"',
    'GH_TOKEN=$(gh auth token) machinist start',
  ]);
  assert.doesNotMatch(source, /\bGo\b|\bgo build\b/);
  // Each part of each command is in the README's install or quick start section.
  for (const part of copied.flatMap((command) => command.split(' && '))) {
    assert.ok(readme.includes(part), `README has ${part}`);
  }
  // Commands and settings named in the setup prose are the README's too, so a runner set up from the site starts.
  const setup = source.slice(source.indexOf('class="setup-steps"'), source.indexOf('</ol>', source.indexOf('class="setup-steps"')));
  for (const [, inline] of [...setup.matchAll(/<p>[^]*?<\/p>/g)].flatMap(([p]) => [...p.matchAll(/<code>([^<]+)<\/code>/g)])) {
    assert.ok(readme.includes(inline.replace('github.handle', 'handle')), `README has ${inline}`);
  }
});

test('the page says what Machinist is and who it is for, in plain words', async () => {
  const source = await read('./index.html');
  const socialCard = await read('./social-card.svg');
  assert.match(source, /<h1 id="hero-title">A software factory for your coding agents<\/h1>/);
  assert.match(source, /<h2 id="who-title">Teams and solo developers<\/h2>/);
  for (const text of [source, socialCard]) {
    assert.match(text, /software factory/);
    assert.match(text, /solo developers/);
  }
  // Slogans from the old copy that said nothing about the product.
  assert.doesNotMatch(source, /production line|babysitting|bottleneck|Get merged pull requests|—/);
});

test('the site and README show only the harnesses Machinist supports, with their logos', async () => {
  const source = await read('./index.html');
  const readme = await read('../../README.md');
  const { readdir } = await import('node:fs/promises');
  const harnessDir = new URL('../../internal/harness/', import.meta.url);
  const names = [];
  for (const file of await readdir(harnessDir)) {
    if (!file.endsWith('.go') || file.endsWith('_test.go')) continue;
    const match = (await read(`../../internal/harness/${file}`)).match(/Name\(\) string \{ return "(\w+)" \}/);
    if (match) names.push(match[1]);
  }
  const shown = { claude: 'Claude Code', codex: 'Codex', agy: 'Antigravity', opencode: 'OpenCode', pi: 'Pi' };
  assert.deepEqual(names.sort(), Object.keys(shown).sort(), 'every harness in the code has a card, and no card claims a missing one');
  const section = source.slice(source.indexOf('class="harnesses"'), source.indexOf('</section>', source.indexOf('class="harnesses"')));
  assert.deepEqual([...section.matchAll(/<strong>([^<]+)<\/strong>/g)].map(([, name]) => name), Object.values(shown));
  assert.match(section, /Machinist is not made by or tied to these companies/);
  for (const logo of ['claude', 'openai', 'google']) {
    for (const mode of ['dark', 'light']) {
      assert.ok(readme.includes(`.github/assets/harness-${logo}-${mode}.svg`), `README uses the ${mode} ${logo} logo`);
      await read(`../assets/harness-${logo}-${mode}.svg`);
    }
  }
});

test('public identity matches the web app: Inter, Heroku purple and the stacked-runs mark, dark only', async () => {
  const source = await read('./index.html');
  const styles = await read('./styles.css');
  const app = await read('../../internal/controlplane/web/src/styles.css');
  const mark = await read('./favicon.svg');
  const socialCard = await read('./social-card.svg');

  for (const token of ['--background: #131418', '--surface: #181a1f', '--border: #292b33', '--primary: #6e49c9']) {
    assert.ok(app.includes(token), `web app still uses ${token}`);
    assert.ok(styles.includes(token), `site uses ${token}`);
  }
  assert.match(styles, /Inter Variable/);
  assert.match(await rendered('index.html'), /class="brand-mark"/);
  assert.match(source, /<meta name="color-scheme" content="dark">/);
  assert.doesNotMatch(source, /technical-drawings|fonts\.googleapis\.com|machinist-bot/);
  assert.doesNotMatch(styles, /Manrope|Newsreader|#1d6683/);
  assert.match(mark, /#6e49c9/);
  assert.match(socialCard, /width="1200" height="630"/);
  assert.match(socialCard, /#6e49c9/);
});

test('the site, README, web app and social card all use the same stacked-runs mark', async () => {
  const bars = ['x="14" y="16"', 'x="19" y="28"', 'x="24" y="40"'];
  const favicon = await read('./favicon.svg');
  assert.equal(await read('../assets/machinist-mark.svg'), favicon, 'README mark matches the site favicon');
  assert.equal(await read('../../internal/controlplane/web/public/favicon.svg'), favicon, 'web app favicon matches the site favicon');
  for (const [name, text] of [['favicon', favicon], ['site', await rendered('index.html')], ['web app', await read('../../internal/controlplane/web/src/components/ui/brand.jsx')], ['social card', await read('./social-card.svg')]]) {
    for (const bar of bars) assert.ok(text.includes(bar), `${name} draws the bar at ${bar}`);
    assert.doesNotMatch(text, /aria-hidden="true">M</, `${name} no longer uses the letter M`);
  }
});

test('the explainer video and its poster ship with the site', async () => {
  const { access } = await import('node:fs/promises');
  const source = await read('./index.html');
  assert.match(source, /src="\/machinist\.mp4"/);
  assert.match(source, /poster="\/poster\.jpg"/);
  assert.match(source, /<video\b[^>]*\bcontrols\b/);
  assert.doesNotMatch(source, /<video\b[^>]*\bautoplay\b/);
  await access(new URL('./public/machinist.mp4', import.meta.url));
  await access(new URL('./public/poster.jpg', import.meta.url));
});

test('repository quick start links to guides that exist', async () => {
  const { access } = await import('node:fs/promises');
  const source = await read('../../README.md');

  assert.match(source, /curl -fsSL https:\/\/machinist\.sh\/install\.sh \| sh/);
  assert.match(source, /machinist init/);
  assert.match(source, /machinist start/);
  assert.doesNotMatch(source, /go build -o \.\/bin\/machinist/);
  const guides = [...new Set(source.match(/docs\/[\w./-]+\.md/g))];
  assert.ok(guides.includes('docs/README.md'));
  for (const guide of guides) {
    await access(new URL(`../../${guide}`, import.meta.url));
  }
  assert.doesNotMatch(source, /machinist submit|docs\/getting-started|docs\/how-it-works|docs\/control-plane|docs\/secure-self-hosting/);
});

test('every page shares the header and footer, marks itself in the nav and links only to pages that exist', async () => {
  const { access } = await import('node:fs/promises');
  const paths = new Map(Object.values(pages).map((page) => [page.path, page.file]));
  const titles = new Set();
  for (const [name, page] of Object.entries(pages)) {
    const source = await read(`./${page.file}`);
    const html = await rendered(page.file);
    assert.equal(pageName(source), name, `${page.file} names itself ${name}`);
    assert.doesNotMatch(html, /<!-- site-(header|footer) -->/, `${page.file} gets the header and footer`);
    assert.equal((html.match(/<header class="site-header">/g) || []).length, 1);
    assert.equal((html.match(/<footer>/g) || []).length, 1);
    const current = [...html.matchAll(/<a href="([^"]+)" data-nav="(\w+)" aria-current="page">/g)];
    assert.deepEqual(current.map(([, , nav]) => nav), name === 'home' ? [] : [name], `${page.file} marks only its own link`);
    if (current.length) assert.equal(current[0][1], page.path);
    assert.match(html, new RegExp(`<link rel="canonical" href="https://machinist\\.sh${page.path}">`));
    const title = /<title>([^<]+)<\/title>/.exec(html)[1];
    assert.ok(!titles.has(title), `${page.file} has its own title`);
    titles.add(title);
    assert.match(html, /<meta name="description" content="[^"]{40,}">/);
    assert.match(html, /<h1 /, `${page.file} has a heading`);
    // Every link on the site is to a page, an asset that ships, an anchor on the same page or an outside site.
    for (const [, href] of html.matchAll(/(?:href|src|poster)="([^"]+)"/g)) {
      if (/^https?:/.test(href)) continue;
      if (href.startsWith('#')) {
        assert.match(html, new RegExp(`id="${href.slice(1)}"`), `${page.file} has the anchor ${href}`);
        continue;
      }
      assert.ok(href.startsWith('/'), `${page.file} links ${href} from the site root, so it works on every page`);
      const [path, fragment] = href.split('#');
      if (paths.has(path)) {
        if (fragment) {
          const target = await rendered(paths.get(path));
          assert.ok(target.includes(`id="${fragment}"`), `${page.file} links to existing section ${href}`);
        }
        continue;
      }
      const asset = href.slice(1);
      await access(new URL(`./public/${asset}`, import.meta.url)).catch(() => access(new URL(`./${asset}`, import.meta.url)));
    }
    assert.doesNotMatch(html, /—/);
  }
});

test('exploded assembly math maps scroll progress monotonically across all 5 layers and overview', () => {
  assert.equal(LAYERS.length, 6);
  assert.equal(BENCH_STATIONS.length, 5);
  assert.equal(stageForProgress(0), 1);
  assert.equal(stageForProgress(0.31), 2);
  assert.equal(stageForProgress(0.48), 3);
  assert.equal(stageForProgress(0.65), 4);
  assert.equal(stageForProgress(0.81), 5);
  assert.equal(stageForProgress(1), 6);

  for (let stage = 1; stage <= 6; stage += 1) {
    assert.equal(stageForProgress(progressForStage(stage)), stage, `stage ${stage} round-trips cleanly`);
  }

  const locked = computeLayerPositions(0, 1);
  const exploded = computeLayerPositions(1, 6);
  assert.equal(locked.length, 5);
  assert.equal(exploded.length, 5);
  assert.ok(exploded[0].z > locked[0].z, 'top layer lifts on scroll');
  assert.ok(exploded[4].z < locked[4].z, 'bottom layer drops on scroll');
  assert.ok(exploded[0].z > exploded[1].z && exploded[1].z > exploded[2].z && exploded[2].z > exploded[3].z && exploded[3].z > exploded[4].z, 'layers stay strictly ordered in Z');
  assert.deepEqual(Object.keys(PROJECTIONS).sort(), ['axon', 'plan', 'section']);
  assert.equal(projectionSpec('section').rx, 83);
  assert.equal(projectionSpec('unknown').rx, PROJECTIONS.axon.rx);

  const cam = { cx: 300, cy: 250, yaw: -0.66, pitch: 0.56, fov: 900, dist: 760 };
  const top = projectPoint(0, 120, 0, cam);
  const bot = projectPoint(0, -120, 0, cam);
  assert.ok(top.sy < bot.sy, 'higher 3D Y projects above lower 3D Y on screen');

  assert.deepEqual(STOCK_NAMES, ['obsidian', 'vellum', 'cyanotype']);
  assert.equal(nextStock('obsidian'), 'vellum');
  assert.equal(nextStock('vellum'), 'cyanotype');
  assert.equal(nextStock('cyanotype'), 'obsidian');
  for (const stock of STOCK_NAMES) {
    assert.ok(THEMES[stock]?.signal, `${stock} theme defines signal accent`);
    assert.equal(themePalette(stock), THEMES[stock]);
  }
  assert.equal(themePalette('unknown'), THEMES.obsidian);
});

test('the homepage attributes the testimonial only to a Machinist user', async () => {
  const home = await rendered('index.html');
  const quotes = [...home.matchAll(/<figure class="testimonial"[^>]*>([\s\S]*?)<\/figure>/g)];
  assert.equal(quotes.length, 1);
  assert.match(quotes[0][1], /<blockquote>[^<]+<\/blockquote>\s*<figcaption>Machinist user<\/figcaption>/);
});

test('How it works uses the shipped pipeline and runner settings', async () => {
  const html = await rendered('how-it-works/index.html');
  for (const [name, path] of Object.entries({
    verify: 'pipelines/verify-before-publish.yaml',
    review: 'pipelines/cross-model-review.yaml',
    runner: 'runner.yaml',
  })) {
    const source = await read(`../../examples/${path}`);
    const yaml = source.replace(/^#.*\n/gm, '').replace(/\n{2,}/g, '\n').trim();
    const snippet = html.match(new RegExp(`<code data-example="${name}">([^<]+)</code>`));
    assert.ok(snippet, `missing example for ${path}`);
    assert.equal(snippet[1].replace(/\n{2,}/g, '\n'), yaml, `example drifted from ${path}`);
  }
});

test('the home hero communicates supported job intake and repeatable execution without preview-only claims', async () => {
  const source = await read('./index.html');
  const hero = source.slice(source.indexOf('<section class="hero"'), source.indexOf('</section>', source.indexOf('<section class="hero"')));
  assert.match(hero, /open-source infrastructure/);
  for (const stage of ['CLI', 'MCP', 'GitHub', 'Linear', 'Shared job queue', 'Runners', 'Implement', 'Test', 'Review', 'Publish', 'Merge gate', 'Merged on GitHub', 'Waiting or held']) {
    assert.ok(hero.includes(stage), 'hero shows ' + stage);
  }
  assert.match(hero, /role="img" aria-labelledby="system-title system-desc"/);
  assert.match(hero, /class="system-mobile"/);
  assert.doesNotMatch(hero, /Workstreams|autonomous discovery|<canvas/);
  assert.match(hero, /href="\/get-started\/"/);
  assert.match(hero, /href="https:\/\/github\.com\/owainlewis\/machinist"/);
});
