import type { NextConfig } from "next";
import { PHASE_DEVELOPMENT_SERVER } from "next/constants";

// 构建 ID 只在配置加载时算一次，精确优先级：显式 NEXT_PUBLIC_BUILD_ID > GITHUB_SHA 前 8 位 > ISO 秒级时间戳。
// 客户端通过 next 的 `env` 内联拿到同一个值（web/src/lib/info.ts 的 BUILD_ID）；换构建不重置自动恢复预算。
const buildId =
  process.env.NEXT_PUBLIC_BUILD_ID?.trim() ||
  process.env.GITHUB_SHA?.slice(0, 8) ||
  new Date().toISOString().slice(0, 19);

const createNextConfig = (phase: string): NextConfig => ({
  reactCompiler: true,
  output: "export",
  env: { NEXT_PUBLIC_BUILD_ID: buildId },
  ...(phase === PHASE_DEVELOPMENT_SERVER ? {} : { assetPrefix: "./" }),
});

export default createNextConfig;
