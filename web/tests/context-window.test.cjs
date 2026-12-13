// Run from web/: node --test tests/context-window.test.cjs
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const math = load('src/components/modules/live-routing/context-window-math.ts');

test('cellsOf always returns 400 cells and allocates at least 1 cell per positive part', () => {
    const parts = [
        { kind: 'system', tokens: 1200, items: [{ name: 'system', tokens: 1200 }] },
        { kind: 'tools', tokens: 8000, items: [{ name: 'mcp__search', tokens: 5000, tag: 'mcp' }, { name: 'read_file', tokens: 3000, tag: 'tool' }] },
        { kind: 'chat', tokens: 800, items: [{ name: '1', tokens: 800, tag: 'turn' }] },
    ];
    const cells = math.cellsOf(parts, 10000, 200000);
    assert.equal(cells.length, 400);
    const used = cells.filter(Boolean);
    assert.equal(used.length, 20);
    assert.ok(used.some((c) => c.kind === 'system'));
    assert.ok(used.some((c) => c.kind === 'tools'));
    assert.ok(used.some((c) => c.kind === 'chat'));
});

test('cellsOf handles empty parts and overrun windows safely', () => {
    const empty = math.cellsOf([], 0, 200000);
    assert.equal(empty.length, 400);
    assert.equal(empty.filter(Boolean).length, 0);

    const full = math.cellsOf([{ kind: 'chat', tokens: 300000 }], 300000, 200000);
    assert.equal(full.length, 400);
    assert.equal(full.filter(Boolean).length, 400);
});

test('tilesOf produces non-overlapping bounded tiles including free space', () => {
    const parts = [
        { kind: 'system', tokens: 4000, items: [{ name: 'instructions', tokens: 4000 }] },
        { kind: 'tools', tokens: 16000, items: [{ name: 'bash', tokens: 10000, tag: 'tool' }, { name: 'edit', tokens: 6000, tag: 'tool' }] },
    ];
    const tiles = math.tilesOf(parts, 20000, 200000, 600, 180);
    assert.ok(tiles.length >= 2);
    assert.ok(tiles.some((t) => t.free === true));
    for (const t of tiles) {
        assert.ok(t.w > 0 && t.h > 0, `positive rect: ${JSON.stringify(t)}`);
        assert.ok(t.x >= -0.5 && t.y >= -0.5 && t.x + t.w <= 600.5 && t.y + t.h <= 180.5);
    }
});

test('normalized prompt total counts cache exactly once; output does not consume prompt space', () => {
    const usage = { inputTokens: 1000, outputTokens: 500, cacheReadTokens: 600, cacheWriteTokens: 100 };
    assert.equal(math.cacheRate(usage), 0.6);
    assert.equal(math.cacheRate({ ...usage, cacheWriteTokens: 0 }), 0.6);
    assert.equal(math.cacheRate({ ...usage, cacheReadTokens: 0, cacheWriteTokens: 0 }), null);
    const fallback = math.breakdownOf(undefined, usage);
    assert.equal(fallback.totalTokens, 1000);
    assert.equal(fallback.parts.reduce((sum, part) => sum + part.tokens, 0), 1000);
    assert.equal(fallback.parts[0].tokens, 300);
});

test('estimated blocks scale both ways without changing published prompt parts', () => {
    const prompt = { tokens: 1200, parts: [{ kind: 'chat', tokens: 800 }, { kind: 'tools', tokens: 400 }] };
    for (const inputTokens of [1000, 1500]) {
        const result = math.breakdownOf(prompt, { inputTokens });
        assert.equal(result.totalTokens, inputTokens);
        assert.equal(result.parts.reduce((sum, part) => sum + part.tokens, 0), inputTokens);
        assert.equal(result.parts.length, 2);
    }
    assert.equal(prompt.parts[0].tokens, 800);
    assert.equal(math.breakdownOf(prompt, {}).totalTokens, 1200);
});

test('copyFor resolves zh_hans, zh_hant, and en cleanly', () => {
    assert.equal(math.copyFor('zh_hans').title, '上下文窗口');
    assert.equal(math.copyFor('zh_hant').title, '上下文視窗');
    assert.equal(math.copyFor('en').title, 'Context window');
});

test('headroom uses positive growth only and falls back to free tokens without it', () => {
    const points = (...values) => values.map((tokens) => ({ tokens }));
    assert.equal(math.headroom(points(100, 120, 120, 40, 80), 119), 2);
    assert.equal(math.headroom(points(30, 20, 20), 300), null);
    assert.equal(math.headroom(points(100, 140), 0), 0);
});

test('a live request remembers the last answer from its own caller, client and session', () => {
    const { buildStageFromTraces } = load('src/components/modules/live-routing/stage-data.ts');
    const live = { id: 5, done: false, api_key_id: 7, client_label: 'Codex', session_key: 'a', model: 'chat' };
    const prev = { ...live, id: 1, done: true, status: 'success', prompt_tokens: 1000, cache_read_tokens: 600, cache_write_tokens: 100 };
    const routes = [live, { ...prev, id: 4, session_key: 'b', prompt_tokens: 2500 },
        { ...prev, id: 3, client_label: 'Other', prompt_tokens: 3000 }, { ...prev, id: 2, api_key_id: 8 }, prev];
    const context = (focus) => buildStageFromTraces(focus, routes, false, 0, (k) => k).context;
    assert.deepEqual(math.cacheSummary(context(live).previousUsage), { rate: 0.6, cached: 600, fresh: 400 });
    assert.equal(context({ ...live, session_key: 'other' }).previousUsage, undefined);
    assert.equal(context(prev).previousUsage, undefined);
});

test('context opens on 400 grid cells, displays the catalog limit and anchors tips to the card', () => {
    const dir = 'src/components/modules/live-routing/';
    const { ContextWindowCard } = load(dir + 'context-window-card.tsx', {
        './context-window.css': {}, 'next-intl': { useLocale: () => 'zh_hans' }, '@/lib/client-icons': { ClientIcon: () => null },
    });
    const props = {
        prompt: { window: 1050000, window_source: 'models.dev', tokens: 1000, parts: [{ kind: 'chat', tokens: 1000 }] },
        live: true, inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0,
        previousUsage: { inputTokens: 1000, cacheReadTokens: 600, cacheWriteTokens: 100 },
    };
    const html = require('react-dom/server').renderToStaticMarkup(require('react').createElement(ContextWindowCard, props));
    assert.match(html, /aria-expanded="true"/);
    assert.match(html, /data-look="grid"/);
    assert.equal((html.match(/data-cell=/g) || []).length, 400);
    assert.match(html, /\/ 1\.05M tokens/);
    assert.match(html, /ctx-cache was/);
    assert.match(html, /已缓存 600 · 新增 400/);
    const css = require('node:fs').readFileSync(require('node:path').join(__dirname, '..', dir, 'context-window.css'), 'utf8');
    assert.match(css, /\.ctx-card\s*\{[^}]*position:\s*relative/);
    assert.match(css, /\.ctx-tip\s*\{[^}]*position:\s*absolute/);
});
