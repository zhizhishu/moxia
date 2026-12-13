/*
MIT License — portions adapted from magpie-learning context.js (cellsOf, squarify,
tilesOf, headroom). Copyright (c) 2026 yetone. Copyright (c) magpie-learning contributors. Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions: The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software. THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
*/
export interface RoutingPromptItem { name: string; tokens: number; tag?: string; n?: number }
export interface RoutingPromptPart { kind: string; tokens: number; items?: RoutingPromptItem[] }
export interface RoutingPromptData { window: number; window_model?: string; usage_estimated?: boolean; window_source?: string; max_input?: number; max_output?: number; tokens: number; parts: RoutingPromptPart[] }
export interface ContextSessionPoint { id: number; tokens: number; window: number; time: string }
// inputTokens is the normalized prompt total, including cache reads/writes once.
export interface ContextUsage { inputTokens: number; outputTokens: number; cacheReadTokens: number; cacheWriteTokens: number }
export interface ContextBreakdown { parts: RoutingPromptPart[]; totalTokens: number; fallback: boolean }
export interface ContextCell { kind: string; item: number }
export interface ContextTile { key: string; kind: string; itemIndices?: number[]; free?: boolean; name?: string; tag?: string; n?: number; more?: number; tokens: number; x: number; y: number; w: number; h: number }
export interface SquarifyRect<T> { a: T; x: number; y: number; w: number; h: number }
export const CELLS = 400;

// As in Magpie, ignore compactions and use the upper median of positive steps.
export function headroom(series: readonly Pick<ContextSessionPoint, 'tokens'>[], free: number): number | null {
  const steps: number[] = [];
  for (let i = 1; i < series.length; i++) {
    const growth = series[i].tokens - series[i - 1].tokens;
    if (growth > 0) steps.push(growth);
  }
  steps.sort((a, b) => a - b);
  return steps.length ? Math.floor(Math.max(0, free) / steps[steps.length >> 1]) : null;
}

export const PROMPT_KINDS = ['system', 'tools', 'skills', 'memory', 'files', 'results', 'chat'] as const;
const RANK = new Map<string, number>(PROMPT_KINDS.map((kind, i) => [kind, i]));
const positive = (n: unknown): number => (typeof n === 'number' && Number.isFinite(n) && n > 0 ? n : 0);
const ordered = (parts: RoutingPromptPart[]): RoutingPromptPart[] => parts.filter((part) => positive(part.tokens) > 0).sort((a, b) => (RANK.get(a.kind) ?? 99) - (RANK.get(b.kind) ?? 99));
function allocate(values: number[], used: number): number[] {
  const n = values.length, got = values.map(() => 0);
  if (!n || used <= 0) return got;
  if (used < n) {
    for (const [, i] of values.map((v, i) => [v, i] as const).sort((a, b) => b[0] - a[0] || a[1] - b[1]).slice(0, used)) got[i] = 1;
    return got;
  }
  const sum = values.reduce((s, v) => s + v, 0) || 1;
  const want = values.map((v) => (v / sum) * used);
  const floor = want.map((w) => Math.max(1, Math.floor(w)));
  let left = used - floor.reduce((s, v) => s + v, 0);
  const order = want.map((w, i) => [w - Math.floor(w), i] as const).sort((a, b) => b[0] - a[0] || a[1] - b[1]);
  for (let j = 0; left > 0; j = (j + 1) % n) { floor[order[j][1]]++; left--; }
  for (let j = n - 1; left < 0 && j >= 0; j--) while (left < 0 && floor[j] > 1) { floor[j]--; left++; }
  return floor;
}
// 400 cells: used cells by largest remainder, one at least per positive category when there is room; each cell points at the item whose share its middle falls in.
export function cellsOf(parts: RoutingPromptPart[], totalTokens: number, window: number): Array<ContextCell | null> {
  const list = ordered(parts);
  const sum = list.reduce((s, part) => s + positive(part.tokens), 0);
  const tokens = positive(totalTokens) || sum;
  const scale = Math.max(positive(window), tokens, 1);
  const used = Math.min(CELLS, Math.round((tokens / scale) * CELLS));
  const got = allocate(list.map((part) => positive(part.tokens)), used);
  const cells: Array<ContextCell | null> = [];
  list.forEach((part, pi) => {
    const count = got[pi] ?? 0;
    if (count <= 0) return;
    const items = (part.items ?? []).map((item, index) => ({ index, tokens: positive(item.tokens) }))
      .filter((item) => item.tokens > 0).sort((a, b) => b.tokens - a.tokens);
    const isum = items.reduce((s, item) => s + item.tokens, 0) || 1;
    let at = 0, acc = 0;
    for (let c = 0; c < count; c++) {
      const mid = ((c + 0.5) / count) * isum;
      while (at < items.length - 1 && acc + items[at].tokens < mid) acc += items[at++].tokens;
      cells.push({ kind: part.kind, item: items.length ? items[at].index : -1 });
    }
  });
  while (cells.length < CELLS) cells.push(null);
  return cells.slice(0, CELLS);
}
type V = { v: number };
export function squarify<T extends V>(vals: T[], x: number, y: number, w: number, h: number): Array<SquarifyRect<T>> {
  const out: Array<SquarifyRect<T>> = [];
  const list = vals.filter((a) => positive(a.v) > 0);
  const total = list.reduce((s, a) => s + positive(a.v), 0);
  if (!total || !Number.isFinite(x) || !Number.isFinite(y) || !(positive(w) > 0) || !(positive(h) > 0)) return out;
  const k = (w * h) / total;
  const worst = (row: T[], side: number) => {
    let sum = 0, hi = 0, lo = Infinity;
    for (const a of row) { const s = positive(a.v) * k; sum += s; hi = Math.max(hi, s); lo = Math.min(lo, s); }
    return Math.max((side * side * hi) / (sum * sum), (sum * sum) / (side * side * lo));
  };
  const lay = (row: T[]) => {
    const sum = row.reduce((s, a) => s + positive(a.v) * k, 0);
    if (w >= h) {
      const cw = sum / h; let cy = y;
      for (const a of row) { const ch = (positive(a.v) * k) / cw; out.push({ a, x, y: cy, w: cw, h: ch }); cy += ch; }
      x += cw; w -= cw;
    } else {
      const rh = sum / w; let cx = x;
      for (const a of row) { const cw = (positive(a.v) * k) / rh; out.push({ a, x: cx, y, w: cw, h: rh }); cx += cw; }
      y += rh; h -= rh;
    }
  };
  let row: T[] = [];
  for (const a of list) {
    const side = Math.min(w, h);
    if (!row.length || worst([...row, a], side) <= worst(row, side)) { row.push(a); continue; }
    lay(row); row = [a];
  }
  if (row.length) lay(row);
  return out;
}
const TILE_MIN = 1500, TILE_MAX = 12, TILE_FLOOR = 700, TILE_SIDE = 16;
export function tilesOf(parts: RoutingPromptPart[], totalTokens: number, window: number, W: number, H: number): ContextTile[] {
  const tiles: ContextTile[] = [];
  if (!(positive(W) > 0) || !(positive(H) > 0)) return tiles;
  const tokens = positive(totalTokens);
  const scale = Math.max(positive(window), tokens, 1);
  const across = W >= H, long = across ? W : H;
  let usedLen = long;
  if (tokens < scale) usedLen = Math.min(long, Math.max(long * Math.pow(tokens / scale, 0.35), Math.min(long, 36)));
  const list = ordered(parts);
  const floored = <T extends V>(vals: T[], area: number): T[] => {
    const sum = vals.reduce((s, a) => s + a.v, 0);
    const lo = (sum * TILE_FLOOR) / Math.max(1, area);
    return vals.map((a) => ({ ...a, v: Math.max(a.v, lo) }));
  };
  if (usedLen > 0 && list.length) {
    const ur: [number, number, number, number] = across ? [0, 0, usedLen, H] : [0, 0, W, usedLen];
    const partVals = floored(list.map((p) => ({ v: positive(p.tokens), p })), ur[2] * ur[3]);
    let rects = squarify(partVals, ...ur);
    for (let n = 0; n < 8; n++) {
      const thin = rects.filter((r) => Math.min(r.w, r.h) < TILE_SIDE);
      if (!thin.length) break;
      for (const r of thin) r.a.v *= (TILE_SIDE / Math.max(1, Math.min(r.w, r.h))) * 1.05;
      rects = squarify(partVals, ...ur);
    }
    for (const r of rects) {
      const part = r.a.p as RoutingPromptPart;
      const items = (part.items ?? []).map((item, index) => ({ item, index, tokens: positive(item.tokens) }))
        .filter((item) => item.tokens > 0).sort((a, b) => b.tokens - a.tokens);
      const isum = items.reduce((s, item) => s + item.tokens, 0), area = r.w * r.h;
      if (!items.length || area < TILE_MIN * 2) {
        tiles.push({ key: part.kind, kind: part.kind, tokens: positive(part.tokens), x: r.x, y: r.y, w: r.w, h: r.h });
        continue;
      }
      const kept: typeof items = [], rest: typeof items = [];
      for (const item of items) {
        if (kept.length < TILE_MAX && (item.tokens / isum) * area >= TILE_MIN) kept.push(item);
        else rest.push(item);
      }
      const vals: Array<{ v: number; item?: (typeof items)[number]; rest?: typeof items }> = kept.map((item) => ({ v: item.tokens, item }));
      if (rest.length === 1 && !kept.length) vals.push({ v: rest[0].tokens, item: rest[0] });
      else if (rest.length) vals.push({ v: rest.reduce((s, item) => s + item.tokens, 0), rest });
      const laid = squarify(floored(vals, area), r.x, r.y, r.w, r.h);
      if (laid.some((q) => Math.min(q.w, q.h) < 14)) {
        tiles.push({ key: part.kind, kind: part.kind, tokens: positive(part.tokens), x: r.x, y: r.y, w: r.w, h: r.h });
        continue;
      }
      for (const q of laid) {
        const { item, rest } = q.a;
        // Keep source indices: item names can repeat, and a tile can group several rows.
        const rect = { kind: part.kind, x: q.x, y: q.y, w: q.w, h: q.h };
        if (item) tiles.push({
          ...rect, key: [part.kind, item.item.tag, item.item.name, item.index].join('\0'),
          itemIndices: [item.index], name: item.item.name, tag: item.item.tag, n: item.item.n, tokens: item.tokens,
        });
        else if (rest) tiles.push({
          ...rect, key: part.kind + '\0rest', itemIndices: rest.map((it) => it.index),
          more: rest.length, tokens: rest.reduce((s, it) => s + it.tokens, 0),
        });
      }
    }
  }
  if (tokens < scale) {
    const fr: [number, number, number, number] = across ? [usedLen, 0, W - usedLen, H] : [0, usedLen, W, H - usedLen];
    tiles.push({ key: '\0free', kind: '', free: true, tokens: scale - tokens, x: fr[0], y: fr[1], w: fr[2], h: fr[3] });
  }
  return tiles;
}
export function cacheRate(usage: ContextUsage): number | null {
  const total = positive(usage.inputTokens);
  const read = positive(usage.cacheReadTokens), write = positive(usage.cacheWriteTokens);
  return total > 0 && read + write > 0 && read + write <= total ? read / total : null;
}
export function cacheSummary(usage: ContextUsage) {
  const rate = cacheRate(usage);
  if (rate === null) return null;
  const cached = positive(usage.cacheReadTokens);
  return { rate, cached, fresh: usage.inputTokens - cached };
}
export function usageParts(usage: ContextUsage): RoutingPromptPart[] {
  const total = positive(usage.inputTokens);
  const read = positive(usage.cacheReadTokens), write = positive(usage.cacheWriteTokens);
  const split = read + write <= total;
  return ([['chat', 'usage.input', split ? total - read - write : total],
    ['memory', 'usage.cache-write', split ? write : 0], ['skills', 'usage.cache-read', split ? read : 0]] as const)
    .filter(([, , tokens]) => tokens > 0).map(([kind, name, tokens]) => ({ kind, tokens, items: [{ name, tokens }] }));
}
// Scale a detached copy in either direction; give rounding residue to the largest block.
function calibrate<T extends { tokens: number }>(rows: T[], total: number): T[] {
  const sum = rows.reduce((s, row) => s + positive(row.tokens), 0);
  if (!sum || !total) return [];
  const largest = rows.reduce((best, row, i) => row.tokens > rows[best].tokens ? i : best, 0);
  const scaled = rows.map((row) => ({ ...row, tokens: Math.floor(positive(row.tokens) * total / sum) }));
  scaled[largest].tokens += total - scaled.reduce((s, row) => s + row.tokens, 0);
  return scaled.filter((row) => row.tokens > 0);
}
export function breakdownOf(prompt: RoutingPromptData | undefined, usage: ContextUsage): ContextBreakdown {
  const base = ordered(prompt?.parts ?? []);
  const measured = positive(usage.inputTokens);
  if (!base.length) return { parts: usageParts(usage), totalTokens: measured, fallback: true };
  const totalTokens = measured || positive(prompt?.tokens) || base.reduce((s, part) => s + part.tokens, 0);
  const parts = calibrate(base, totalTokens).map((part) => ({
    ...part, items: calibrate(part.items ?? [], part.tokens),
  }));
  return { parts, totalTokens, fallback: false };
}
export function normalizeLocale(locale: string): 'zh_hans' | 'zh_hant' | 'en' {
  const tag = (locale || '').toLowerCase().replace(/_/g, '-');
  if (tag.startsWith('zh-hant') || tag === 'zh-tw' || tag === 'zh-hk') return 'zh_hant';
  if (tag.startsWith('zh')) return 'zh_hans'; return 'en';
}
const COPY_KEYS = ['title', 'live', 'counted', 'estimated', 'contextUsed', 'tokens', 'full', 'free', 'remaining', 'cache', 'hit', 'cached', 'fresh', 'read', 'write', 'cacheUnknown', 'cacheLive', 'cacheNone', 'contents', 'all', 'showAll', 'showFewer', 'nothing', 'freeSpace', 'map', 'grid', 'view', 'healthy', 'filling', 'nearFull', 'partSystem', 'partTools', 'partSkills', 'partMemory', 'partFiles', 'partResults', 'partChat', 'partUpstream', 'usageInput', 'usageCacheWrite', 'usageCacheRead', 'usageOutput', 'usageNote', 'image', 'document', 'audio', 'file', 'system', 'instructions', 'memory', 'reminders', 'skills', 'available_skills', 'toolResult', 'turn', 'earlier', 'more', 'upstream', 'session', 'requests', 'callerRecent', 'runtime', 'history', 'attempt', 'unknown', 'headroom', 'previous', 'cacheDetail'] as const;
export type ContextCopy = Record<(typeof COPY_KEYS)[number], string>;
const copy = (values: readonly string[]): ContextCopy => Object.fromEntries(COPY_KEYS.map((key, i) => [key, values[i]])) as ContextCopy;
export const COPY: Record<'zh_hans' | 'zh_hant' | 'en', ContextCopy> = {
  zh_hans: copy(['上下文窗口', '实时', '已计量', '估算', '上下文占用', 'tokens', '{pct} 已满', '{tokens} 空闲', '剩余', '提示缓存', '命中', '已缓存', '新增', '读取', '写入', '供应商未提供', '等待供应商答复后读取', '没有缓存数据', '内容', '全部', '展开全部 {n}', '收起', '没有可显示的内容', '空闲空间', '上下文地图', '块状网格', '视图', '健康', '接近满', '即将满', '系统提示', '工具', '技能', '记忆', '文件', '工具结果', '对话', '分块为估算', '输入（用量）', '缓存写入（用量）', '缓存读取（用量）', '输出（用量）', '仅显示真实用量：请求内容明细不可用', '图片', '文档', '音频', '文件', '系统', '指令', '记忆', '提醒', '技能', '技能列表', '工具结果', '第 {n} 轮', '{n} 个较早轮次', '另外 {n} 项', '分块为估算', '本会话', '{n} 个请求', '该调用方近 {n} 次', '运行库', '按当前目录估算', '尝试', '未知', '~{n} 个请求余量', '上次请求', '已缓存 {cached} · 新增 {fresh}']),
  zh_hant: copy(['上下文視窗', '即時', '已計量', '估算', '上下文佔用', 'tokens', '{pct} 已滿', '{tokens} 空閒', '剩餘', '提示快取', '命中', '已快取', '新增', '讀取', '寫入', '供應商未提供', '等待供應商答覆後讀取', '沒有快取資料', '內容', '全部', '展開全部 {n}', '收合', '沒有可顯示的內容', '空閒空間', '上下文地圖', '區塊網格', '檢視', '健康', '接近滿', '即將滿', '系統提示', '工具', '技能', '記憶', '檔案', '工具結果', '對話', '分塊為估算', '輸入（用量）', '快取寫入（用量）', '快取讀取（用量）', '輸出（用量）', '僅顯示真實用量：請求內容明細不可用', '圖片', '文件', '音訊', '檔案', '系統', '指令', '記憶', '提醒', '技能', '技能清單', '工具結果', '第 {n} 輪', '{n} 個較早輪次', '另外 {n} 項', '分塊為估算', '本工作階段', '{n} 個請求', '該呼叫方近 {n} 次', '執行階段', '按目前目錄估算', '嘗試', '未知', '~{n} 個請求餘量', '上次請求', '已快取 {cached} · 新增 {fresh}']),
  en: copy(['Context window', 'Live', 'Counted', 'Estimated', 'Context used', 'tokens', '{pct} full', '{tokens} free', 'remaining', 'Prompt cache', 'hit', 'cached', 'new', 'read', 'write', 'The vendor did not say', 'Read once the vendor answers', 'No cache data', 'Contents', 'All', 'Show all {n}', 'Show fewer', 'Nothing to show', 'Free space', 'Context map', 'Block grid', 'View', 'Healthy', 'Filling up', 'Near full', 'System prompt', 'Tools', 'Skills', 'Memory', 'Files', 'Tool results', 'Conversation', 'Estimated breakdown', 'Input (usage)', 'Cache write (usage)', 'Cache read (usage)', 'Output (usage)', 'Real usage only: the request contents are unavailable', 'Image', 'Document', 'Audio', 'File', 'System', 'Instructions', 'Memory', 'Reminders', 'Skills', 'Available skills', 'Tool result', 'Turn {n}', '{n} earlier turns', '{n} more', 'Estimated breakdown', 'This session', '{n} requests', 'Last {n} for this caller', 'Runtime', 'Current estimate', 'Attempt', 'Unknown', '~{n} requests of headroom', 'Last request', '{cached} cached · {fresh} new']),
};
export function copyFor(locale: string): ContextCopy { return COPY[normalizeLocale(locale)]; }
