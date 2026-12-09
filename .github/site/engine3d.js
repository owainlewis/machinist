// Bespoke 120fps Retina 3D architectural drafting & exploded-assembly renderer.
// Zero external dependencies, true 3D directional studio shading, 3 physical drafting stocks
// (Obsidian, Vellum, Cyanotype), ground contact shadow, protractor compass ring, meshing
// twin horology gears, vermilion section-cut plane arrows, and interactive 3D hit-testing.

export const THEMES = {
  obsidian: {
    ink: '#f0f1f5',
    inkMid: '#a6aab8',
    inkDim: '#64697a',
    grid: 'rgba(255, 255, 255, 0.028)',
    brass: '#d8b07b',
    brassSoft: 'rgba(216, 176, 123, 0.36)',
    brassFaint: 'rgba(216, 176, 123, 0.16)',
    signal: '#a689f5',
    signalSoft: 'rgba(166, 137, 245, 0.42)',
    indigo: '#b8c0cf',
    indigoDeep: '#7f8799',
    indigoSoft: 'rgba(184, 192, 207, 0.28)',
    emerald: '#4cc38a',
    emeraldSoft: 'rgba(76, 195, 138, 0.36)',
    violet: '#d8b07b',
    slabTop: '#1a1c22',
    slabTopActive: '#23262e',
    slabBlue: '#1f1d1a',
    slabBlueActive: '#28241e',
    slabGreen: '#131d19',
    slabGreenActive: '#182822',
    sideLit: [40, 42, 48],
    sideDark: [14, 15, 19],
    subTop: '#1e2027',
    subTopBlue: '#24221e',
    subTopGreen: '#132a21',
    hatchNeutral: 'rgba(237, 238, 242, 0.19)',
    hatchBlue: 'rgba(216, 176, 123, 0.28)',
    hatchGreen: 'rgba(76, 195, 138, 0.30)',
    innerHairline: 'rgba(237, 238, 242, 0.13)',
    unlitStroke: 'rgba(146, 148, 158, 0.46)',
    datumStroke: 'rgba(237, 238, 242, 0.14)',
    datumHatch: 'rgba(255, 255, 255, 0.02)',
    shadowFill: 'rgba(6, 7, 10, 0.42)',
    shadowHatch: 'rgba(216, 176, 123, 0.12)',
    leaderBg: 'rgba(14, 16, 21, 0.88)',
    leaderBgActive: '#1d1f26',
    barBase: [240, 241, 245],
    crosshair: 'rgba(166, 137, 245, 0.30)',
  },
  vellum: {
    ink: '#14161d',
    inkMid: '#4c505d',
    inkDim: '#787468',
    grid: 'rgba(20, 22, 29, 0.055)',
    brass: '#9e6b32',
    brassSoft: 'rgba(158, 107, 50, 0.36)',
    brassFaint: 'rgba(158, 107, 50, 0.16)',
    signal: '#533399',
    signalSoft: 'rgba(83, 51, 153, 0.36)',
    indigo: '#4a4f5c',
    indigoDeep: '#6c707d',
    indigoSoft: 'rgba(74, 79, 92, 0.26)',
    emerald: '#1d7a4f',
    emeraldSoft: 'rgba(29, 122, 79, 0.28)',
    violet: '#9e6b32',
    slabTop: '#faf6ee',
    slabTopActive: '#ffffff',
    slabBlue: '#f4ece0',
    slabBlueActive: '#efe3d1',
    slabGreen: '#eaf4ee',
    slabGreenActive: '#ddf0e5',
    sideLit: [236, 229, 214],
    sideDark: [204, 194, 176],
    subTop: '#f3ede0',
    subTopBlue: '#ece3d3',
    subTopGreen: '#ddf0e5',
    hatchNeutral: 'rgba(20, 22, 29, 0.18)',
    hatchBlue: 'rgba(158, 107, 50, 0.26)',
    hatchGreen: 'rgba(29, 122, 79, 0.25)',
    innerHairline: 'rgba(20, 22, 29, 0.14)',
    unlitStroke: 'rgba(62, 60, 54, 0.56)',
    datumStroke: 'rgba(20, 22, 29, 0.22)',
    datumHatch: 'rgba(20, 22, 29, 0.04)',
    shadowFill: 'rgba(84, 72, 54, 0.10)',
    shadowHatch: 'rgba(20, 22, 29, 0.10)',
    leaderBg: 'rgba(249, 246, 239, 0.94)',
    leaderBgActive: '#ffffff',
    barBase: [24, 27, 36],
    crosshair: 'rgba(83, 51, 153, 0.30)',
  },
  cyanotype: {
    ink: '#f2f7ff',
    inkMid: '#b2caee',
    inkDim: '#789bd1',
    grid: 'rgba(242, 247, 255, 0.075)',
    brass: '#f0ca86',
    brassSoft: 'rgba(240, 202, 134, 0.40)',
    brassFaint: 'rgba(240, 202, 134, 0.18)',
    signal: '#c7b4ff',
    signalSoft: 'rgba(199, 180, 255, 0.44)',
    indigo: '#8cc6ff',
    indigoDeep: '#5da4f5',
    indigoSoft: 'rgba(140, 198, 255, 0.36)',
    emerald: '#5ce0a3',
    emeraldSoft: 'rgba(92, 224, 163, 0.36)',
    violet: '#c7b5ff',
    slabTop: '#122e5c',
    slabTopActive: '#183b75',
    slabBlue: '#163870',
    slabBlueActive: '#1d478c',
    slabGreen: '#103554',
    slabGreenActive: '#144469',
    sideLit: [28, 66, 128],
    sideDark: [10, 27, 58],
    subTop: '#153466',
    subTopBlue: '#1b4280',
    subTopGreen: '#123e5e',
    hatchNeutral: 'rgba(242, 247, 255, 0.24)',
    hatchBlue: 'rgba(140, 198, 255, 0.36)',
    hatchGreen: 'rgba(92, 224, 163, 0.32)',
    innerHairline: 'rgba(242, 247, 255, 0.20)',
    unlitStroke: 'rgba(164, 198, 242, 0.56)',
    datumStroke: 'rgba(242, 247, 255, 0.24)',
    datumHatch: 'rgba(242, 247, 255, 0.04)',
    shadowFill: 'rgba(4, 14, 34, 0.42)',
    shadowHatch: 'rgba(140, 198, 255, 0.16)',
    leaderBg: 'rgba(9, 26, 54, 0.90)',
    leaderBgActive: '#17376b',
    barBase: [242, 247, 255],
    crosshair: 'rgba(199, 180, 255, 0.34)',
  },
};

export function themePalette(name) {
  return THEMES[name] || THEMES.obsidian;
}

const LAYER_DEFS = [
  { id: 1, tag: '01 INT', name: 'INTAKE MANIFOLD', elev: '+160mm', accentKey: 'signal', topKey: 'slabTop', topActiveKey: 'slabTopActive' },
  { id: 2, tag: '02 CTL', name: 'CONTROL PLANE', elev: '+080mm', accentKey: 'indigo', topKey: 'slabTop', topActiveKey: 'slabTopActive' },
  { id: 3, tag: '03 GIT', name: 'BLUEPRINT DECK', elev: '000mm', accentKey: 'indigo', topKey: 'slabBlue', topActiveKey: 'slabBlueActive' },
  { id: 4, tag: '04 RUN', name: 'RUNNER BAY', elev: '-080mm', accentKey: 'brass', topKey: 'slabTop', topActiveKey: 'slabTopActive' },
  { id: 5, tag: '05 SHP', name: 'SHIPPING GATE', elev: '-160mm', accentKey: 'emerald', topKey: 'slabGreen', topActiveKey: 'slabGreenActive' },
];

// Directional studio key light vector (normalized)
const LIGHT_X = -0.52;
const LIGHT_Z = 0.62;

function mixRgb(a, b, t) {
  const k = Math.min(1, Math.max(0, t));
  const r = Math.round(a[0] + (b[0] - a[0]) * k);
  const g = Math.round(a[1] + (b[1] - a[1]) * k);
  const bl = Math.round(a[2] + (b[2] - a[2]) * k);
  return `rgb(${r}, ${g}, ${bl})`;
}

// Compute directional architectural shading for a vertical face normal (nx, nz) rotated by camera yaw.
function shadeVerticalFace(nx, nz, camYaw, pal) {
  const cy = Math.cos(camYaw);
  const sy = Math.sin(camYaw);
  const rnx = nx * cy - nz * sy;
  const rnz = nx * sy + nz * cy;
  const dot = rnx * LIGHT_X + rnz * LIGHT_Z;
  const t = 0.5 + dot * 0.5;
  return mixRgb(pal.sideDark, pal.sideLit, t);
}

export function projectPoint(x, y, z, cam) {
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

function drawBox3D(ctx, cam, pal, { cx, cy, cz, w, h, d, topFill, stroke, hatch, lineWidth = 1, overhang = 0 }) {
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

  const sideDefs = [
    { pts: [t[0], t[1], b[1], b[0]], nx: 0, nz: -1 },
    { pts: [t[1], t[2], b[2], b[1]], nx: 1, nz: 0 },
    { pts: [t[2], t[3], b[3], b[2]], nx: 0, nz: 1 },
    { pts: [t[3], t[0], b[0], b[3]], nx: -1, nz: 0 },
  ];

  const faces = [];
  for (const s of sideDefs) {
    const cross = (s.pts[1].sx - s.pts[0].sx) * (s.pts[2].sy - s.pts[0].sy) - (s.pts[1].sy - s.pts[0].sy) * (s.pts[2].sx - s.pts[0].sx);
    if (cross < 0) {
      const avgDepth = (s.pts[0].depth + s.pts[1].depth + s.pts[2].depth + s.pts[3].depth) * 0.25;
      faces.push({
        pts: s.pts,
        fill: shadeVerticalFace(s.nx, s.nz, cam.yaw, pal),
        hatch,
        depth: avgDepth,
      });
    }
  }

  faces.sort((a, c) => a.depth - c.depth);
  for (const f of faces) {
    drawPoly(ctx, f.pts, { fill: f.fill, stroke, lineWidth: lineWidth * 0.84, hatch: f.hatch, hatchSpacing: 5 });
  }

  drawPoly(ctx, t, { fill: topFill, stroke, lineWidth, overhang });
  return { top: t, bot: b };
}

function drawOctaSlab(ctx, cam, pal, { cy, r, chamfer, h, topFill, stroke, hatch, lineWidth = 1.15, overhang = 3 }) {
  const c = r - chamfer;
  const ring = [
    [-c, -r], [c, -r], [r, -c], [r, c],
    [c, r], [-c, r], [-r, c], [-r, -c],
  ];
  const yTop = cy + h / 2;
  const yBot = cy - h / 2;
  const top = ring.map(([x, z]) => projectPoint(x, yTop, z, cam));
  const bot = ring.map(([x, z]) => projectPoint(x, yBot, z, cam));

  const sides = [];
  for (let i = 0; i < ring.length; i += 1) {
    const j = (i + 1) % ring.length;
    const pts = [top[i], top[j], bot[j], bot[i]];
    const cross = (pts[1].sx - pts[0].sx) * (pts[2].sy - pts[0].sy) - (pts[1].sy - pts[0].sy) * (pts[2].sx - pts[0].sx);
    if (cross < 0) {
      const ex = ring[j][0] - ring[i][0];
      const ez = ring[j][1] - ring[i][1];
      const len = Math.hypot(ex, ez) || 1;
      const nx = ez / len;
      const nz = -ex / len;
      const depth = (pts[0].depth + pts[1].depth + pts[2].depth + pts[3].depth) * 0.25;
      sides.push({ pts, depth, shade: shadeVerticalFace(nx, nz, cam.yaw, pal) });
    }
  }
  sides.sort((a, b) => a.depth - b.depth);
  for (const s of sides) {
    drawPoly(ctx, s.pts, { fill: s.shade, stroke, lineWidth: lineWidth * 0.82, hatch, hatchSpacing: 5.5 });
  }

  drawPoly(ctx, top, { fill: topFill, stroke, lineWidth, overhang });

  const inner = ring.map(([x, z]) => projectPoint(x * 0.91, yTop + 0.5, z * 0.91, cam));
  drawPoly(ctx, inner, { stroke: pal.innerHairline, lineWidth: 0.75 });

  // 4 corner bore registration rings
  const bore = r * 0.78;
  const bores = [[-bore, -bore], [bore, -bore], [bore, bore], [-bore, bore]];
  for (const [bx, bz] of bores) {
    const p = projectPoint(bx, yTop + 0.6, bz, cam);
    ctx.save();
    ctx.strokeStyle = pal.brass;
    ctx.globalAlpha = 0.82;
    ctx.lineWidth = 0.95;
    ctx.beginPath();
    ctx.ellipse(p.sx, p.sy, 4.2 * p.scale, Math.max(1.4, 4.2 * p.scale * Math.abs(Math.sin(cam.pitch))), 0, 0, Math.PI * 2);
    ctx.stroke();
    ctx.restore();
  }

  return { top, bot, yTop, yBot };
}

function drawDraftGear(ctx, cam, pal, { cx = 0, cy, cz = 0, radius, teeth = 24, angle = 0, color, lineWidth = 0.9, innerRing = true }) {
  ctx.save();
  ctx.strokeStyle = color;
  ctx.lineWidth = lineWidth;
  if (teeth > 0) {
    ctx.beginPath();
    const steps = teeth * 2;
    const toothDepth = Math.min(4.6, radius * 0.14);
    for (let i = 0; i <= steps; i += 1) {
      const a = angle + (i / steps) * Math.PI * 2;
      const rad = i % 2 === 0 ? radius : radius - toothDepth;
      const p = projectPoint(cx + Math.cos(a) * rad, cy, cz + Math.sin(a) * rad, cam);
      if (i === 0) ctx.moveTo(p.sx, p.sy);
      else ctx.lineTo(p.sx, p.sy);
    }
    ctx.closePath();
    ctx.stroke();
  } else {
    ctx.beginPath();
    for (let i = 0; i <= 60; i += 1) {
      const a = (i / 60) * Math.PI * 2;
      const p = projectPoint(cx + Math.cos(a) * radius, cy, cz + Math.sin(a) * radius, cam);
      if (i === 0) ctx.moveTo(p.sx, p.sy);
      else ctx.lineTo(p.sx, p.sy);
    }
    ctx.closePath();
    ctx.setLineDash([8, 6]);
    ctx.stroke();
  }

  if (innerRing && radius > 16) {
    ctx.beginPath();
    for (let i = 0; i <= 36; i += 1) {
      const a = (i / 36) * Math.PI * 2;
      const p = projectPoint(cx + Math.cos(a) * (radius - 10), cy, cz + Math.sin(a) * (radius - 10), cam);
      if (i === 0) ctx.moveTo(p.sx, p.sy);
      else ctx.lineTo(p.sx, p.sy);
    }
    ctx.closePath();
    ctx.strokeStyle = pal.brassFaint;
    ctx.setLineDash([4, 4]);
    ctx.stroke();
  }
  ctx.restore();
}

// 3D Protractor compass degree ticks on the datum floor (batched into 2 paths for 120fps)
function drawDatumCompass(ctx, cam, pal, datumY, radius, compact) {
  ctx.save();
  // Minor & mid ticks in one single path
  ctx.strokeStyle = pal.brassSoft;
  ctx.lineWidth = 0.75;
  ctx.beginPath();
  for (let deg = 0; deg < 360; deg += 15) {
    if (deg % 90 === 0) continue;
    const a = (deg * Math.PI) / 180;
    const isMid = deg % 45 === 0;
    const r0 = radius - (isMid ? 6 : 3.5);
    const r1 = radius + 3;
    const p0 = projectPoint(Math.cos(a) * r0, datumY, Math.sin(a) * r0, cam);
    const p1 = projectPoint(Math.cos(a) * r1, datumY, Math.sin(a) * r1, cam);
    ctx.moveTo(p0.sx, p0.sy);
    ctx.lineTo(p1.sx, p1.sy);
  }
  ctx.stroke();

  // 4 Major cardinal ticks in one single path
  ctx.strokeStyle = pal.signal;
  ctx.lineWidth = 1.15;
  ctx.beginPath();
  for (let deg = 0; deg < 360; deg += 90) {
    const a = (deg * Math.PI) / 180;
    const p0 = projectPoint(Math.cos(a) * (radius - 10), datumY, Math.sin(a) * (radius - 10), cam);
    const p1 = projectPoint(Math.cos(a) * (radius + 7), datumY, Math.sin(a) * (radius + 7), cam);
    ctx.moveTo(p0.sx, p0.sy);
    ctx.lineTo(p1.sx, p1.sy);
  }
  ctx.stroke();

  if (!compact) {
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    for (let deg = 0; deg < 360; deg += 90) {
      const a = (deg * Math.PI) / 180;
      const lp = projectPoint(Math.cos(a) * (radius + 20), datumY, Math.sin(a) * (radius + 20), cam);
      ctx.font = `400 ${Math.max(7, 7.6 * lp.scale).toFixed(1)}px "JetBrains Mono", ui-monospace, monospace`;
      ctx.fillStyle = deg === 0 ? pal.signal : pal.inkDim;
      ctx.fillText(`${String(deg).padStart(3, '0')}°`, lp.sx, lp.sy);
    }
  }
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

// Signature vermilion architectural section-cut arrows (A ->  <- A) framing the active plate
function drawSectionCutArrows(ctx, cam, pal, y, r) {
  const span = r + 22;
  const leftOut = projectPoint(-span - 16, y, 0, cam);
  const leftIn = projectPoint(-span + 4, y, 0, cam);
  const rightOut = projectPoint(span + 16, y, 0, cam);
  const rightIn = projectPoint(span - 4, y, 0, cam);

  draftLine(ctx, leftOut, leftIn, pal.signal, 1.5);
  draftLine(ctx, rightOut, rightIn, pal.signal, 1.5);

  const drawHead = (tip, tail, label) => {
    const dx = tip.sx - tail.sx;
    const dy = tip.sy - tail.sy;
    const len = Math.hypot(dx, dy) || 1;
    const ux = dx / len;
    const uy = dy / len;
    const px = -uy;
    const py = ux;
    ctx.save();
    ctx.fillStyle = pal.signal;
    ctx.beginPath();
    ctx.moveTo(tip.sx, tip.sy);
    ctx.lineTo(tip.sx - ux * 7 + px * 3.5, tip.sy - uy * 7 + py * 3.5);
    ctx.lineTo(tip.sx - ux * 7 - px * 3.5, tip.sy - uy * 7 - py * 3.5);
    ctx.closePath();
    ctx.fill();

    ctx.font = '500 9px "JetBrains Mono", ui-monospace, monospace';
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.fillText(label, tail.sx - ux * 8, tail.sy - uy * 8);
    ctx.restore();
  };

  drawHead(leftIn, leftOut, 'A');
  drawHead(rightIn, rightOut, 'A');
}

function drawLayerDetail(ctx, cam, pal, layerId, yTop, { explode, isFocused, time, compact }) {
  const lift = isFocused ? 1 : explode * 0.35;

  if (layerId === 5) {
    // PLATE 05: SHIPPING GATE — Animated micrometer caliper jaws + emerald MERGED PR ingot + vermilion gauge tick
    const jawOffset = 22 + Math.sin(time * 1.45) * 4.5 * (isFocused ? 1 : 0.35);
    drawBox3D(ctx, cam, pal, {
      cx: -jawOffset - 14, cy: yTop + 6, cz: 0, w: 14, h: 12, d: 64,
      topFill: pal.subTopGreen, stroke: pal.emerald, hatch: pal.emeraldSoft, lineWidth: 0.95,
    });
    drawBox3D(ctx, cam, pal, {
      cx: jawOffset + 14, cy: yTop + 6, cz: 0, w: 14, h: 12, d: 64,
      topFill: pal.subTopGreen, stroke: pal.emerald, hatch: pal.emeraldSoft, lineWidth: 0.95,
    });
    // Fine vernier scale ticks along caliper beam
    for (let tx = -64; tx <= 64; tx += 16) {
      draftLine(
        ctx,
        projectPoint(tx, yTop + 1, -40, cam),
        projectPoint(tx, yTop + 1, -48, cam),
        tx === 0 ? pal.signal : pal.emeraldSoft,
        tx === 0 ? 1.4 : 0.85,
      );
    }
    drawBox3D(ctx, cam, pal, {
      cx: 0, cy: yTop + 7 + lift * 6, cz: 0, w: 36, h: 14, d: 36,
      topFill: pal.subTopGreen, stroke: pal.emerald, hatch: pal.emeraldSoft, lineWidth: 1.2,
    });
    draftLine(ctx, projectPoint(-78, yTop + 1, 0, cam), projectPoint(78, yTop + 1, 0, cam), pal.emeraldSoft, 0.95, 0, [6, 4]);
    if (!compact) {
      drawWorldLabel(ctx, cam, 0, yTop + 15 + lift * 6, 0, 'MERGED', pal.emerald, 8.5);
      drawWorldLabel(ctx, cam, 0, yTop + 2, 66, 'CI 4/4 · RISK: LOW', pal.emerald, 7.5);
    }
    return;
  }

  if (layerId === 4) {
    // PLATE 04: RUNNER BAY — Counter-rotating gVisor octagonal shield ring + 4 pop-up harness collet blocks
    drawDraftGear(ctx, cam, pal, {
      cy: yTop + 1.2,
      radius: 76,
      teeth: 0,
      angle: -time * 0.14,
      color: pal.brassSoft,
      lineWidth: 0.9,
      innerRing: false,
    });
    const collets = [
      { x: -34, z: -32, label: 'CLAUDE', color: pal.signal, pop: 18 },
      { x: 34, z: -32, label: 'CODEX', color: pal.indigo, pop: 24 },
      { x: -34, z: 32, label: 'AGY', color: pal.emerald, pop: 20 },
      { x: 34, z: 32, label: 'PI', color: pal.violet, pop: 15 },
    ];
    const sorted = collets
      .map((c) => ({ ...c, depth: projectPoint(c.x, yTop, c.z, cam).depth }))
      .sort((a, b) => a.depth - b.depth);

    for (const c of sorted) {
      const popY = yTop + 6 + lift * c.pop;
      if (lift > 0.12) {
        draftLine(ctx, projectPoint(c.x, yTop + 1, c.z, cam), projectPoint(c.x, popY - 6, c.z, cam), c.color, 0.9, 0, [3, 3]);
      }
      drawBox3D(ctx, cam, pal, {
        cx: c.x, cy: popY, cz: c.z, w: 42, h: 12, d: 38,
        topFill: pal.subTop, stroke: c.color, hatch: pal.hatchNeutral, lineWidth: 1.05,
      });
      if (!compact) {
        drawWorldLabel(ctx, cam, c.x, popY + 7, c.z, c.label, pal.ink, 7.5);
      }
    }
    return;
  }

  if (layerId === 3) {
    // PLATE 03: BLUEPRINT DECK — Drafting grid + 5 pipeline step pylons + sweeping vermilion laser carriage
    for (let g = -66; g <= 66; g += 22) {
      draftLine(ctx, projectPoint(g, yTop + 0.6, -66, cam), projectPoint(g, yTop + 0.6, 66, cam), pal.indigoSoft, 0.65);
      draftLine(ctx, projectPoint(-66, yTop + 0.6, g, cam), projectPoint(66, yTop + 0.6, g, cam), pal.indigoSoft, 0.65);
    }
    const steps = [
      { x: -64, label: 'CHK', color: pal.indigo },
      { x: -32, label: 'IMP', color: pal.indigo },
      { x: 0, label: 'PUB', color: pal.signal },
      { x: 32, label: 'GATE', color: pal.brass },
      { x: 64, label: 'MRG', color: pal.emerald },
    ];
    draftLine(ctx, projectPoint(-72, yTop + 5, 0, cam), projectPoint(72, yTop + 5, 0, cam), pal.indigo, 1.35);

    const pulseX = -64 + ((time * 32) % 128);
    const pulseP = projectPoint(pulseX, yTop + 6, 0, cam);
    ctx.save();
    ctx.strokeStyle = pal.signal;
    ctx.lineWidth = 1.1;
    ctx.beginPath();
    ctx.arc(pulseP.sx, pulseP.sy, 6.2 * pulseP.scale, 0, Math.PI * 2);
    ctx.stroke();
    ctx.fillStyle = pal.signal;
    ctx.beginPath();
    ctx.arc(pulseP.sx, pulseP.sy, 3.0 * pulseP.scale, 0, Math.PI * 2);
    ctx.fill();
    ctx.restore();

    const sortedSteps = steps
      .map((s) => ({ ...s, depth: projectPoint(s.x, yTop, 0, cam).depth }))
      .sort((a, b) => a.depth - b.depth);

    for (const s of sortedSteps) {
      const nearPulse = Math.abs(pulseX - s.x) < 11;
      const h = 10 + lift * 8 + (nearPulse ? 3.5 : 0);
      drawBox3D(ctx, cam, pal, {
        cx: s.x, cy: yTop + h / 2, cz: 0, w: 16, h, d: 16,
        topFill: pal.subTopBlue, stroke: nearPulse ? pal.signal : s.color, hatch: pal.indigoSoft, lineWidth: nearPulse ? 1.35 : 0.95,
      });
      if (!compact) {
        drawWorldLabel(ctx, cam, s.x, yTop + 2, 26, s.label, nearPulse ? pal.signal : s.color, 7);
      }
    }
    return;
  }

  if (layerId === 2) {
    // PLATE 02: CONTROL PLANE — Twin meshing counter-rotating horology gears + raised MCH-CP Go binary die
    drawDraftGear(ctx, cam, pal, {
      cx: -8, cy: yTop + 1.2, cz: 4,
      radius: 58, teeth: 28, angle: time * 0.24,
      color: pal.indigoSoft, lineWidth: 1.0,
    });
    // Meshing 14-tooth brass pinion gear turning at exact -2x ratio!
    drawDraftGear(ctx, cam, pal, {
      cx: 48, cy: yTop + 1.4, cz: -46,
      radius: 26, teeth: 14, angle: -time * 0.48 + 0.12,
      color: pal.brass, lineWidth: 0.95, innerRing: false,
    });
    const dirs = [[-1, 0], [1, 0], [0, -1], [0, 1]];
    for (const [dx, dz] of dirs) {
      draftLine(ctx, projectPoint(dx * 28, yTop + 1.5, dz * 28, cam), projectPoint(dx * 74, yTop + 1.5, dz * 74, cam), pal.indigoDeep, 1.15);
    }
    const dieY = yTop + 9 + lift * 16;
    if (lift > 0.15) {
      draftLine(ctx, projectPoint(0, yTop + 1, 0, cam), projectPoint(0, dieY - 9, 0, cam), pal.indigo, 1, 0, [3, 3]);
    }
    drawBox3D(ctx, cam, pal, {
      cx: 0, cy: dieY, cz: 0, w: 54, h: 16, d: 54,
      topFill: pal.subTopBlue,
      stroke: isFocused ? pal.signal : pal.indigo,
      hatch: pal.indigoSoft, lineWidth: 1.2, overhang: 2,
    });
    if (!compact) {
      drawWorldLabel(ctx, cam, 0, dieY + 9, 0, 'MCH-CP', pal.ink, 8.5);
    }
    return;
  }

  if (layerId === 1) {
    // PLATE 01: INTAKE MANIFOLD — 4 brass intake blocks with animated converging ticket pulses + milled 3-bar emblem
    const ports = [
      { x: -54, z: -56, label: 'GH' },
      { x: -18, z: -56, label: 'LIN' },
      { x: 18, z: -56, label: 'CRON' },
      { x: 54, z: -56, label: 'MCP' },
    ];
    ports.forEach((pt, idx) => {
      const startPt = projectPoint(pt.x, yTop + 1.5, pt.z + 10, cam);
      const endPt = projectPoint(pt.x * 0.35, yTop + 1.5, -16, cam);
      draftLine(ctx, startPt, endPt, pal.brassSoft, 1.05);

      // Animated incoming ticket bead sliding into manifold
      const phase = (time * 0.55 + idx * 0.25) % 1;
      const bx = pt.x + (pt.x * 0.35 - pt.x) * phase;
      const bz = (pt.z + 10) + (-16 - (pt.z + 10)) * phase;
      const bp = projectPoint(bx, yTop + 2.2, bz, cam);
      ctx.save();
      ctx.fillStyle = idx === 0 ? pal.signal : pal.brass;
      ctx.beginPath();
      ctx.arc(bp.sx, bp.sy, 2.3 * bp.scale, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();

      drawBox3D(ctx, cam, pal, {
        cx: pt.x, cy: yTop + 5, cz: pt.z, w: 24, h: 10, d: 18,
        topFill: pal.subTop, stroke: pal.brass, hatch: pal.brassFaint, lineWidth: 0.92,
      });
      if (!compact) drawWorldLabel(ctx, cam, pt.x, yTop + 11, pt.z, pt.label, pal.inkMid, 6.8);
    });

    // Raised 3D Machinist stacked-runs emblem milled onto the crown
    const [br, bg, bb] = pal.barBase;
    const bars = [
      { x: -14, z: -8, opacity: 0.38 },
      { x: 0, z: 14, opacity: 0.70 },
      { x: 14, z: 36, opacity: 1.0 },
    ];
    for (const bar of bars) {
      const barY = yTop + 4.5 + lift * 5;
      drawBox3D(ctx, cam, pal, {
        cx: bar.x, cy: barY, cz: bar.z, w: 54, h: 7, d: 11,
        topFill: `rgba(${br}, ${bg}, ${bb}, ${bar.opacity})`,
        stroke: `rgba(${br}, ${bg}, ${bb}, ${Math.min(1, bar.opacity + 0.16)})`,
        lineWidth: 0.85,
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
    hoveredLayer = 0,
    yaw = -0.66,
    pitch = 0.56,
    time = 0,
    crosshair = null,
    centerX = 0.5,
    centerY = 0.5,
    zoom = 1,
    opacity = 1,
    theme = 'obsidian',
    showLeaders = this.showLeaders,
    showDim = !this.compact,
    showGrid = false,
  }) {
    if (!this.width || !this.height) this.resize();
    const { ctx, width, height, dpr } = this;
    const pal = themePalette(theme);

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
      ctx.strokeStyle = pal.grid;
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

    // 1. Architectural Datum Plane + Protractor Compass + Ground Contact Shadow
    const bottomY = -(42 + explode * 116);
    const datumY = bottomY - 26;
    drawDraftGear(ctx, cam, pal, {
      cy: datumY,
      radius: slabR * 1.50,
      teeth: 0,
      angle: 0,
      color: pal.brassSoft,
      innerRing: true,
    });
    drawDatumCompass(ctx, cam, pal, datumY, slabR * 1.50, this.compact);

    const dR = slabR * 1.18;
    const datumPts = [
      projectPoint(-dR, datumY, -dR, cam),
      projectPoint(dR, datumY, -dR, cam),
      projectPoint(dR, datumY, dR, cam),
      projectPoint(-dR, datumY, dR, cam),
    ];
    drawPoly(ctx, datumPts, { stroke: pal.datumStroke, hatch: pal.datumHatch, hatchSpacing: 10, lineWidth: 0.9 });

    // Cross-hatched ground contact cast shadow directly under the 5-plate stack
    const shadowScale = 0.96 + explode * 0.14;
    const sr = slabR * shadowScale;
    const sc = sr - chamfer * shadowScale;
    const shadowPts = [
      [-sc, -sr], [sc, -sr], [sr, -sc], [sr, sc],
      [sc, sr], [-sc, sr], [-sr, sc], [-sr, -sc],
    ].map(([x, z]) => projectPoint(x + 6, datumY + 0.5, z + 6, cam));
    ctx.save();
    ctx.globalAlpha = opacity * (0.85 - explode * 0.35);
    drawPoly(ctx, shadowPts, { fill: pal.shadowFill, hatch: pal.shadowHatch, hatchSpacing: 6 });
    ctx.restore();

    if (!this.compact) {
      drawWorldLabel(ctx, cam, -dR + 50, datumY + 1, dR - 10, 'DATUM 00.00', pal.inkDim, 7.5);
    }

    // Compute exact vertical Y positions for plates 1..5
    const lockedY = [34, 17, 0, -17, -34];
    const explodedY = this.compact ? [96, 48, 0, -48, -96] : [132, 66, 0, -66, -132];
    const plateY = LAYER_DEFS.map((meta, idx) => {
      const base = lockedY[idx] + (explodedY[idx] - lockedY[idx]) * explode;
      const isFocused = !this.compact && progress > 0.06 && activeStage === meta.id;
      const isHovered = hoveredLayer === meta.id;
      return base + (isFocused ? 5 : 0) + (isHovered ? 4 : 0);
    });

    // 2. Vertical dashed brass projection lines through 4 bores + cascading vertical signal pulses
    const bore = slabR * 0.78;
    const boreCorners = [[-bore, -bore], [bore, -bore], [bore, bore], [-bore, bore]];
    const topY = plateY[0];
    const botY = plateY[4];

    if (explode > 0.03) {
      const alpha = Math.min(0.78, explode * 0.88);
      ctx.save();
      ctx.globalAlpha = opacity * alpha;
      for (const [bx, bz] of boreCorners) {
        draftLine(
          ctx,
          projectPoint(bx, botY - 8, bz, cam),
          projectPoint(bx, topY + 14, bz, cam),
          pal.brass, 0.9, 0, [4, 4],
        );
      }

      // Central vertical fiber data bus + flowing signal packets from Intake down to Shipping Gate
      draftLine(
        ctx,
        projectPoint(0, botY, 0, cam),
        projectPoint(0, topY, 0, cam),
        pal.indigo, 1.1, 0, [2, 4],
      );
      for (let i = 0; i < 3; i += 1) {
        const phase = (time * 0.44 + i / 3) % 1;
        const py = topY - phase * (topY - botY);
        const pp = projectPoint(0, py, 0, cam);
        ctx.fillStyle = phase > 0.75 ? pal.emerald : phase > 0.35 ? pal.indigo : pal.signal;
        ctx.beginPath();
        ctx.arc(pp.sx, pp.sy, 3.0 * pp.scale, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.restore();
    }

    // 3. Draw plates from bottom (5) to top (1) for mathematically flawless painter's occlusion
    this.layerHitBoxes = [];
    const leaderAnchors = [];

    for (let idx = 4; idx >= 0; idx -= 1) {
      const meta = LAYER_DEFS[idx];
      const y = plateY[idx];
      const highlightAll = !this.compact && activeStage === 6 && progress > 0.7;
      const isHovered = hoveredLayer === meta.id;
      const isFocused = !this.compact && progress > 0.06 && activeStage === meta.id;
      const isLit = this.compact || isFocused || isHovered || highlightAll || progress <= 0.06;
      const isPlanView = cam.pitch > 1.05;
      const isAboveFocused = !this.compact && activeStage >= 1 && activeStage <= 5 && meta.id < activeStage && !isHovered;

      ctx.save();
      if (!isLit) {
        ctx.globalAlpha = opacity * (isPlanView && isAboveFocused ? 0.14 : isAboveFocused ? 0.38 : 0.62);
      }

      const accent = pal[meta.accentKey];
      const strokeColor = isHovered
        ? pal.signal
        : (isFocused || highlightAll)
          ? accent
          : this.compact && meta.id === 1
            ? pal.signal
            : pal.unlitStroke;

      const hatchColor = meta.id === 3
        ? pal.hatchBlue
        : meta.id === 5
          ? pal.hatchGreen
          : pal.hatchNeutral;

      const slab = drawOctaSlab(ctx, cam, pal, {
        cy: y,
        r: slabR,
        chamfer,
        h: slabH,
        topFill: (isFocused || isHovered || highlightAll) ? pal[meta.topActiveKey] : pal[meta.topKey],
        stroke: strokeColor,
        hatch: hatchColor,
        lineWidth: (isFocused || isHovered) ? 1.55 : 1.0,
        overhang: (isFocused || isHovered) ? 5.0 : 2.6,
      });

      // Signature vermilion section-cut arrows framing the active or hovered plate
      if ((isFocused || isHovered) && !this.compact && showDim) {
        drawSectionCutArrows(ctx, cam, pal, y, slabR);
      }

      drawLayerDetail(ctx, cam, pal, meta.id, slab.yTop, {
        explode,
        isFocused: isFocused || isHovered || highlightAll,
        time,
        compact: this.compact,
      });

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
      leaderAnchors.push({ meta, accent, anchor: rightPt, isActive: isFocused || isHovered || highlightAll });

      ctx.restore();
    }

    // 4. Magnetic 3D Architectural Callout Leader Lines
    if (showLeaders && width > 720) {
      const labelX = Math.min(width - 104, cam.cx + slabR * (cam.fov / cam.dist) * 1.48);
      const totalSpan = 128 + explode * 188;
      const startY = cam.cy - totalSpan * 0.5;
      leaderAnchors.sort((a, b) => a.meta.id - b.meta.id);

      leaderAnchors.forEach((item, i) => {
        const targetY = startY + (i / 4) * totalSpan;
        const elbowX = Math.min(labelX - 18, item.anchor.sx + 24);
        const color = item.isActive ? item.accent : pal.unlitStroke;

        ctx.save();
        ctx.strokeStyle = color;
        ctx.lineWidth = item.isActive ? 1.3 : 0.85;
        ctx.beginPath();
        ctx.moveTo(item.anchor.sx + 3, item.anchor.sy);
        ctx.lineTo(elbowX, targetY);
        ctx.lineTo(labelX - 8, targetY);
        ctx.stroke();

        ctx.fillStyle = color;
        ctx.beginPath();
        ctx.arc(item.anchor.sx + 3, item.anchor.sy, item.isActive ? 2.9 : 2.0, 0, Math.PI * 2);
        ctx.fill();

        ctx.fillStyle = item.isActive ? pal.leaderBgActive : pal.leaderBg;
        ctx.strokeStyle = color;
        ctx.lineWidth = 1;
        ctx.fillRect(labelX - 6, targetY - 11, 86, 22);
        ctx.strokeRect(labelX - 6, targetY - 11, 86, 22);

        ctx.font = '400 10px "JetBrains Mono", ui-monospace, monospace';
        ctx.fillStyle = item.isActive ? item.accent : pal.inkDim;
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
      ctx.strokeStyle = pal.signal;
      ctx.globalAlpha = opacity * 0.72;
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

      ctx.globalAlpha = opacity;
      ctx.font = '400 9.5px "JetBrains Mono", ui-monospace, monospace';
      ctx.fillStyle = pal.signal;
      ctx.textAlign = 'left';
      ctx.fillText(`${(explode * 240).toFixed(0)}mm`, dimX + 10, (y1 + y2) * 0.5 + 3);
      ctx.restore();
    }

    // 6. Live drafting T-square crosshair + floating specimen hover coordinate tag
    if (crosshair) {
      ctx.save();
      ctx.strokeStyle = pal.crosshair;
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 4]);
      ctx.beginPath();
      ctx.moveTo(0, crosshair.y + 0.5);
      ctx.lineTo(width, crosshair.y + 0.5);
      ctx.moveTo(crosshair.x + 0.5, 0);
      ctx.lineTo(crosshair.x + 0.5, height);
      ctx.stroke();

      if (hoveredLayer >= 1 && hoveredLayer <= 5) {
        const meta = LAYER_DEFS[hoveredLayer - 1];
        const tag = `${meta.tag} · ${meta.elev}`;
        const tx = Math.min(width - 148, crosshair.x + 14);
        const ty = Math.max(66, crosshair.y - 18);
        ctx.setLineDash([]);
        ctx.fillStyle = pal.leaderBgActive;
        ctx.strokeStyle = pal.signal;
        ctx.lineWidth = 1;
        ctx.fillRect(tx, ty - 11, 134, 22);
        ctx.strokeRect(tx, ty - 11, 134, 22);
        ctx.font = '400 9.5px "JetBrains Mono", ui-monospace, monospace';
        ctx.fillStyle = pal.signal;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'middle';
        ctx.fillText(tag, tx + 8, ty + 0.5);
      }
      ctx.restore();
    }

    ctx.restore();
  }
}
