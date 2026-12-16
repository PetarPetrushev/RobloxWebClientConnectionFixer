#!/usr/bin/env node
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import { fileURLToPath } from "node:url";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const iconsDir = path.resolve(__dirname, "../extension/icons");
fs.mkdirSync(iconsDir, { recursive: true });

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c ^= buf[i];
    for (let k = 0; k < 8; k++) {
      c = (c >>> 1) ^ (c & 1 ? 0xedb88320 : 0);
    }
  }
  return (c ^ 0xffffffff) >>> 0;
}

function pngChunk(type, data) {
  const len = Buffer.alloc(4);
  len.writeUInt32BE(data.length, 0);
  const typeBuf = Buffer.from(type, "ascii");
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(crc32(Buffer.concat([typeBuf, data])), 0);
  return Buffer.concat([len, typeBuf, data, crcBuf]);
}

function encodePNG(width, height, rgba) {
  const signature = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);

  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 6; // RGBA
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;

  const stride = width * 4 + 1;
  const raw = Buffer.alloc(stride * height);
  for (let y = 0; y < height; y++) {
    raw[y * stride] = 0; // filter: None
    rgba.copy(raw, y * stride + 1, y * width * 4, (y + 1) * width * 4);
  }
  const idat = zlib.deflateSync(raw, { level: 9 });

  return Buffer.concat([
    signature,
    pngChunk("IHDR", ihdr),
    pngChunk("IDAT", idat),
    pngChunk("IEND", Buffer.alloc(0)),
  ]);
}

function signedDistRoundedBox(px, py, halfW, halfH, r) {
  const dx = Math.abs(px) - halfW + r;
  const dy = Math.abs(py) - halfH + r;
  const outDist = Math.hypot(Math.max(dx, 0), Math.max(dy, 0));
  const inDist = Math.min(Math.max(dx, dy), 0);
  return outDist + inDist - r;
}

function blendPixel(rgba, idx, r, g, b, a) {
  const srcA = Math.max(0, Math.min(1, a));
  const dstA = rgba[idx + 3] / 255;
  const outA = srcA + dstA * (1 - srcA);
  if (outA <= 0) return;
  rgba[idx] = Math.round((r * srcA + rgba[idx] * dstA * (1 - srcA)) / outA);
  rgba[idx + 1] = Math.round((g * srcA + rgba[idx + 1] * dstA * (1 - srcA)) / outA);
  rgba[idx + 2] = Math.round((b * srcA + rgba[idx + 2] * dstA * (1 - srcA)) / outA);
  rgba[idx + 3] = Math.round(outA * 255);
}

function renderIcon(size) {
  const rgba = Buffer.alloc(size * size * 4);
  const half = size / 2;
  const boxHalf = size * 0.45;
  const cornerR = size * 0.22;

  for (let y = 0; y < size; y++) {
    for (let x = 0; x < size; x++) {
      const cx = x + 0.5 - half;
      const cy = y + 0.5 - half;
      const idx = (y * size + x) * 4;

      // Normalized coordinates [-1, 1]
      const nx = cx / half;
      const ny = cy / half;

      // Outer rounded square with smooth AA
      const dBox = signedDistRoundedBox(cx, cy, boxHalf, boxHalf, cornerR);
      const boxAlpha = Math.max(0, Math.min(1, 0.5 - dBox));
      if (boxAlpha > 0) {
        const t = (nx + 1) * 0.25 + (ny + 1) * 0.25;
        const r = Math.round(28 + t * 28);
        const g = Math.round(78 + t * 65);
        const b = Math.round(216 + (1 - t) * 34);
        blendPixel(rgba, idx, r, g, b, boxAlpha);
      }

      // Inner stylized rotated square (Roblox-inspired tilted cube silhouette) + cyan bridge arc
      const angle = 0.22;
      const rx = nx * Math.cos(angle) - ny * Math.sin(angle);
      const ry = nx * Math.sin(angle) + ny * Math.cos(angle);
      const outerSq = Math.max(Math.abs(rx), Math.abs(ry));
      const innerSq = Math.max(Math.abs(rx), Math.abs(ry));

      // Ring between 0.22 and 0.48
      const dOuter = (outerSq - 0.52) * half;
      const dInner = (0.20 - innerSq) * half;
      const ringDist = Math.max(dOuter, dInner);
      const ringAlpha = Math.max(0, Math.min(1, 0.5 - ringDist));
      if (ringAlpha > 0) {
        blendPixel(rgba, idx, 240, 249, 255, ringAlpha);
      }

      // Cyan tunnel highlight dot in center
      const dDot = (Math.hypot(nx, ny) - 0.13) * half;
      const dotAlpha = Math.max(0, Math.min(1, 0.5 - dDot));
      if (dotAlpha > 0) {
        blendPixel(rgba, idx, 52, 211, 153, dotAlpha);
      }
    }
  }
  return encodePNG(size, size, rgba);
}

for (const size of [16, 48, 128]) {
  const outPath = path.join(iconsDir, `icon-${size}.png`);
  fs.writeFileSync(outPath, renderIcon(size));
  console.log(`Generated ${outPath} (${size}x${size})`);
}
