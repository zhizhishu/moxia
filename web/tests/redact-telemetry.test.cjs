// Run from web/: node --test tests/redact-telemetry.test.cjs
// 脱敏实证页的数据契约：分布归一、上下文高亮、结果文案键、筛选参数、三语键集合与留存文案。
const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const model = load('src/components/modules/redact/redact-model.ts');
const api = load('src/api/endpoints/redact.ts', {
    '@tanstack/react-query': {
        useQuery: () => ({}),
        useInfiniteQuery: () => ({}),
        useMutation: () => ({}),
        useQueryClient: () => ({}),
    },
    '../client': { apiClient: { get: () => Promise.resolve(), post: () => Promise.resolve() } },
    '@/lib/logger': { logger: { error: () => {} } },
});

const LOCALES = ['zh_hans', 'zh_hant', 'en'];
const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');

function leafKeys(object, prefix = '') {
    return Object.entries(object).flatMap(([key, value]) => {
        const dotted = prefix ? `${prefix}.${key}` : key;
        return value && typeof value === 'object' && !Array.isArray(value) ? leafKeys(value, dotted) : [dotted];
    }).sort();
}

test('detector distribution: HPSIBEGM order, zero-fill, weighted share, junk ignored', () => {
    const distribution = model.normalizeDetectorDistribution([
        { detector: 'H', hits: 3 },
        { detector: 'h', hits: 1 },
        { detector: 'G', hits: 4 },
        { detector: 'Z', hits: 99 },
        { detector: 'E', hits: -1 },
        { detector: 'P', hits: Number.NaN },
    ]);
    assert.deepEqual(distribution.map((entry) => entry.letter), ['H', 'P', 'S', 'I', 'B', 'E', 'G', 'M']);
    assert.deepEqual(distribution.map((entry) => entry.hits), [4, 0, 0, 0, 0, 0, 4, 0]);
    assert.equal(distribution[0].share, 0.5);
    assert.equal(distribution[6].share, 0.5);
    assert.equal(distribution.reduce((sum, entry) => sum + entry.share, 0), 1);
    for (const entry of distribution) {
        assert.ok(entry.share >= 0 && entry.share <= 1, entry.letter);
    }

    for (const input of [undefined, []]) {
        const empty = model.normalizeDetectorDistribution(input);
        assert.equal(empty.length, 8);
        assert.ok(empty.every((entry) => entry.hits === 0 && entry.share === 0), 'no hits must not fake a share');
    }
});

test('context highlight: splits on every placeholder occurrence, degrades safely', () => {
    assert.deepEqual(model.splitHighlightedContext('', '{{Redact:x}}'), [{ text: '', hit: false }]);
    assert.deepEqual(model.splitHighlightedContext('plain', ''), [{ text: 'plain', hit: false }]);
    assert.deepEqual(model.splitHighlightedContext('plain', '{{Redact:x}}'), [{ text: 'plain', hit: false }]);
    assert.deepEqual(model.splitHighlightedContext('{{Redact:x}}', '{{Redact:x}}'), [{ text: '{{Redact:x}}', hit: true }]);
    assert.deepEqual(model.splitHighlightedContext('a {{Redact:x}} b {{Redact:x}}', '{{Redact:x}}'), [
        { text: 'a ', hit: false },
        { text: '{{Redact:x}}', hit: true },
        { text: ' b ', hit: false },
        { text: '{{Redact:x}}', hit: true },
    ]);
});

test('outcome mapping: four backend outcomes map to their own copy keys, unknown falls back to clean', () => {
    assert.equal(model.redactOutcomeKey('clean'), 'events.outcome.clean');
    assert.equal(model.redactOutcomeKey('redacted'), 'events.outcome.redacted');
    assert.equal(model.redactOutcomeKey('restored'), 'events.outcome.restored');
    assert.equal(model.redactOutcomeKey('failed'), 'events.outcome.failed');
    assert.equal(model.redactOutcomeKey(''), 'events.outcome.clean');
    assert.equal(model.redactOutcomeKey('whatever'), 'events.outcome.clean');
});

test('detector filter toggles the same letter off, normalizes case and ignores blanks', () => {
    assert.equal(model.toggleDetectorFilter(undefined, 'h'), 'H');
    assert.equal(model.toggleDetectorFilter('H', ' h '), undefined);
    assert.equal(model.toggleDetectorFilter('H', 'G'), 'G');
    assert.equal(model.toggleDetectorFilter('H', ''), 'H');
    assert.equal(model.toggleDetectorFilter('H', '  '), 'H');
});

test('retention options stay the five shipped tiers; 0 means stats only', () => {
    assert.deepEqual([...model.REDACT_RETENTION_OPTIONS], [0, 3, 7, 14, 30]);
});

test('retention keeps the real server value and adds it to the sorted choices', () => {
    assert.equal(model.DEFAULT_REDACT_KEEP_DAYS, 7);
    assert.equal(model.validRedactKeepDays(10), 10, 'a real 0..90 value must not be folded into a preset');
    assert.equal(model.validRedactKeepDays(0), 0);
    assert.equal(model.validRedactKeepDays(90), 90);
    for (const junk of [Number.NaN, -1, 91, 7.5]) {
        assert.equal(model.validRedactKeepDays(junk), 7, String(junk));
    }
    assert.deepEqual(model.redactKeepDayChoices(10), [0, 3, 7, 10, 14, 30], 'server value joins the five tiers, sorted');
    assert.deepEqual(model.redactKeepDayChoices(7), [0, 3, 7, 14, 30], 'a preset does not duplicate itself');
});

test('mobile placement threshold stays on the md line (<=767 mobile, >=768 inline)', () => {
    assert.equal(model.REDACT_MOBILE_MAX_WIDTH, 767);
    assert.equal(model.isRedactMobileWidth(390), true);
    assert.equal(model.isRedactMobileWidth(767), true);
    assert.equal(model.isRedactMobileWidth(768), false);
    assert.equal(model.isRedactMobileWidth(Number.NaN), false);
});

test('events query: builder omits empty filters, keeps the limit and pagination cursor', () => {
    assert.deepEqual(api.buildRedactStatsParams('7d'), { range: '7d' });
    assert.deepEqual(api.buildRedactEventsParams({ outcome: 'all' }), { limit: 50, outcome: 'all' });
    assert.deepEqual(
        api.buildRedactEventsParams({ outcome: 'hit', channelId: 7, detector: 'H', limit: 20, beforeId: 99 }),
        { limit: 20, outcome: 'hit', channel_id: 7, detector: 'H', before_id: 99 },
    );
    assert.deepEqual(
        api.buildRedactEventsParams({ outcome: 'failed', channelId: 0, detector: '', limit: 0, beforeId: 0 }),
        { limit: 50, outcome: 'failed' },
    );

    const query = new URLSearchParams(api.buildRedactEventsQuery({ outcome: 'hit', channelId: 3, detector: 'E' }));
    assert.equal(query.get('limit'), '50');
    assert.equal(query.get('outcome'), 'hit');
    assert.equal(query.get('channel_id'), '3');
    assert.equal(query.get('detector'), 'E');
    assert.equal(query.get('before_id'), null);
    assert.equal(api.buildRedactEventsQuery({ outcome: 'all' }), 'limit=50&outcome=all');
    assert.equal(api.redactEventsPath({ outcome: 'all' }), '/api/v1/redact/events?limit=50&outcome=all');
});

test('event paging merges newest-first pages and drops overlapping ids', () => {
    const pages = [
        [{ id: 9 }, { id: 8 }, { id: 7 }],
        [{ id: 7 }, { id: 6 }],
        [],
        [{ id: 5 }, { id: 9 }],
    ];
    assert.deepEqual(model.mergeRedactEventPages(pages).map((event) => event.id), [9, 8, 7, 6, 5]);
    assert.deepEqual(model.mergeRedactEventPages([]), []);
});

test('next page cursor uses the last row id only while has_more is true', () => {
    assert.equal(api.nextRedactEventCursor({ items: [{ id: 9 }, { id: 7 }], keep_days: 7, has_more: true }), 7);
    assert.equal(api.nextRedactEventCursor({ items: [{ id: 9 }], keep_days: 7, has_more: false }), undefined);
    assert.equal(api.nextRedactEventCursor({ items: [], keep_days: 7, has_more: true }), undefined);
    assert.equal(api.nextRedactEventCursor(undefined), undefined);
});

test('locales: redact namespace keys match across all three languages', () => {
    const dictionaries = LOCALES.map((name) => JSON.parse(read(`public/locale/${name}.json`)));
    const expected = leafKeys(dictionaries[0].redact);
    for (const [index, dictionary] of dictionaries.entries()) {
        assert.deepEqual(leafKeys(dictionary.redact), expected, `${LOCALES[index]}: redact key set differs`);
    }
    for (const [index, dictionary] of dictionaries.entries()) {
        for (const key of ['audit.title', 'audit.keep0', 'audit.keep7', 'audit.keepN', 'audit.channelHits', 'events.title', 'events.loadMore', 'events.outcome.restored', 'events.rawInUpstream']) {
            const value = key.split('.').reduce((node, part) => node?.[part], dictionary.redact);
            assert.equal(typeof value, 'string', `${LOCALES[index]}: redact.${key}`);
            assert.ok(value.trim(), `${LOCALES[index]}: redact.${key} must not be blank`);
        }
    }
});

test('locales: usageReport.retainedFrom is the short factual sentence in every language', () => {
    const expected = {
        zh_hans: '用量统计始于 {date}',
        zh_hant: '用量統計始於 {date}',
        en: 'Usage stats since {date}',
    };
    for (const name of LOCALES) {
        const dictionary = JSON.parse(read(`public/locale/${name}.json`));
        assert.equal(dictionary.usageReport.retainedFrom, expected[name], name);
    }
});
