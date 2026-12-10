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

test('modelWindow and cacheRate cover major families and edge cases', () => {
    assert.equal(math.modelWindow('claude-opus-4-6-20260514-1m'), 1000000);
    assert.equal(math.modelWindow('claude-sonnet-4-6'), 200000);
    assert.equal(math.modelWindow('gpt-5.4'), 400000);
    assert.equal(math.modelWindow('gemini-2.5-pro'), 1048576);
    assert.equal(math.modelWindow('unknown-model'), 128000);

    assert.equal(math.cacheRate({ inputTokens: 1000, outputTokens: 200, cacheReadTokens: 0, cacheWriteTokens: 0 }), null);
    assert.equal(math.cacheRate({ inputTokens: 1000, outputTokens: 200, cacheReadTokens: 3000, cacheWriteTokens: 0 }), 0.75);
});

test('breakdownOf prefers real prompt parts, adds upstream delta, and falls back to real usage when prompt missing', () => {
    const withPrompt = math.breakdownOf(
        { window: 200000, tokens: 5000, parts: [{ kind: 'tools', tokens: 5000 }] },
        { inputTokens: 2000, outputTokens: 300, cacheReadTokens: 6000, cacheWriteTokens: 0 },
    );
    assert.equal(withPrompt.fallback, false);
    assert.equal(withPrompt.upstreamTokens, 3000);
    assert.ok(withPrompt.parts.some((p) => p.kind === 'upstream' && p.tokens === 3000));

    const fallback = math.breakdownOf(
        undefined,
        { inputTokens: 4000, outputTokens: 500, cacheReadTokens: 8000, cacheWriteTokens: 1000 },
    );
    assert.equal(fallback.fallback, true);
    assert.equal(fallback.totalTokens, 13500);
    assert.equal(fallback.parts.length, 4);
});

test('copyFor resolves zh_hans, zh_hant, and en cleanly', () => {
    assert.equal(math.copyFor('zh_hans').title, '上下文窗口');
    assert.equal(math.copyFor('zh_hant').title, '上下文視窗');
    assert.equal(math.copyFor('en').title, 'Context window');
});
