// Bespoke 120fps Retina 3D architectural drafting & exploded-assembly renderer.
// Zero external dependencies, zero SVG filter jank, pure 3D matrix projection with
// hand-drafted overhanging ink lines, cross-hatched cutaway faces, rotating horology
// gears, sculpted pop-up sub-assemblies, signal pulses, and magnetic 3D leader lines.

const PALETTE = {
  bg: '#101217',
  ink: '#edeef2',
  inkMid: '#a6aab8',
  inkDim: '#5b6070',
  grid: 'rgba(255, 255, 255, 0.028)',
  brass: '#cfa572',
  brassSoft: 'rgba(207, 165, 114, 0.34)',
  brassFaint: 'rgba(207, 165, 114, 0.14)',
  indigo: '#7e96ff',
  indigoDeep: '#5e6ad2',
  indigoSoft: 'rgba(126, 150, 255, 0.32)',
  emerald: '#4cc38a',
  emeraldSoft: 'rgba(76, 195, 138, 0.34)',
  violet: '#b298ff',
  slabTop: '#191c24',
  slabTopActive: '#1f232e',
  slabBlue: '#171d36',
  slabBlueActive: '#1e2648',
  slabGreen: '#131b19',
  slabGreenActive: '#172520',
  slabSideA: '#13161d',
  slabSideB: '#0f1117',
};

const LAYER_META = [
  { id: 1, tag: '01 INT', name: 'INTAKE MANIFOLD', accent: PALETTE.brass, top: PALETTE.slabTop, topActive: PALETTE.slabTopActive },
  { id: 2, tag: '02 CTL', name: 'CONTROL PLANE', accent: PALETTE.indigo, top: PALETTE.slabTop, topActive: PALETTE.slabTopActive },
  { id: 3, tag: '03 GIT', name: 'BLUEPRINT DECK', accent: PALETTE.indigo, top: PALETTE.slabBlue, topActive: PALETTE.slabBlueActive },
  { id: 4, tag: '04 RUN', name: 'RUNNER BAY', accent: PALETTE.brass, top: PALETTE.slabTop, topActive: PALETTE.slabTopActive },
  { id: 5, tag: '05 SHP', name: 'SHIPPING GATE', accent: PALETTE.emerald, top: PALETTE.slabGreen, topActive: PALETTE.slabGreenActive },
];

export function projectPoint(x, y, z, cam) {
  // Rotate around vertical Y axis (yaw = rz), then around horizontal X axis (pitch = rx).
  // World coordinates: X = right, Z = depth (front-back), Y = vertical up!
  const cy = Math.cos(cam.yaw);
  const sy = Math.sin(cam.yaw);
  const cp = Math.cos(cam.pitch);
  const sp = Math.sin(cam.pitch);

  const rx1 = x * cy - z * sy;
  const rz1 = x * sy + z * cy;
  const ry2 = y * cp - rz1 * sp;
  const rz2 = y * sp + rz1 * cp;

  const dist = cam.dist;
  const scale = cam.fov / Math.max(220, dist - rz2);
  return {
    sx: cam.cx + rx1 * scale,
    sy: cam.cy - ry2 * scale,
    depth: rz2,
    scale,
  };
}

// Draws a crisp architectural ink line with subtle overhanging corner ticks (signature drafting craft).
function draftLine(ctx, a, b, color, width = 1, overhang = 0, dash = null) {
  const dx = b.sx - a.sx;
  const dy = b.sy - a.sy;
  const len = Math.hypot(dx, dy);
  if (len < 0.5) return;
  const ux = dx / len;
  const uy = dy / len;

  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = width;
  if (dash) ctx.setLineDash(dash);
  ctx.beginPath();
  ctx.moveTo(a.sx - ux * overhang, a.sy - uy * overhang);
  ctx.lineTo(b.sx + ux * overhang, b.sy + uy * overhang);
  ctx.stroke();
  ctx.restore();
}

// Fills a 3D polygon with Path2D and clips diagonal architectural hatch lines cleanly inside it.
function drawPoly(ctx, pts, { fill, stroke, lineWidth = 1, hatch = null, hatchSpacing = 7, overhang = 0 }) {
  if (pts.length < 3) return;
  const poly = new Path2D();
  poly.moveTo(pts[0].sx, pts[0].sy);
  for (let i = 1; i < pts.length; i += 1) poly.lineTo(pts[i].sx, pts[i].sy);
  poly.closePath();

  ctx.save();
  if (fill) {
    ctx.fillStyle = fill;
    ctx.fill(poly);
  }

  if (hatch) {
    ctx.save();
    ctx.clip(poly);
    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;
    for (const p of pts) {
      if (p.sx < minX) minX = p.sx;
      if (p.sy < minY) minY = p.sy;
      if (p.sx > maxX) maxX = p.sx;
      if (p.sy > maxY) maxY = p.sy;
    }
    ctx.strokeStyle = hatch;
    ctx.lineWidth = 0.85;
    ctx.beginPath();
    const h = maxY - minY;
    for (let x = minX - h; x <= maxX + h; x += hatchSpacing) {
      ctx.moveTo(x, maxY);
      ctx.lineTo(x + h * 0.72, minY);
    }
    ctx.stroke();
    ctx.restore();
  }

  if (stroke) {
    if (overhang > 0) {
      for (let i = 0; i < pts.length; i += 1) {
        draftLine(ctx, pts[i], pts[(i + 1) % pts.length], stroke, lineWidth, overhang);
      }
    } else {
      ctx.strokeStyle = stroke;
      ctx.lineWidth = lineWidth;
      ctx.stroke(poly);
    }
  }
  ctx.restore();
}

// Draws an extruded 3D rectangular prism with properly wound opaque top & hatched cutaway sides.
function drawBox3D(ctx, cam, { cx, cy, cz, w, h, d, topFill, sideFillA, sideFillB, stroke, hatch, lineWidth = 1, overhang = 0 }) {
  const hw = w / 2;
  const hd = d / 2;
  const yTop = cy + h / 2;
  const yBot = cy - h / 2;

  const t = [
    projectPoint(cx - hw, yTop, cz - hd, cam),
    projectPoint(cx + hw, yTop, cz - hd, cam),
    projectPoint(cx + hw, yTop, cz + hd, cam),
    projectPoint(cx - hw, yTop, cz + hd, cam),
  ];
  const b = [
    projectPoint(cx - hw, yBot, cz - hd, cam),
    projectPoint(cx + hw, yBot, cz - hd, cam),
    projectPoint(cx + hw, yBot, cz + hd, cam),
    projectPoint(cx - hw, yBot, cz + hd, cam),
  ];

  // Collect front-facing vertical side faces (facing toward the viewer) and sort back-to-front.
  const sideDefs = [
    { pts: [t[0], t[1], b[1], b[0]], fill: sideFillA },
    { pts: [t[1], t[2], b[2], b[1]], fill: sideFillB },
    { pts: [t[2], t[3], b[3], b[2]], fill: sideFillA },
    { pts: [t[3], t[0], b[0], b[3]], fill: sideFillB },
  ];

  const faces = [];
  for (const s of sideDefs) {
    const cross = (s.pts[1].sx - s.pts[0].sx) * (s.pts[2].sy - s.pts[0].sy) - (s.pts[1].sy - s.pts[0].sy) * (s.pts[2].sx - s.pts[0].sx);
    if (cross < 0) {
      const avgDepth = (s.pts[0].depth + s.pts[1].depth + s.pts[2].depth + s.pts[3].depth) * 0.25;
      faces.push({ pts: s.pts, fill: s.fill, hatch, depth: avgDepth });
    }
  }

  faces.sort((a, c) => a.depth - c.depth);
  for (const f of faces) {
    drawPoly(ctx, f.pts, { fill: f.fill, stroke, lineWidth: lineWidth * 0.85, hatch: f.hatch, hatchSpacing: 5 });
  }

  // Always draw top face cleanly above sides when pitch >= 0.
  drawPoly(ctx, t, { fill: topFill, stroke, lineWidth, overhang });

  return { top: t, bot: b };
}

// Draws an extruded octagonal prism (for chamfered architectural plates).
function drawOctaSlab(ctx, cam, { cy, r, chamfer, h, topFill, stroke, hatch, lineWidth = 1.15, overhang = 3 }) {
  const c = r - chamfer;
  const ring = [
    [-c, -r], [c, -r], [r, -c], [r, c],
    [c, r], [-c, r], [-r, c], [-r, -c],
  ];
  const yTop = cy + h / 2;
  const yBot = cy - h / 2;
  const top = ring.map(([x, z]) => projectPoint(x, yTop, z, cam));
  const bot = ring.map(([x, z]) => projectPoint(x, yBot, z, cam));

  // Front-facing chamfered cutaway edges sorted back-to-front.
  const sides = [];
  for (let i = 0; i < ring.length; i += 1) {
    const j = (i + 1) % ring.length;
    const pts = [top[i], top[j], bot[j], bot[i]];
    const cross = (pts[1].sx - pts[0].sx) * (pts[2].sy - pts[0].sy) - (pts[1].sy - pts[0].sy) * (pts[2].sx - pts[0].sx);
    if (cross < 0) {
      const depth = (pts[0].depth + pts[1].depth + pts[2].depth + pts[3].depth) * 0.25;
      sides.push({ pts, depth, shade: i % 2 === 0 ? PALETTE.slabSideA : PALETTE.slabSideB });
    }
  }
  sides.sort((a, b) => a.depth - b.depth);
  for (const s of sides) {
    drawPoly(ctx, s.pts, { fill: s.shade, stroke, lineWidth: lineWidth * 0.82, hatch, hatchSpacing: 5.5 });
  }

  // Top face
  drawPoly(ctx, top, { fill: topFill, stroke, lineWidth, overhang });

  // Inner recessed architectural hairline border
  const inner = ring.map(([x, z]) => projectPoint(x * 0.91, yTop + 0.5, z * 0.91, cam));
  drawPoly(ctx, inner, { stroke: 'rgba(237,238,242,0.13)', lineWidth: 0.75 });

  // 4 corner bore registration rings
  const bore = r * 0.78;
  const bores = [[-bore, -bore], [bore, -bore], [bore, bore], [-bore, bore]];
  for (const [bx, bz] of bores) {
    const p = projectPoint(bx, yTop + 0.6, bz, cam);
    ctx.save();
    ctx.strokeStyle = PALETTE.brass;
    ctx.globalAlpha = 0.78;
    ctx.lineWidth = 0.9;
    ctx.beginPath();
    ctx.ellipse(p.sx, p.sy, 4.2 * p.scale, Math.max(1.4, 4.2 * p.scale * Math.abs(Math.sin(cam.pitch))), 0, 0, Math.PI * 2);
    ctx.stroke();
    ctx.restore();
  }

  return { top, bot, yTop, yBot };
}

// Draws a 3D projected ring / gear on horizontal plane Y.
function drawDraftGear(ctx, cam, { cx = 0, cy, cz = 0, radius, teeth = 24, angle = 0, color, lineWidth = 0.9 }) {
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = lineWidth;
  if (teeth > 0) {
    ctx.beginPath();
    const steps = teeth * 2;
    for (let i = 0; i <= steps; i += 1) {
      const a = angle + (i / steps) * Math.PI * 2;
      const rad = i % 2 === 0 ? radius : radius - 4.5;
      const p = projectPoint(cx + Math.cos(a) * rad, cy, cz + Math.sin(a) * rad, cam);
      if (i === 0) ctx.moveTo(p.sx, p.sy);
      else ctx.lineTo(p.sx, p.sy);
    }
    ctx.closePath();
    ctx.stroke();
  } else {
    ctx.beginPath();
    for (let i = 0; i <= 56; i += 1) {
      const a = (i / 56) * Math.PI * 2;
      const p = projectPoint(cx + Math.cos(a) * radius, cy, cz + Math.sin(a) * radius, cam);
      if (i === 0) ctx.moveTo(p.sx, p.sy);
      else ctx.lineTo(p.sx, p.sy);
    }
    ctx.closePath();
    ctx.setLineDash([8, 6]);
    ctx.stroke();
  }

  // Inner reference circle
  ctx.beginPath();
  for (let i = 0; i <= 36; i += 1) {
    const a = (i / 36) * Math.PI * 2;
    const p = projectPoint(cx + Math.cos(a) * (radius - 11), cy, cz + Math.sin(a) * (radius - 11), cam);
    if (i === 0) ctx.moveTo(p.sx, p.sy);
    else ctx.lineTo(p.sx, p.sy);
  }
  ctx.closePath();
  ctx.strokeStyle = 'rgba(207, 165, 114, 0.22)';
  ctx.setLineDash([4, 4]);
  ctx.stroke();
  ctx.restore();
}

function drawWorldLabel(ctx, cam, x, y, z, text, color, size = 9, align = 'center') {
  const p = projectPoint(x, y, z, cam);
  ctx.save();
  ctx.font = `400 ${Math.max(7.5, size * p.scale).toFixed(1)}px "JetBrains Mono", ui-monospace, monospace`;
  ctx.fillStyle = color;
  ctx.textAlign = align;
  ctx.textBaseline = 'middle';
  ctx.fillText(text, p.sx, p.sy);
  ctx.restore();
}

// Draws layer-specific sculpted 3D mechanical detail on each of the 5 plates.
function drawLayerDetail(ctx, cam, layerId, yTop, { explode, isFocused, time, compact }) {
  const lift = isFocused ? 1 : explode * 0.35;

  if (layerId === 5) {
    // PLATE 05: SHIPPING GATE — Mechanical vernier caliper jaws + emerald MERGED block
    const jawOffset = 22 + Math.sin(time * 1.4) * 5 * (isFocused ? 1 : 0.3);
    // Left & right caliper jaws measuring the PR workpiece block
    drawBox3D(ctx, cam, {
      cx: -jawOffset - 14, cy: yTop + 6, cz: 0, w: 14, h: 12, d: 64,
      topFill: '#1a2421', sideFillA: '#121917', sideFillB: '#0d1311',
      stroke: PALETTE.emerald, hatch: PALETTE.emeraldSoft, lineWidth: 0.9,
    });
    drawBox3D(ctx, cam, {
      cx: jawOffset + 14, cy: yTop + 6, cz: 0, w: 14, h: 12, d: 64,
      topFill: '#1a2421', sideFillA: '#121917', sideFillB: '#0d1311',
      stroke: PALETTE.emerald, hatch: PALETTE.emeraldSoft, lineWidth: 0.9,
    });
    // Central verified PR block inside jaws
    drawBox3D(ctx, cam, {
      cx: 0, cy: yTop + 7 + lift * 6, cz: 0, w: 34, h: 14, d: 34,
      topFill: '#122920', sideFillA: '#0d2018', sideFillB: '#0a1813',
      stroke: PALETTE.emerald, hatch: PALETTE.emeraldSoft, lineWidth: 1.15,
    });
    // Caliper centerline
    draftLine(ctx, projectPoint(-78, yTop + 1, 0, cam), projectPoint(78, yTop + 1, 0, cam), 'rgba(76,195,138,0.45)', 0.9, 0, [6, 4]);
    if (!compact) {
      drawWorldLabel(ctx, cam, 0, yTop + 15 + lift * 6, 0, 'MERGED', PALETTE.emerald, 8.5);
      drawWorldLabel(ctx, cam, 0, yTop + 2, 66, 'CI 4/4 · RISK: LOW', 'rgba(76,195,138,0.85)', 7.5);
    }
    return;
  }

  if (layerId === 4) {
    // PLATE 04: RUNNER BAY — Octagonal gVisor containment cage + 4 sculpted pop-up harness collet blocks!
    const collets = [
      { x: -34, z: -32, label: 'CLAUDE', color: PALETTE.brass, pop: 18 },
      { x: 34, z: -32, label: 'CODEX', color: PALETTE.indigo, pop: 24 },
      { x: -34, z: 32, label: 'AGY', color: PALETTE.emerald, pop: 20 },
      { x: 34, z: 32, label: 'PI', color: PALETTE.violet, pop: 15 },
    ];
    // Sort back-to-front by camera depth so overlapping popped collets occlude perfectly!
    const sorted = collets
      .map((c) => ({ ...c, depth: projectPoint(c.x, yTop, c.z, cam).depth }))
      .sort((a, b) => a.depth - b.depth);

    for (const c of sorted) {
      const popY = yTop + 6 + lift * c.pop;
      // Vertical dashed socket guide lines when collet pops up
      if (lift > 0.12) {
        draftLine(
          ctx,
          projectPoint(c.x, yTop + 1, c.z, cam),
          projectPoint(c.x, popY - 6, c.z, cam),
          c.color, 0.85, 0, [3, 3],
        );
      }
      drawBox3D(ctx, cam, {
        cx: c.x, cy: popY, cz: c.z, w: 42, h: 12, d: 38,
        topFill: '#1a1d26', sideFillA: '#13161e', sideFillB: '#0e1017',
        stroke: c.color, hatch: 'rgba(237,238,242,0.14)', lineWidth: 1,
      });
      if (!compact) {
        drawWorldLabel(ctx, cam, c.x, popY + 7, c.z, c.label, PALETTE.ink, 7.5);
      }
    }
    return;
  }

  if (layerId === 3) {
    // PLATE 03: BLUEPRINT DECK — Projected drafting grid + 5 raised pipeline step pylons + moving execution pulse!
    for (let g = -66; g <= 66; g += 22) {
      draftLine(ctx, projectPoint(g, yTop + 0.6, -66, cam), projectPoint(g, yTop + 0.6, 66, cam), 'rgba(126,150,255,0.12)', 0.7);
      draftLine(ctx, projectPoint(-66, yTop + 0.6, g, cam), projectPoint(66, yTop + 0.6, g, cam), 'rgba(126,150,255,0.12)', 0.7);
    }
    const steps = [
      { x: -64, label: 'CHK', color: PALETTE.indigo },
      { x: -32, label: 'IMP', color: PALETTE.indigo },
      { x: 0, label: 'PUB', color: PALETTE.brass },
      { x: 32, label: 'GATE', color: PALETTE.indigo },
      { x: 64, label: 'MRG', color: PALETTE.emerald },
    ];
    // Rail line
    draftLine(ctx, projectPoint(-70, yTop + 5, 0, cam), projectPoint(70, yTop + 5, 0, cam), PALETTE.indigo, 1.3);

    // Animated execution beam traveling along the 5 pipeline pylons
    const pulseX = -64 + ((time * 28) % 128);
    const pulseP = projectPoint(pulseX, yTop + 6, 0, cam);
    ctx.save();
    ctx.fillStyle = PALETTE.brass;
    ctx.beginPath();
    ctx.arc(pulseP.sx, pulseP.sy, 3.2 * pulseP.scale, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();

    const sortedSteps = steps
      .map((s) => ({ ...s, depth: projectPoint(s.x, yTop, 0, cam).depth }))
      .sort((a, b) => a.depth - b.depth);

    for (const s of sortedSteps) {
      const h = 10 + lift * 8;
      drawBox3D(ctx, cam, {
        cx: s.x, cy: yTop + h / 2, cz: 0, w: 16, h, d: 16,
        topFill: '#1a2240', sideFillA: '#131932', sideFillB: '#0f1428',
        stroke: s.color, hatch: PALETTE.indigoSoft, lineWidth: 0.95,
      });
      if (!compact) {
        drawWorldLabel(ctx, cam, s.x, yTop + 2, 26, s.label, s.color, 7);
      }
    }
    return;
  }

  if (layerId === 2) {
    // PLATE 02: CONTROL PLANE — Rotating precision escapement gear + raised 3D MCH-CP Go binary die!
    drawDraftGear(ctx, cam, {
      cy: yTop + 1.2,
      radius: 66,
      teeth: 28,
      angle: time * 0.22,
      color: 'rgba(126, 150, 255, 0.42)',
      lineWidth: 0.9,
    });
    // 4 radial bus lines
    const dirs = [[-1, 0], [1, 0], [0, -1], [0, 1]];
    for (const [dx, dz] of dirs) {
      draftLine(
        ctx,
        projectPoint(dx * 28, yTop + 1.5, dz * 28, cam),
        projectPoint(dx * 74, yTop + 1.5, dz * 74, cam),
        PALETTE.indigoDeep, 1.15,
      );
    }
    // Central raised MCH-CP Go binary processor block
    const dieY = yTop + 9 + lift * 16;
    if (lift > 0.15) {
      draftLine(ctx, projectPoint(0, yTop + 1, 0, cam), projectPoint(0, dieY - 9, 0, cam), PALETTE.indigo, 1, 0, [3, 3]);
    }
    drawBox3D(ctx, cam, {
      cx: 0, cy: dieY, cz: 0, w: 54, h: 16, d: 54,
      topFill: '#171d33', sideFillA: '#111629', sideFillB: '#0d1120',
      stroke: isFocused ? PALETTE.brass : PALETTE.indigo,
      hatch: PALETTE.indigoSoft, lineWidth: 1.15, overhang: 2,
    });
    if (!compact) {
      drawWorldLabel(ctx, cam, 0, dieY + 9, 0, 'MCH-CP', PALETTE.ink, 8.5);
    }
    return;
  }

  if (layerId === 1) {
    // PLATE 01: INTAKE MANIFOLD — 4 raised intake port blocks + 3 extruded Machinist stacked-runs bars!
    const ports = [
      { x: -54, z: -56, label: 'GH' },
      { x: -18, z: -56, label: 'LIN' },
      { x: 18, z: -56, label: 'CRON' },
      { x: 54, z: -56, label: 'MCP' },
    ];
    for (const pt of ports) {
      draftLine(ctx, projectPoint(pt.x, yTop + 1.5, pt.z + 10, cam), projectPoint(pt.x * 0.35, yTop + 1.5, -16, cam), PALETTE.brassSoft, 1);
      drawBox3D(ctx, cam, {
        cx: pt.x, cy: yTop + 5, cz: pt.z, w: 24, h: 10, d: 18,
        topFill: '#1c1f28', sideFillA: '#13161d', sideFillB: '#0f1117',
        stroke: PALETTE.brass, hatch: PALETTE.brassFaint, lineWidth: 0.9,
      });
      if (!compact) drawWorldLabel(ctx, cam, pt.x, yTop + 11, pt.z, pt.label, PALETTE.inkMid, 6.8);
    }

    // Raised 3D Machinist stacked-runs emblem milled right onto the crown!
    const bars = [
      { x: -14, z: -8, opacity: 0.36 },
      { x: 0, z: 14, opacity: 0.68 },
      { x: 14, z: 36, opacity: 1.0 },
    ];
    for (const bar of bars) {
      const barY = yTop + 4.5 + lift * 5;
      drawBox3D(ctx, cam, {
        cx: bar.x, cy: barY, cz: bar.z, w: 54, h: 7, d: 11,
        topFill: `rgba(237, 238, 242, ${bar.opacity})`,
        sideFillA: `rgba(180, 184, 198, ${bar.opacity * 0.6})`,
        sideFillB: `rgba(120, 124, 138, ${bar.opacity * 0.5})`,
        stroke: `rgba(237, 238, 242, ${Math.min(1, bar.opacity + 0.15)})`,
        lineWidth: 0.8,
      });
    }
  }
}

export class ArchitecturalMachineRenderer {
  constructor(canvas, options = {}) {
    this.canvas = canvas;
    this.ctx = canvas.getContext('2d');
    this.compact = Boolean(options.compact);
    this.showLeaders = Boolean(options.showLeaders);
    this.width = 0;
    this.height = 0;
    this.dpr = 1;
    this.layerHitBoxes = [];
    this.resize();
  }

  resize() {
    const rect = this.canvas.getBoundingClientRect();
    if (!rect.width || !rect.height) return;
    this.dpr = Math.min(window.devicePixelRatio || 1, 2);
    this.width = rect.width;
    this.height = rect.height;
    this.canvas.width = Math.round(rect.width * this.dpr);
    this.canvas.height = Math.round(rect.height * this.dpr);
  }

  hitTest(clientX, clientY) {
    const rect = this.canvas.getBoundingClientRect();
    const x = clientX - rect.left;
    const y = clientY - rect.top;
    // Check top-to-bottom in screen paint order (reverse of draw order).
    for (let i = this.layerHitBoxes.length - 1; i >= 0; i -= 1) {
      const box = this.layerHitBoxes[i];
      if (x >= box.minX && x <= box.maxX && y >= box.minY && y <= box.maxY) {
        return box.layerId;
      }
    }
    return 0;
  }

  render({
    progress = 0,
    activeStage = 1,
    yaw = -0.66,
    pitch = 0.56,
    time = 0,
    crosshair = null,
    centerX = 0.5,
    centerY = 0.5,
    zoom = 1,
    opacity = 1,
    showLeaders = this.showLeaders,
    showDim = !this.compact,
    showGrid = false,
  }) {
    if (!this.width || !this.height) this.resize();
    const { ctx, width, height, dpr } = this;
    ctx.save();
    ctx.scale(dpr, dpr);
    ctx.clearRect(0, 0, width, height);
    if (opacity <= 0.01) {
      ctx.restore();
      return;
    }
    ctx.globalAlpha = opacity;

    if (showGrid) {
      const gridStep = 28;
      ctx.strokeStyle = PALETTE.grid;
      ctx.lineWidth = 1;
      ctx.beginPath();
      for (let x = gridStep; x < width; x += gridStep) {
        ctx.moveTo(x + 0.5, 0);
        ctx.lineTo(x + 0.5, height);
      }
      for (let y = gridStep; y < height; y += gridStep) {
        ctx.moveTo(0, y + 0.5);
        ctx.lineTo(width, y + 0.5);
      }
      ctx.stroke();
    }

    const explode = 1 - (1 - Math.min(1, Math.max(0, progress))) ** 3;
    const minDim = Math.min(width, height);
    const fov = minDim * 1.42 * zoom;

    const cam = {
      cx: width * centerX,
      cy: height * centerY,
      yaw,
      pitch,
      fov,
      dist: 780,
    };

    const slabR = 94;
    const slabH = 13;
    const chamfer = 16;

    // 1. Hand-drafted architectural compass construction ring on the datum plane
    const bottomY = -(42 + explode * 116);
    const datumY = bottomY - 26;
    drawDraftGear(ctx, cam, {
      cy: datumY,
      radius: slabR * 1.48,
      teeth: 0,
      angle: 0,
      color: 'rgba(207, 165, 114, 0.16)',
    });
    // Datum perimeter square with dashed hairlines
    const dR = slabR * 1.18;
    const datumPts = [
      projectPoint(-dR, datumY, -dR, cam),
      projectPoint(dR, datumY, -dR, cam),
      projectPoint(dR, datumY, dR, cam),
      projectPoint(-dR, datumY, dR, cam),
    ];
    drawPoly(ctx, datumPts, { stroke: 'rgba(237,238,242,0.13)', hatch: 'rgba(255,255,255,0.018)', hatchSpacing: 10, lineWidth: 0.9 });
    if (!this.compact) {
      drawWorldLabel(ctx, cam, -dR + 48, datumY + 1, dR - 10, 'DATUM 00.00', 'rgba(237,238,242,0.32)', 7.5);
    }

    // Compute exact vertical Y positions for plates 1 (top) .. 5 (bottom)
    const lockedY = [34, 17, 0, -17, -34];
    const explodedY = this.compact ? [96, 48, 0, -48, -96] : [132, 66, 0, -66, -132];
    const plateY = LAYER_META.map((_, idx) => {
      const base = lockedY[idx] + (explodedY[idx] - lockedY[idx]) * explode;
      const isFocused = !this.compact && progress > 0.06 && activeStage === idx + 1;
      return base + (isFocused ? 5 : 0);
    });

    // 2. Vertical dashed brass projection lines running through all 4 corner bores + animated signal pulses down central shaft!
    const bore = slabR * 0.78;
    const boreCorners = [[-bore, -bore], [bore, -bore], [bore, bore], [-bore, bore]];
    const topY = plateY[0];
    const botY = plateY[4];

    if (explode > 0.03) {
      const alpha = Math.min(0.75, explode * 0.85);
      for (const [bx, bz] of boreCorners) {
        draftLine(
          ctx,
          projectPoint(bx, botY - 8, bz, cam),
          projectPoint(bx, topY + 14, bz, cam),
          `rgba(207, 165, 114, ${alpha.toFixed(2)})`,
          0.9, 0, [4, 4],
        );
      }

      // Central vertical fiber data bus + flowing signal packets from Intake down to Shipping Gate!
      draftLine(
        ctx,
        projectPoint(0, botY, 0, cam),
        projectPoint(0, topY, 0, cam),
        `rgba(126, 150, 255, ${(alpha * 0.65).toFixed(2)})`,
        1.1, 0, [2, 4],
      );
      for (let i = 0; i < 3; i += 1) {
        const phase = (time * 0.42 + i / 3) % 1;
        const py = topY - phase * (topY - botY);
        const pp = projectPoint(0, py, 0, cam);
        ctx.save();
        ctx.fillStyle = phase > 0.75 ? PALETTE.emerald : phase > 0.35 ? PALETTE.indigo : PALETTE.brass;
        ctx.beginPath();
        ctx.arc(pp.sx, pp.sy, 2.8 * pp.scale, 0, Math.PI * 2);
        ctx.fill();
        ctx.restore();
      }
    }

    // 3. Draw plates from bottom (5) to top (1) so painter's occlusion is mathematically flawless!
    this.layerHitBoxes = [];
    const leaderAnchors = [];

    for (let idx = 4; idx >= 0; idx -= 1) {
      const meta = LAYER_META[idx];
      const y = plateY[idx];
      const highlightAll = !this.compact && activeStage === 6 && progress > 0.7;
      const isFocused = !this.compact && progress > 0.06 && activeStage === meta.id;
      const isLit = this.compact || isFocused || highlightAll || progress <= 0.06;
      const isPlanView = cam.pitch > 1.05;
      const isAboveFocused = !this.compact && activeStage >= 1 && activeStage <= 5 && meta.id < activeStage;

      ctx.save();
      if (!isLit) {
        ctx.globalAlpha = opacity * (isPlanView && isAboveFocused ? 0.14 : isAboveFocused ? 0.36 : 0.56);
      }

      const strokeColor = isFocused || highlightAll
        ? meta.accent
        : this.compact && meta.id === 1
          ? PALETTE.brass
          : 'rgba(130, 136, 156, 0.52)';

      const hatchColor = meta.id === 3
        ? 'rgba(126, 150, 255, 0.32)'
        : meta.id === 5
          ? 'rgba(76, 195, 138, 0.28)'
          : 'rgba(237, 238, 242, 0.20)';

      const slab = drawOctaSlab(ctx, cam, {
        cy: y,
        r: slabR,
        chamfer,
        h: slabH,
        topFill: isFocused || highlightAll ? meta.topActive : meta.top,
        stroke: strokeColor,
        hatch: hatchColor,
        lineWidth: isFocused ? 1.45 : 1.0,
        overhang: isFocused ? 4.5 : 2.5,
      });

      // Layer-specific sculpted 3D internals!
      drawLayerDetail(ctx, cam, meta.id, slab.yTop, {
        explode,
        isFocused: isFocused || highlightAll,
        time,
        compact: this.compact,
      });

      // Compute 2D bounding box for click picking + rightmost vertex for magnetic architectural leader callout!
      let minX = Infinity;
      let maxX = -Infinity;
      let minY = Infinity;
      let maxY = -Infinity;
      let rightPt = slab.top[0];
      for (const p of slab.top) {
        if (p.sx < minX) minX = p.sx;
        if (p.sx > maxX) {
          maxX = p.sx;
          rightPt = p;
        }
        if (p.sy < minY) minY = p.sy;
        if (p.sy > maxY) maxY = p.sy;
      }
      this.layerHitBoxes.push({ layerId: meta.id, minX, maxX, minY, maxY });
      leaderAnchors.push({ meta, anchor: rightPt, isActive: isFocused || highlightAll });

      ctx.restore();
    }

    // 4. Magnetic 3D Architectural Callout Leader Lines (anchored to right edge of machine cluster!)
    if (showLeaders && width > 720) {
      const labelX = Math.min(width - 104, cam.cx + slabR * (cam.fov / cam.dist) * 1.48);
      const totalSpan = 128 + explode * 188;
      const startY = cam.cy - totalSpan * 0.5;
      leaderAnchors.sort((a, b) => a.meta.id - b.meta.id);

      leaderAnchors.forEach((item, i) => {
        const targetY = startY + (i / 4) * totalSpan;
        const elbowX = Math.min(labelX - 18, item.anchor.sx + 24);
        const color = item.isActive ? item.meta.accent : 'rgba(130, 136, 156, 0.36)';

        ctx.save();
        ctx.strokeStyle = color;
        ctx.lineWidth = item.isActive ? 1.25 : 0.85;
        ctx.beginPath();
        ctx.moveTo(item.anchor.sx + 3, item.anchor.sy);
        ctx.lineTo(elbowX, targetY);
        ctx.lineTo(labelX - 8, targetY);
        ctx.stroke();

        ctx.fillStyle = color;
        ctx.beginPath();
        ctx.arc(item.anchor.sx + 3, item.anchor.sy, item.isActive ? 2.8 : 2.0, 0, Math.PI * 2);
        ctx.fill();

        ctx.fillStyle = item.isActive ? '#1a1d26' : 'rgba(15, 16, 20, 0.85)';
        ctx.strokeStyle = color;
        ctx.lineWidth = 1;
        ctx.fillRect(labelX - 6, targetY - 11, 84, 22);
        ctx.strokeRect(labelX - 6, targetY - 11, 84, 22);

        ctx.font = '400 10px "JetBrains Mono", ui-monospace, monospace';
        ctx.fillStyle = item.isActive ? item.meta.accent : PALETTE.inkDim;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText(item.meta.tag, labelX + 4, targetY + 0.5);
        ctx.restore();
      });
    }

    // 5. Left-margin dynamic architectural dimension line (|<--- ΔZ 240mm --->|)
    if (showDim && width > 640) {
      const dimX = Math.max(26, cam.cx - slabR * (cam.fov / cam.dist) * 1.62);
      const topScreen = projectPoint(0, topY, 0, cam).sy;
      const botScreen = projectPoint(0, botY, 0, cam).sy;
      const y1 = Math.max(76, Math.min(height - 90, topScreen));
      const y2 = Math.max(y1 + 24, Math.min(height - 56, botScreen));

      ctx.save();
      ctx.strokeStyle = 'rgba(207, 165, 114, 0.55)';
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(dimX, y1);
      ctx.lineTo(dimX, y2);
      ctx.moveTo(dimX - 7, y1);
      ctx.lineTo(dimX + 7, y1);
      ctx.moveTo(dimX - 7, y2);
      ctx.lineTo(dimX + 7, y2);
      ctx.moveTo(dimX - 5, y1 + 5);
      ctx.lineTo(dimX + 5, y1 - 5);
      ctx.moveTo(dimX - 5, y2 + 5);
      ctx.lineTo(dimX + 5, y2 - 5);
      ctx.stroke();

      ctx.font = '400 9.5px "JetBrains Mono", ui-monospace, monospace';
      ctx.fillStyle = PALETTE.brass;
      ctx.textAlign = 'left';
      ctx.fillText(`${(explode * 240).toFixed(0)}mm`, dimX + 10, (y1 + y2) * 0.5 + 3);
      ctx.restore();
    }

    // 6. Live drafting T-square crosshair (drawn directly on canvas — zero DOM cost!)
    if (crosshair) {
      ctx.save();
      ctx.strokeStyle = 'rgba(207, 165, 114, 0.22)';
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      ctx.moveTo(0, crosshair.y + 0.5);
      ctx.lineTo(width, crosshair.y + 0.5);
      ctx.moveTo(crosshair.x + 0.5, 0);
      ctx.lineTo(crosshair.x + 0.5, height);
      ctx.stroke();

      ctx.setLineDash([]);
      ctx.font = '400 9.5px "JetBrains Mono", ui-monospace, monospace';
      ctx.fillStyle = PALETTE.inkDim;
      ctx.textAlign = 'right';
      ctx.fillText(
        `X:${String(Math.round(crosshair.x)).padStart(3, '0')} Y:${String(Math.round(crosshair.y)).padStart(3, '0')}`,
        width - 14,
        22,
      );
      ctx.restore();
    }

    ctx.restore();
  }
}
