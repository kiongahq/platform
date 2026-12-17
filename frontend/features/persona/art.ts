import type { Avatar } from "./profiles";

export type Form = Exclude<Avatar, "none">;
const palettes = {
  orbit: ["#58ecff", "#448aff", "#9672ff"],
  spark: ["#fff1ae", "#ffad42", "#ff5850"],
  wave: ["#baffd5", "#15ebbb", "#129fff"],
};
const tau = Math.PI * 2;
const { sin, cos, pow } = Math;

// Fixed logical coordinates keep the preview independent of layout. Draw only
// the large preview on canvas. Rosters and lists use the small SVG marks.
export function renderForm(ctx: CanvasRenderingContext2D, form: Form, t: number, speaking: boolean) {
  const [light, mid, edge] = palettes[form];
  const pulse = speaking ? 0.55 + 0.25 * sin(13 * t) + 0.2 * sin(21 * t) : 0.1 * (1 + sin(2 * t));
  ctx.setTransform(
    ctx.canvas.width / 320,
    0,
    0,
    ctx.canvas.height / 220,
    ctx.canvas.width / 2,
    ctx.canvas.height / 2,
  );
  ctx.clearRect(-160, -110, 320, 220);
  ctx.globalCompositeOperation = "lighter";
  function glow(x: number, y: number, r: number, color: string, strength: number) {
    const haze = ctx.createRadialGradient(x, y, 0, x, y, r);
    haze.addColorStop(0, color);
    haze.addColorStop(1, color + "00");
    ctx.globalAlpha = strength;
    ctx.fillStyle = haze;
    ctx.fillRect(x - r, y - r, 2 * r, 2 * r);
  }
  function point(x: number, y: number, r: number, color: string, alpha: number) {
    ctx.globalAlpha = alpha;
    ctx.fillStyle = color;
    ctx.beginPath();
    ctx.arc(x, y, r, 0, tau);
    ctx.fill();
  }
  function trace(color: string | CanvasGradient, alpha: number, width: number) {
    ctx.strokeStyle = color;
    ctx.lineWidth = width;
    ctx.globalAlpha = alpha;
    ctx.stroke();
  }

  glow(0, 0, 108, mid, 0.18 + pulse * 0.12);
  const ink = ctx.createLinearGradient(-58, -62, 52, 70);
  ink.addColorStop(0, light);
  ink.addColorStop(0.52, mid);
  ink.addColorStop(1, edge);
  // Outer calibration marks and two slow moving satellites.
  for (let i = 0; i < 120; i++) {
    const a = (tau * i) / 120;
    const r = i % 10 ? 94 : 91;
    ctx.beginPath();
    ctx.moveTo(r * cos(a), r * sin(a));
    ctx.lineTo(96 * cos(a), 96 * sin(a));
    trace(light, i % 10 ? 0.24 : 0.7, 0.85);
  }
  for (const a of [t * 0.24 - 0.8, 2.4 - t * 0.17]) {
    ctx.beginPath();
    ctx.arc(0, 0, 88, a - 0.47, a);
    trace(light, 0.48, 1);
    glow(88 * cos(a), 88 * sin(a), 8, mid, 0.8);
    point(88 * cos(a), 88 * sin(a), 1.8, light, 1);
  }

  if (form === "orbit") {
    // Twist a family of inclined rings around a luminous central lens.
    for (let j = 0; j < 52; j++) {
      const phase = (tau * j) / 52;
      const angle = phase + 0.28 * t;
      const tilt = 0.55 + 0.19 * sin(3 * phase + 0.82 * t) + 0.06 * pulse;
      ctx.beginPath();
      ctx.ellipse(0, 0, 73 + 4 * sin(phase * 3 - t) + 5 * pulse, 69 * tilt, angle, 0, tau);
      trace(ink, j % 13 ? 0.16 : 0.7, j % 13 ? 0.67 : 1.3);
    }
    glow(0, 0, 37, mid, 0.46);
    for (let i = 0; i < 12; i++) {
      ctx.beginPath();
      ctx.arc(0, 0, 15 + i * 0.56 + 3 * pulse, 0, tau);
      trace(ink, 0.06 + i * 0.018, 0.8);
    }
    glow(0, 0, 18, light, 0.58 + pulse * 0.35);
    point(0, 0, 3 + pulse * 2, light, 0.94);
  } else if (form === "spark") {
    // Layer tapered rays with a rotating cut-crystal envelope.
    for (let i = 0; i < 192; i++) {
      const a = (tau * i) / 192 + 0.12 * t;
      const crest = pow(0.5 + 0.5 * cos(8 * a - 1.1 * t), 3);
      const inner = 17 + 8 * crest + 4 * pulse;
      const outer = 37 + 32 * crest + 7 * sin(i * 27 + 2 * t) + 7 * pulse;
      const x = outer * cos(a),
        y = outer * sin(a);
      ctx.beginPath();
      ctx.moveTo(inner * cos(a - 0.22), inner * sin(a - 0.22));
      ctx.lineTo(x, y);
      trace(ink, 0.27 + 0.26 * crest, i % 3 ? 0.75 : 1.4);
      if (i % 3 === 0) point(x, y, 1.15, light, 0.8);
    }
    for (let j = 0; j < 15; j++) {
      ctx.beginPath();
      for (let i = 0; i <= 16; i++) {
        const a = (tau * i) / 16 + 0.1375 * t + j * 0.016;
        const r = (i % 2 ? 17 : 75) - (i % 2 ? -1 : 2) * j + 6 * pulse;
        ctx.lineTo(r * cos(a), r * sin(a));
      }
      trace(ink, j === 0 ? 0.8 : 0.25, 0.68);
    }
    glow(0, 0, 42, edge, 0.56);
    glow(0, 0, 17, light, 0.96);
    point(0, 0, 4 + pulse * 2, light, 1);
  } else {
    // A rippling surface, projected through depth so its folds cross.
    for (let j = 0; j <= 48; j++) {
      const v = j / 48;
      ctx.beginPath();
      for (let i = 0; i <= 120; i++) {
        const u = i / 60 - 1;
        const a = u * 5.4 + v * 4.3 - t * 1.55;
        const envelope = pow(1 - u * u, 1.65);
        const x = u * 130;
        const y = envelope * ((43 + 18 * pulse) * sin(a) + 16 * cos(a * 1.65 + t) + 54 * (v - 0.5));
        ctx.lineTo(x, y);
      }
      trace(ink, j % 12 ? 0.23 : 0.85, j % 12 ? 0.78 : 1.4);
    }
  }
  ctx.globalAlpha = 1;
  ctx.globalCompositeOperation = "source-over";
}
