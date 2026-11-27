#!/usr/bin/env node
/**
 * 本地二维码渲染（纯本地，不联网、不上传任何内容）
 *
 * 用法：
 *   qr_render.js "<payload>" [--png /tmp/qr.png] [--ecc M] [--version auto]
 *
 * 依赖 qrcode（npm）。安装（用户目录，不动系统）：
 *   cd spike && npm install --prefix .qrnode qrcode
 */
const path = require("path");
const fs = require("fs");

function loadQR() {
  const cands = [
    path.join(__dirname, ".qrnode", "node_modules", "qrcode"),
    path.join(__dirname, "node_modules", "qrcode"),
    "/tmp/qrtest/node_modules/qrcode",
    "qrcode",
  ];
  for (const c of cands) {
    try { return require(c); } catch (_) {}
  }
  console.error("缺少 qrcode 依赖。请运行： cd spike && npm install --prefix .qrnode qrcode");
  process.exit(3);
}

(async () => {
  const args = process.argv.slice(2);
  if (!args.length) {
    console.error("用法: qr_render.js \"<payload>\" [--png out.png] [--ecc M]");
    process.exit(2);
  }
  const payload = args[0];
  const get = (k, d) => {
    const i = args.indexOf(k);
    return i >= 0 && args[i + 1] ? args[i + 1] : d;
  };
  const png = get("--png", "/tmp/qr.png");
  const ecc = get("--ecc", "M").toUpperCase();

  const QR = loadQR();
  const opts = { errorCorrectionLevel: ecc, margin: 1 };

  const ascii = await QR.toString(payload, { ...opts, type: "terminal", small: true });
  process.stdout.write(ascii + "\n");
  await QR.toFile(png, payload, { ...opts, type: "png", width: 512 });

  const stat = fs.statSync(png);
  process.stderr.write(
    `payload 长度=${payload.length} ecc=${ecc} png=${png} (${stat.size}B)\n`
  );
})().catch((e) => { console.error(e); process.exit(1); });
