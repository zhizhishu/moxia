export const APP_VERSION = process.env.NEXT_PUBLIC_APP_VERSION || 'unknown';
export const GITHUB_REPO = process.env.NEXT_PUBLIC_GITHUB_REPO || 'https://github.com/zhizhishu/moxia';

// 构建 ID：由 next.config.ts 在构建时算一次并通过 `env` 内联（那里的 BUILD_ID 是源头），
// 未注入时保持兜底值，绝不在这里重新现算，否则客户端和构建会对不上账。
export const BUILD_ID = process.env.NEXT_PUBLIC_BUILD_ID || 'unknown';
