import { ArchitecturalMachineRenderer } from './engine3d.js';

export const STOCK_NAMES = ['obsidian', 'vellum', 'cyanotype'];
const STOCK_LABELS = {
  obsidian: 'STOCK: OBSIDIAN FILM',
  vellum: 'STOCK: COTTON VELLUM',
  cyanotype: 'STOCK: PRUSSIAN CYANOTYPE',
};

export function nextStock(current) {
  const idx = STOCK_NAMES.indexOf(current);
  return STOCK_NAMES[(idx + 1) % STOCK_NAMES.length];
}

export const PROJECTIONS = {
  axon: { rx: 62, rz: -38, yaw: -0.66, pitch: 0.56, label: 'AXON 62° / -38°' },
  section: { rx: 83, rz: 0, yaw: 0.0, pitch: 0.12, label: 'SECT 83° / 00°' },
  plan: { rx: 14, rz: -6, yaw: -0.1, pitch: 1.34, label: 'PLAN 14° / -06°' },
};

export const LAYERS = [
  { id: 1, code: 'ASSY-01 // INTAKE MANIFOLD', elev: 'Z +160.0 mm' },
  { id: 2, code: 'ASSY-02 // CONTROL PLANE', elev: 'Z +80.0 mm' },
  { id: 3, code: 'ASSY-03 // BLUEPRINT DECK', elev: 'Z 000.0 mm' },
  { id: 4, code: 'ASSY-04 // RUNNER BAY', elev: 'Z -80.0 mm' },
  { id: 5, code: 'ASSY-05 // SHIPPING GATE', elev: 'Z -160.0 mm' },
  { id: 6, code: 'ASSY-ALL // FULL EXPLODED SECTION', elev: 'ΔZ 240.0 mm' },
];

export const BENCH_STATIONS = [
  {
    station: '01 / Intake',
    trigger: 'Linear assignment',
    pipeline: 'default.yaml',
    status: 'QUEUED · MATCHING RUNNER',
    statusClass: 'c-signal',
    x: 0,
    log: [
      '<span class="c-dim">[09:14:02]</span> intake.linear   issue=ENG-348 repo=owainlewis/machinist',
      '<span class="c-dim">[09:14:02]</span> ledger.enqueue  job=t_8f4c19a2 pipeline=default key=linear:ENG-348',
      '<span class="c-dim">[09:14:03]</span> matcher.select  requires=[harness:claude, label:linux-vm]',
      '<span class="c-ok">[09:14:03]</span> lease.granted   runner=vm-eu-west-02 (outbound poll)',
    ].join('\n'),
  },
  {
    station: '02 / Checkout',
    trigger: 'checkout.sh',
    pipeline: 'sandbox: runsc',
    status: 'WORKSPACE READY · 1H TOKEN',
    statusClass: 'c-key',
    x: 205,
    log: [
      '<span class="c-dim">[09:14:04]</span> token.mint      scope=owainlewis/machinist ttl=3600s',
      '<span class="c-dim">[09:14:05]</span> sandbox.boot    runtime=gvisor-runsc egress=proxy-filtered',
      '<span class="c-dim">[09:14:07]</span> git.checkout    branch=machinist/t_8f4c19a2 base=main@4f68e0c',
      '<span class="c-ok">[09:14:07]</span> checkpoint.save step=checkout digest=sha256:7a31d9',
    ].join('\n'),
  },
  {
    station: '03 / Implement',
    trigger: 'agent: implement',
    pipeline: 'harness: claude',
    status: 'TESTS PASS · 3 FILES CHANGED',
    statusClass: 'c-key',
    x: 410,
    log: [
      '<span class="c-dim">[09:14:10]</span> agent.exec      harness=claude headless=true idle_timeout=10m',
      '<span class="c-dim">[09:15:42]</span> diff.stat       internal/engine/retry.go (+84 -12), retry_test.go (+116)',
      '<span class="c-dim">[09:16:08]</span> verify.run      go test -race ./internal/engine/...',
      '<span class="c-ok">[09:16:14]</span> step.passed     duration=2m04s cost=$0.31 tokens=48.2k',
    ].join('\n'),
  },
  {
    station: '04 / Merge Gate',
    trigger: 'merge-gate.sh',
    pipeline: 'read-only audit',
    status: 'VERDICT: LOW RISK',
    statusClass: 'c-brass',
    x: 615,
    log: [
      '<span class="c-dim">[09:16:16]</span> pr.opened       #842 "Retry failed runs with exponential backoff"',
      '<span class="c-dim">[09:16:18]</span> gate.policy     loaded factory/prompts/merge-policy.md',
      '<span class="c-dim">[09:16:29]</span> gate.inspect    blast_radius=contained migrations=0 secrets=0',
      '<span class="c-ok">[09:16:31]</span> gate.verdict    risk=low eligible_for_auto_merge=true',
    ].join('\n'),
  },
  {
    station: '05 / Ship',
    trigger: 'machinist merge',
    pipeline: 'PR Steward armed',
    status: 'MERGED INTO MAIN',
    statusClass: 'c-ok',
    x: 820,
    log: [
      '<span class="c-dim">[09:18:40]</span> ci.watch        linux=pass macos=pass postgres=pass (3/3)',
      '<span class="c-dim">[09:18:41]</span> merge.execute   squash PR #842 --require-gate',
      '<span class="c-dim">[09:18:42]</span> linear.sync     ENG-348 moved In Progress -> Done',
      '<span class="c-ok">[09:18:42]</span> run.completed   total=4m40s pr=#842 merged=9c4e1b2',
    ].join('\n'),
  },
];

export function clamp(value, min, max) {
  return Math.min(max, Math.max(min, value));
}

export function easeOutCubic(t) {
  const x = clamp(t, 0, 1);
  return 1 - (1 - x) ** 3;
}

export function stageForProgress(progress) {
  const p = clamp(progress, 0, 1);
  if (p < 0.22) return 1;
  if (p < 0.39) return 2;
  if (p < 0.56) return 3;
  if (p < 0.73) return 4;
  if (p < 0.89) return 5;
  return 6;
}

export function progressForStage(stage) {
  const stops = { 1: 0.14, 2: 0.31, 3: 0.48, 4: 0.65, 5: 0.81, 6: 0.97 };
  return stops[stage] ?? 0;
}

export function projectionSpec(mode) {
  return PROJECTIONS[mode] || PROJECTIONS.axon;
}

export function computeLayerPositions(progress, activeStage) {
  const p = clamp(progress, 0, 1);
  const baseLocked = [34, 17, 0, -17, -34];
  const baseExploded = [160, 80, 0, -80, -160];
  const delays = [0.0, 0.05, 0.1, 0.15, 0.2];

  return baseLocked.map((lockedZ, idx) => {
    const layerNum = idx + 1;
    const localP = easeOutCubic(clamp((p - delays[idx]) / (0.82 - delays[idx] * 0.4), 0, 1));
    let z = lockedZ + (baseExploded[idx] - lockedZ) * localP;
    const isFocused = p > 0.06 && activeStage >= 1 && activeStage <= 5 && activeStage === layerNum;
    const shift = isFocused ? -12 : 0;
    if (isFocused) z += 8;
    return { layerNum, z, shift, isFocused };
  });
}

export function initWorkshop() {
  const canvas = document.querySelector('.machine');
  if (canvas) initMachine(canvas);
  initHowItWorksSteps();
  initReveal(window.matchMedia('(prefers-reduced-motion: reduce)').matches);
}

function initMachine(canvas) {
  const renderer = new ArchitecturalMachineRenderer(canvas, { compact: true });
  const motion = window.matchMedia('(prefers-reduced-motion: reduce)');
  const duration = 4200;
  let progress = motion.matches ? 1 : 0;
  let offset = 0;
  let frame;
  let lastTime;
  let visible = false;
  let manual = false;
  const draw = () => renderer.render({
    yaw: -1.42 + 0.76 * easeOutCubic(progress) + offset,
    pitch: 0.49, progress: 0.08 + 0.16 * easeOutCubic(progress),
    zoom: 1.48, centerY: 0.46,
  });
  // Make one short turn, then leave the model still until dragged.
  function turn(now) {
    progress = Math.min(1, progress + (now - (lastTime ?? now)) / duration);
    lastTime = now;
    draw();
    if (progress < 1) frame = requestAnimationFrame(turn);
  }
  function syncMotion() {
    cancelAnimationFrame(frame);
    lastTime = undefined;
    if (manual || progress >= 1) return;
    if (motion.matches) {
      progress = 1;
      draw();
    } else if (visible && !document.hidden) {
      frame = requestAnimationFrame(turn);
    }
  }
  new IntersectionObserver(([entry]) => {
    visible = entry.isIntersecting;
    syncMotion();
  }).observe(canvas);
  document.addEventListener('visibilitychange', syncMotion);
  motion.addEventListener('change', syncMotion);
  new ResizeObserver(() => {
    renderer.resize();
    draw();
  }).observe(canvas);

  let lastX;
  canvas.addEventListener('pointerdown', (event) => {
    if (!event.isPrimary) return;
    manual = true;
    syncMotion();
    canvas.setPointerCapture(event.pointerId);
    lastX = event.clientX;
  });
  canvas.addEventListener('pointermove', (event) => {
    if (!event.isPrimary || !canvas.hasPointerCapture(event.pointerId)) return;
    offset += (event.clientX - lastX) * 0.01;
    lastX = event.clientX;
    draw();
  });
}

function initHowItWorksSteps() {
  const stepItems = [...document.querySelectorAll('[data-pipeline-step]')];
  const codeLines = [...document.querySelectorAll('[data-step-line]')];
  if (!stepItems.length || !codeLines.length) return;

  const highlight = (stepName) => {
    stepItems.forEach((el) => el.classList.toggle('is-highlighted', el.dataset.pipelineStep === stepName));
    codeLines.forEach((line) => line.classList.toggle('is-active', line.dataset.stepLine === stepName));
  };

  for (const el of stepItems) {
    const name = el.dataset.pipelineStep;
    el.addEventListener('mouseenter', () => highlight(name));
    el.addEventListener('click', () => highlight(name));
  }
}

function initReveal(reducedMotion) {
  const nodes = [...document.querySelectorAll('[data-reveal]')];
  if (!nodes.length) return;
  if (reducedMotion || typeof IntersectionObserver === 'undefined') {
    for (const node of nodes) node.classList.add('is-visible');
    return;
  }

  document.documentElement.classList.add('js-reveal');
  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) {
          entry.target.classList.add('is-visible');
          observer.unobserve(entry.target);
        }
      }
    },
    { rootMargin: '0px 0px -8% 0px', threshold: 0.05 },
  );

  for (const node of nodes) observer.observe(node);
}
