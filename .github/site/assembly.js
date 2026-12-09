// Continuous background 3D parallax choreography (zero scroll trapping), 3-stock physical
// drafting theme engine, interactive conveyor bench, keyboard shortcuts, and acoustic detent.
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

// Opt-in synthesized mechanical caliper detent click (muted by default).
let detentEnabled = false;
let audioCtx = null;
let currentTheme = 'obsidian';

function playDetentTick(pitch = 1650) {
  if (!detentEnabled || typeof window === 'undefined') return;
  const Ctor = window.AudioContext || window.webkitAudioContext;
  if (!Ctor) return;
  try {
    if (!audioCtx) audioCtx = new Ctor();
    if (audioCtx.state === 'suspended') audioCtx.resume();
    const now = audioCtx.currentTime;
    const osc = audioCtx.createOscillator();
    const gain = audioCtx.createGain();
    osc.type = 'triangle';
    osc.frequency.setValueAtTime(pitch, now);
    osc.frequency.exponentialRampToValueAtTime(420, now + 0.016);
    gain.gain.setValueAtTime(0.045, now);
    gain.gain.exponentialRampToValueAtTime(0.0001, now + 0.018);
    osc.connect(gain);
    gain.connect(audioCtx.destination);
    osc.start(now);
    osc.stop(now + 0.02);
  } catch {
    // Ignore audio context errors.
  }
}

export function initWorkshop() {
  if (typeof document === 'undefined') return;
  const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;

  const setTheme = initThemeSwitcher();
  initScrollProgress();
  initSmoothAnchors(reducedMotion);
  initParallax(reducedMotion);
  initBackground3DScene(reducedMotion, setTheme);
  initAssemblyBench();
  initHowItWorksSteps();
  initDepthRail();
  initReveal(reducedMotion);
}

function initThemeSwitcher() {
  const buttons = [...document.querySelectorAll('[data-theme-set]')];
  const folioStock = document.querySelector('[data-folio-stock]');

  const applyTheme = (name, save = true, chime = false) => {
    const valid = STOCK_NAMES.includes(name) ? name : 'obsidian';
    currentTheme = valid;
    if (valid === 'obsidian') {
      document.documentElement.removeAttribute('data-theme');
    } else {
      document.documentElement.dataset.theme = valid;
    }
    for (const btn of buttons) {
      const active = btn.dataset.themeSet === valid;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-pressed', String(active));
    }
    if (folioStock) folioStock.textContent = STOCK_LABELS[valid] || STOCK_LABELS.obsidian;
    if (save) {
      try {
        window.localStorage.setItem('machinist-drafting-stock', valid);
      } catch {
        // Ignore storage errors in private mode.
      }
    }
    if (chime) playDetentTick(1980);
  };

  let initial = 'obsidian';
  try {
    const saved = window.localStorage.getItem('machinist-drafting-stock');
    if (saved && STOCK_NAMES.includes(saved)) initial = saved;
  } catch {
    // Default to obsidian.
  }
  applyTheme(initial, false, false);

  for (const btn of buttons) {
    btn.addEventListener('click', () => applyTheme(btn.dataset.themeSet, true, true));
  }

  return applyTheme;
}

function initScrollProgress() {
  const bar = document.querySelector('[data-scroll-progress]');
  if (!bar) return;
  let queued = false;
  const update = () => {
    queued = false;
    const maxScroll = Math.max(1, document.documentElement.scrollHeight - window.innerHeight);
    const ratio = clamp(window.scrollY / maxScroll, 0, 1);
    bar.style.transform = `scaleX(${ratio.toFixed(4)})`;
  };
  window.addEventListener('scroll', () => {
    if (!queued) {
      queued = true;
      window.requestAnimationFrame(update);
    }
  }, { passive: true });
  update();
}

function initSmoothAnchors(reducedMotion) {
  for (const link of document.querySelectorAll('a[href^="#"]')) {
    link.addEventListener('click', (event) => {
      const id = link.getAttribute('href')?.slice(1);
      const target = id ? document.getElementById(id) : null;
      if (!target) return;
      event.preventDefault();
      target.scrollIntoView({ behavior: reducedMotion ? 'auto' : 'smooth', block: 'start' });
    });
  }
}

function initParallax(reducedMotion) {
  if (reducedMotion) return;
  const nodes = [...document.querySelectorAll('[data-parallax]')].map((el) => ({
    el,
    speed: Number(el.dataset.parallax) || 0,
  }));
  if (!nodes.length) return;

  let queued = false;
  const update = () => {
    queued = false;
    if (window.innerWidth <= 680) return;
    const scrollY = window.scrollY;
    for (const item of nodes) {
      const offset = Math.round(scrollY * item.speed * 10) / 10;
      item.el.style.transform = `translate3d(0, ${offset}px, 0)`;
    }
  };

  window.addEventListener('scroll', () => {
    if (!queued) {
      queued = true;
      window.requestAnimationFrame(update);
    }
  }, { passive: true });
  update();
}

function initBackground3DScene(reducedMotion, setTheme) {
  const bgCanvas = document.getElementById('bg-3d-canvas');
  const mobileCanvas = document.getElementById('mobile-3d-canvas');
  if (!bgCanvas && !mobileCanvas) return;

  const bgRenderer = bgCanvas ? new ArchitecturalMachineRenderer(bgCanvas, { compact: false, showLeaders: true }) : null;
  const mobileRenderer = mobileCanvas ? new ArchitecturalMachineRenderer(mobileCanvas, { compact: false, showLeaders: false }) : null;

  const storySection = document.querySelector('[data-story-section]');
  const chapters = [...document.querySelectorAll('[data-chapter]')];
  const orbitZones = [...document.querySelectorAll('[data-orbit-zone]')];
  const heroScrubber = document.querySelector('[data-hero-scrubber]');
  const heroMm = document.querySelector('[data-hero-mm]');
  const portalAngles = document.querySelector('[data-portal-angles]');
  const resetOrbitBtn = document.querySelector('[data-reset-orbit]');
  const mobileScrubber = document.querySelector('[data-mobile-scrubber]');
  const mobileMm = document.querySelector('[data-mobile-mm]');
  const floatingHud = document.querySelector('[data-floating-hud]');
  const caliperEl = document.querySelector('[data-caliper-mm]');
  const projectionBtns = [...document.querySelectorAll('[data-projection]')];
  const detentBtn = document.querySelector('[data-detent-toggle]');
  const jumpLinks = [...document.querySelectorAll('[data-jump-chapter]')];

  let heroSplit = heroScrubber ? Number(heroScrubber.value) / 100 : 0.16;
  let mobileSplit = mobileScrubber ? Number(mobileScrubber.value) / 100 : 0.88;
  let projectionMode = 'axon';
  let userYawOffset = 0;
  let userPitchOffset = 0;
  let activeChapter = 1;
  let manualChapter = null;
  let hoveredLayer = 0;

  let curProgress = heroSplit;
  let curCenterX = 0.71;
  let curCenterY = 0.455;
  let curZoom = 0.80;
  let curOpacity = 1;
  let curYaw = PROJECTIONS.axon.yaw;
  let curPitch = PROJECTIONS.axon.pitch;
  let renderedMm = '';
  let renderedAngles = '';
  let crosshair = null;
  let hudVisible = false;
  let mobileVisible = true;
  let lastMobileKey = '';
  let lastDesktopKey = '';

  if (mobileCanvas && typeof IntersectionObserver !== 'undefined') {
    const mobObs = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          mobileVisible = entry.isIntersecting;
          if (mobileVisible) lastMobileKey = '';
        }
      },
      { rootMargin: '120px 0px' },
    );
    mobObs.observe(mobileCanvas);
  }

  const setProjection = (mode, chime = true) => {
    projectionMode = PROJECTIONS[mode] ? mode : 'axon';
    userYawOffset = 0;
    userPitchOffset = 0;
    for (const b of projectionBtns) {
      const active = b.dataset.projection === projectionMode;
      b.classList.toggle('is-active', active);
      b.setAttribute('aria-pressed', String(active));
    }
    if (chime) playDetentTick(1900);
  };

  for (const btn of projectionBtns) {
    btn.addEventListener('click', () => setProjection(btn.dataset.projection || 'axon', true));
  }

  if (resetOrbitBtn) {
    resetOrbitBtn.addEventListener('click', () => {
      setProjection('axon', true);
      if (heroScrubber) {
        heroScrubber.value = '16';
        heroSplit = 0.16;
        if (heroMm) heroMm.textContent = '38 mm';
      }
    });
  }

  if (detentBtn) {
    detentBtn.addEventListener('click', () => {
      detentEnabled = !detentEnabled;
      detentBtn.textContent = detentEnabled ? 'Detent: On' : 'Detent: Off';
      detentBtn.setAttribute('aria-pressed', String(detentEnabled));
      if (detentEnabled) playDetentTick(1800);
    });
  }

  if (heroScrubber) {
    heroScrubber.addEventListener('input', () => {
      heroSplit = Number(heroScrubber.value) / 100;
      if (heroMm) heroMm.textContent = `${String(Math.round(heroSplit * 240)).padStart(2, '0')} mm`;
    });
  }

  if (mobileScrubber) {
    mobileScrubber.addEventListener('input', () => {
      mobileSplit = Number(mobileScrubber.value) / 100;
      if (mobileMm) mobileMm.textContent = `${String(Math.round(mobileSplit * 240)).padStart(2, '0')} mm`;
    });
  }

  const setActiveChapter = (num, chime = false) => {
    if (num === activeChapter) return;
    activeChapter = num;
    if (chime) playDetentTick(1450 + num * 90);
    for (const card of chapters) {
      card.classList.toggle('is-active', Number(card.dataset.chapter) === num);
    }
  };

  for (const card of chapters) {
    card.addEventListener('click', () => {
      const num = Number(card.dataset.chapter);
      manualChapter = num;
      setActiveChapter(num, true);
    });
  }

  for (const link of jumpLinks) {
    link.addEventListener('click', (event) => {
      const num = Number(link.dataset.jumpChapter);
      const target = chapters.find((c) => Number(c.dataset.chapter) === num);
      if (!target) return;
      event.preventDefault();
      manualChapter = num;
      setActiveChapter(num, true);
      target.scrollIntoView({ behavior: reducedMotion ? 'auto' : 'smooth', block: 'center' });
    });
  }

  // Keyboard craft shortcuts (T = stock, A/S/P = projection, R = reset orbit, 1-5 = focus layer)
  window.addEventListener('keydown', (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    const tag = e.target?.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
    const key = e.key.toLowerCase();
    if (key === 't') {
      setTheme(nextStock(currentTheme), true, true);
    } else if (key === 'a') {
      setProjection('axon', true);
    } else if (key === 's') {
      setProjection('section', true);
    } else if (key === 'p') {
      setProjection('plan', true);
    } else if (key === 'r') {
      setProjection('axon', true);
    } else if (key >= '1' && key <= '5') {
      const num = Number(key);
      manualChapter = num;
      setActiveChapter(num, true);
    }
  });

  // Interactive 360° drag-to-orbit + live hover hit-testing over transparent portals AND mobile inline canvas
  let dragging = false;
  let dragDist = 0;
  let lastX = 0;
  let lastY = 0;

  const attachOrbit = (el, pickRenderer) => {
    if (!el) return;
    el.addEventListener('pointerdown', (e) => {
      dragging = true;
      dragDist = 0;
      lastX = e.clientX;
      lastY = e.clientY;
      el.setPointerCapture(e.pointerId);
    });
    el.addEventListener('pointermove', (e) => {
      if (el !== mobileCanvas) {
        crosshair = { x: e.clientX, y: e.clientY };
        if (pickRenderer && !dragging) {
          hoveredLayer = pickRenderer.hitTest(e.clientX, e.clientY);
        }
      }
      if (!dragging) return;
      const dx = e.clientX - lastX;
      const dy = e.clientY - lastY;
      dragDist += Math.hypot(dx, dy);
      lastX = e.clientX;
      lastY = e.clientY;
      userYawOffset += dx * 0.0085;
      userPitchOffset = clamp(userPitchOffset + dy * 0.007, -0.45, 0.85);
    });
    el.addEventListener('pointerup', (e) => {
      if (dragging && dragDist < 6 && pickRenderer) {
        const hit = pickRenderer.hitTest(e.clientX, e.clientY);
        if (hit >= 1 && hit <= 5) {
          manualChapter = hit;
          setActiveChapter(hit, true);
        }
      }
      dragging = false;
    });
    el.addEventListener('pointercancel', () => { dragging = false; });
    el.addEventListener('pointerleave', () => {
      dragging = false;
      crosshair = null;
      hoveredLayer = 0;
    });
  };

  for (const zone of orbitZones) attachOrbit(zone, bgRenderer);
  attachOrbit(mobileCanvas, mobileRenderer);

  window.addEventListener('scroll', () => {
    manualChapter = null;
  }, { passive: true });

  window.addEventListener('resize', () => {
    if (bgRenderer) bgRenderer.resize();
    if (mobileRenderer) mobileRenderer.resize();
    lastDesktopKey = '';
    lastMobileKey = '';
  });

  const computeTargetPose = (time) => {
    const vh = window.innerHeight || 900;
    const vw = window.innerWidth || 1440;
    const scrollY = window.scrollY;
    const spec = projectionSpec(projectionMode);

    if (!storySection) {
      return {
        centerX: 0.71, centerY: 0.49, zoom: 0.86, opacity: 1, progress: heroSplit,
        yaw: spec.yaw + userYawOffset, pitch: spec.pitch + userPitchOffset,
        stage: 1, showLeaders: false, showDim: false, showHud: false,
      };
    }

    const storyRect = storySection.getBoundingClientRect();
    const storyTop = storyRect.top;
    const storyBottom = storyRect.bottom;
    const storyHeight = Math.max(1, storyRect.height);

    const heroToStory = easeOutCubic(clamp((vh * 0.85 - storyTop) / (vh * 0.65), 0, 1));
    const storyExit = easeOutCubic(clamp((vh * 0.52 - storyBottom) / (vh * 0.55), 0, 1));
    const storyProgress = clamp((vh * 0.45 - storyTop) / (storyHeight - vh * 0.25), 0, 1);

    let closestChapter = activeChapter;
    if (heroToStory > 0.35 && storyExit < 0.85 && manualChapter === null) {
      let bestDist = Infinity;
      const midY = vh * 0.48;
      for (const card of chapters) {
        const r = card.getBoundingClientRect();
        const dist = Math.abs((r.top + r.bottom) * 0.5 - midY);
        if (dist < bestDist) {
          bestDist = dist;
          closestChapter = Number(card.dataset.chapter);
        }
      }
      setActiveChapter(closestChapter, true);
    }

    const heroX = vw > 1240 ? 0.71 : 0.73;
    const storyX = vw > 1240 ? 0.29 : 0.27;
    let centerX = heroX + (storyX - heroX) * heroToStory;
    centerX = centerX + (0.50 - centerX) * storyExit;

    const centerY = 0.455 + heroToStory * 0.055 + storyExit * -0.02;
    const zoom = (0.80 + heroToStory * 0.14) + storyExit * 0.16;
    const opacity = 1 - storyExit * 0.84;

    const inStoryP = 0.22 + storyProgress * 0.76;
    const progress = heroSplit + (inStoryP - heroSplit) * heroToStory;

    const ambientOrbit = (reducedMotion ? 0 : time * 0.11) * (1 - heroToStory + storyExit);
    const scrollYaw = scrollY * 0.00045;
    const yaw = spec.yaw + userYawOffset + ambientOrbit + (projectionMode === 'axon' ? scrollYaw * 0.35 : 0);
    const pitch = clamp(spec.pitch + userPitchOffset, 0.06, 1.44);

    const inStory = heroToStory > 0.55 && storyExit < 0.45;
    return {
      centerX,
      centerY,
      zoom,
      opacity,
      progress: clamp(progress, 0, 1),
      yaw,
      pitch,
      stage: heroToStory < 0.3 ? 1 : (storyExit > 0.5 ? 6 : activeChapter),
      showLeaders: inStory,
      showDim: inStory,
      showHud: inStory,
    };
  };

  const start = performance.now();
  const loop = (now) => {
    window.requestAnimationFrame(loop);
    const time = reducedMotion ? 0 : (now - start) * 0.001;
    const isDesktop = window.innerWidth > 1020;

    if (isDesktop && bgRenderer) {
      const target = computeTargetPose(time);
      const smooth = reducedMotion ? 1 : 0.14;
      curProgress += (target.progress - curProgress) * smooth;
      curCenterX += (target.centerX - curCenterX) * smooth;
      curCenterY += (target.centerY - curCenterY) * smooth;
      curZoom += (target.zoom - curZoom) * smooth;
      curOpacity += (target.opacity - curOpacity) * smooth;
      curYaw += (target.yaw - curYaw) * smooth;
      curPitch += (target.pitch - curPitch) * smooth;

      if (floatingHud && target.showHud !== hudVisible) {
        hudVisible = target.showHud;
        floatingHud.classList.toggle('is-visible', hudVisible);
      }

      const mm = `${(easeOutCubic(curProgress) * 240).toFixed(1).padStart(5, '0')} mm`;
      if (mm !== renderedMm) {
        renderedMm = mm;
        if (caliperEl) caliperEl.textContent = mm;
      }

      if (portalAngles) {
        const yDeg = Math.round(((curYaw * 180) / Math.PI) % 360);
        const pDeg = Math.round((curPitch * 180) / Math.PI);
        const aText = `YAW ${yDeg}° · PIT ${pDeg}°`;
        if (aText !== renderedAngles) {
          renderedAngles = aText;
          portalAngles.textContent = aText;
        }
      }

      const desktopKey = `${curProgress.toFixed(4)}|${target.stage}|${hoveredLayer}|${curYaw.toFixed(4)}|${curPitch.toFixed(4)}|${curCenterX.toFixed(4)}|${curCenterY.toFixed(4)}|${curZoom.toFixed(4)}|${curOpacity.toFixed(4)}|${currentTheme}|${crosshair ? `${crosshair.x},${crosshair.y}` : ''}|${target.showLeaders}|${target.showDim}`;
      if (!reducedMotion || desktopKey !== lastDesktopKey) {
        lastDesktopKey = desktopKey;
        bgRenderer.render({
          progress: curProgress,
          activeStage: target.stage,
          hoveredLayer,
          yaw: curYaw,
          pitch: curPitch,
          time,
          crosshair: target.showHud || curOpacity > 0.5 ? crosshair : null,
          centerX: curCenterX,
          centerY: curCenterY,
          zoom: curZoom,
          opacity: curOpacity,
          theme: currentTheme,
          showLeaders: target.showLeaders,
          showDim: target.showDim,
          showGrid: false,
        });
      }
    } else if (!isDesktop && mobileRenderer) {
      if (!mobileVisible) return;
      const spec = projectionSpec(projectionMode);
      const smooth = reducedMotion ? 1 : 0.15;
      curProgress += (mobileSplit - curProgress) * smooth;
      curYaw += (spec.yaw + userYawOffset - curYaw) * smooth;
      curPitch += (clamp(spec.pitch + userPitchOffset, 0.08, 1.4) - curPitch) * smooth;

      const mobileKey = `${curProgress.toFixed(4)}|${activeChapter}|${curYaw.toFixed(4)}|${curPitch.toFixed(4)}|${currentTheme}`;
      if (!reducedMotion || mobileKey !== lastMobileKey) {
        lastMobileKey = mobileKey;
        mobileRenderer.render({
          progress: curProgress,
          activeStage: activeChapter,
          hoveredLayer: 0,
          yaw: curYaw,
          pitch: curPitch,
          time,
          centerX: 0.5,
          centerY: 0.52,
          zoom: 1.25,
          opacity: 1,
          theme: currentTheme,
          showLeaders: false,
          showDim: false,
          showGrid: true,
        });
      }
    }
  };

  window.requestAnimationFrame(loop);
}

function initAssemblyBench() {
  const bench = document.querySelector('[data-bench]');
  if (!bench) return;

  const buttons = [...bench.querySelectorAll('[data-station]')];
  const fill = bench.querySelector('[data-bench-fill]');
  const carriage = bench.querySelector('[data-bench-carriage]');
  const workpiece = bench.querySelector('[data-bench-workpiece]');
  const laser = bench.querySelector('[data-bench-laser]');
  const jigs = [...bench.querySelectorAll('[data-jig]')];
  const metaPane = bench.querySelector('[data-bench-meta]');
  const logPane = bench.querySelector('[data-bench-log]');
  const cycleBtn = bench.querySelector('[data-bench-cycle]');
  const nextBtn = bench.querySelector('[data-bench-next]');

  let active = 0;
  let timer = 0;

  const selectStation = (index, chime = false) => {
    active = ((index % BENCH_STATIONS.length) + BENCH_STATIONS.length) % BENCH_STATIONS.length;
    const pct = (active / (BENCH_STATIONS.length - 1)) * 100;
    const data = BENCH_STATIONS[active];

    if (fill) fill.style.width = `${pct}%`;
    if (carriage) carriage.style.left = `${pct}%`;
    if (workpiece) workpiece.setAttribute('transform', `translate(${data.x}, 0)`);
    if (laser) laser.setAttribute('transform', `translate(${data.x}, 0)`);
    if (chime) playDetentTick(1500 + active * 110);

    jigs.forEach((jig, idx) => {
      jig.style.opacity = idx === active ? '1' : idx < active ? '0.68' : '0.35';
    });

    buttons.forEach((btn, idx) => {
      btn.classList.toggle('is-active', idx === active);
      btn.classList.toggle('is-done', idx < active);
      btn.setAttribute('aria-selected', String(idx === active));
    });

    if (metaPane) {
      metaPane.innerHTML = [
        `<div class="bench-meta-row"><span>Station</span><strong>${data.station}</strong></div>`,
        `<div class="bench-meta-row"><span>Trigger</span><strong>${data.trigger}</strong></div>`,
        `<div class="bench-meta-row"><span>Pipeline</span><strong>${data.pipeline}</strong></div>`,
        `<div class="bench-meta-row"><span>Status</span><strong class="${data.statusClass}">${data.status}</strong></div>`,
      ].join('');
    }
    if (logPane) logPane.innerHTML = data.log;
  };

  const stopCycle = () => {
    if (!timer) return;
    window.clearInterval(timer);
    timer = 0;
    if (cycleBtn) {
      cycleBtn.textContent = 'Auto-cycle';
      cycleBtn.classList.remove('is-running');
      cycleBtn.setAttribute('aria-pressed', 'false');
    }
  };

  buttons.forEach((btn) => {
    btn.addEventListener('click', () => {
      stopCycle();
      selectStation(Number(btn.dataset.station), true);
    });
  });

  // Make each drawn SVG mechanical jig directly clickable too!
  jigs.forEach((jig) => {
    jig.addEventListener('click', () => {
      stopCycle();
      selectStation(Number(jig.dataset.jig), true);
    });
  });

  if (nextBtn) {
    nextBtn.addEventListener('click', () => {
      stopCycle();
      selectStation(active + 1, true);
    });
  }

  if (cycleBtn) {
    cycleBtn.addEventListener('click', () => {
      if (timer) {
        stopCycle();
        return;
      }
      cycleBtn.textContent = 'Pause cycle';
      cycleBtn.classList.add('is-running');
      cycleBtn.setAttribute('aria-pressed', 'true');
      selectStation(active + 1, true);
      timer = window.setInterval(() => selectStation(active + 1, true), 2600);
    });
  }

  selectStation(0, false);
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

function initDepthRail() {
  const links = [...document.querySelectorAll('[data-depth-link]')];
  if (!links.length || typeof IntersectionObserver === 'undefined') return;

  const sections = links
    .map((link) => ({ link, el: document.getElementById(link.dataset.depthLink) }))
    .filter((item) => item.el);

  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        const id = entry.target.id;
        for (const item of sections) {
          item.link.classList.toggle('is-active', item.el.id === id);
        }
      }
    },
    { rootMargin: '-35% 0px -55% 0px', threshold: 0 },
  );

  for (const item of sections) observer.observe(item.el);

  window.addEventListener('scroll', () => {
    if (window.scrollY < 160) {
      for (const item of sections) {
        item.link.classList.toggle('is-active', item.el.id === 'top');
      }
    }
  }, { passive: true });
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
