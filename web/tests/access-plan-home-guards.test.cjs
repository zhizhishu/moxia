const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const ROOT = path.join(__dirname, '..');
const HOME = 'src/components/modules/home';
const read = (rel) => readFileSync(path.join(ROOT, rel), 'utf8');
const brand = load(`${HOME}/model-brand.ts`);
const checkInFormat = load(`${HOME}/check-in-format.ts`);

const hour = (over = {}) => ({
    hour: 3, request_success: 2, request_failed: 0, first_token_p90_ms: 120,
    avg_throughput: 10, avg_throughput_samples: 2, cache_hit_rate: 0.5, ...over,
});
const model = (name, over = {}) => ({
    model: name, hours: [hour()],
    summary: { request_success: 2, request_failed: 0, first_token_p90_ms: 120, avg_throughput: 10, avg_throughput_samples: 2, cache_hit_rate: 0.5 },
    ...over,
});

test('model brand: deepseek never falls under OpenAI, and the fixed brand order is used', () => {
    assert.equal(brand.modelBrandKey('deepseek-v4.1-flash'), 'deepseek');
    assert.equal(brand.modelBrandKey('openai/deepseek-v4.1-flash'), 'deepseek', 'a provider prefix must not override the model brand');
    assert.equal(brand.modelBrandKey('gpt-5.2'), 'openai');
    assert.equal(brand.modelBrandKey('o3-mini'), 'openai');
    assert.equal(brand.modelBrandKey('claude-opus-4-8'), 'claude');
    assert.equal(brand.modelBrandKey('gemini-3-pro'), 'gemini');
    assert.equal(brand.modelBrandKey('qwen3-max'), 'qwen');
    assert.equal(brand.modelBrandKey('glm-4.6'), 'glm');
    assert.equal(brand.modelBrandKey('meta/muse-ember-1.1'), 'meta');
    assert.equal(brand.modelBrandKey('kimi-k2'), 'other');
    assert.equal(brand.modelBrandKey('grok-4'), 'other');
});

test('model health grouping: regroup adapter buckets by brand and keep every hourly row / summary', () => {
    const openaiSource = model('gpt-5.2');
    const deepseekSource = model('deepseek-v4.1-flash');
    const groups = brand.modelHealthBrandGroups([
        { provider: 'OpenAI', models: [deepseekSource, openaiSource, model('qwen3-coder'), model('glm-4.6'), model('mystery-model')] },
        { provider: 'Anthropic', models: [model('claude-opus-4-8')] },
        { provider: 'Gemini', models: [model('gemini-3-pro')] },
    ]);
    assert.deepEqual(groups.map((group) => group.key), ['openai', 'claude', 'gemini', 'deepseek', 'qwen', 'glm', 'other']);
    assert.deepEqual(groups.map((group) => group.label), ['OpenAI', 'Claude', 'Gemini', 'DeepSeek', 'Qwen', 'GLM', '其他']);
    const openai = groups.find((group) => group.key === 'openai');
    assert.deepEqual(openai.models.map((item) => item.model), ['gpt-5.2'], 'the OpenAI bucket holds only OpenAI-brand models');
    const deepseek = groups.find((group) => group.key === 'deepseek');
    assert.deepEqual(deepseek.models.map((item) => item.model), ['deepseek-v4.1-flash']);
    assert.equal(deepseek.models[0].sourceProvider, 'OpenAI', 'the adapter is remembered for a stable key');
    assert.deepEqual(deepseek.models[0].hours, deepseekSource.hours, 'hour buckets are carried over untouched');
    assert.deepEqual(deepseek.models[0].summary, deepseekSource.summary, 'summary data is carried over untouched');
});

test('home: query keys are viewer-scoped and the shared unscoped stats hooks are no longer used', () => {
    const src = read(`${HOME}/use-home-stats.ts`);
    assert.match(src, /useAuthStore\(\(state\) => state\.sessionId\)/);
    const keys = [...src.matchAll(/queryKey: ([^\n]+)/g)].map((match) => match[1]);
    assert.ok(keys.length >= 6, 'all six home queries are present');
    for (const key of keys) assert.match(key, /viewer/, `unscoped home query key: ${key}`);
    for (const file of ['total.tsx', 'activity.tsx', 'chart.tsx', 'rank.tsx', 'model-health.tsx']) {
        const page = read(`${HOME}/${file}`);
        assert.doesNotMatch(page, /\b(useStatsDaily|useStatsHourly|useStatsTotal|useStatsModelRank|useModelHealth)\b/, `${file} still calls an unscoped stats hook`);
        assert.match(page, /from '\.\/use-home-stats'/, `${file} must use the local scoped hooks`);
    }
});

test('home: non-admin sees user cards, not the zeroed global admin stats', () => {
    const src = read(`${HOME}/index.tsx`);
    assert.match(src, /const isAdmin = useAuthStore\(\(state\) => state\.user\?\.role === 'admin'\)/);
    assert.match(src, /\{isAdmin \? <Total \/> : null\}/);
    assert.match(src, /<CheckInCard \/>/);
    assert.match(src, /<CurrentUserLimits \/>/);
    const userCards = src.slice(src.indexOf('<CheckInCard />'), src.indexOf('{isAdmin ? ('));
    assert.match(userCards, /CurrentUserLimits/, 'user cards render for every role');
    for (const adminCard of ['<Activity />', '<ModelHealth />', '<StatsChart />', '<Rank />']) {
        assert.ok(src.includes(adminCard), `${adminCard} still renders for admins`);
    }
    assert.match(src, /\{isAdmin \? \(\s*<>\s*<Activity \/>[\s\S]*<Rank \/>\s*<\/>\s*\) : null\}/, 'the five global stats are admin-only');
});

test('model health page renders brand groups, not the adapter providers array', () => {
    const src = read(`${HOME}/model-health.tsx`);
    assert.match(src, /const groups = useMemo\(\(\) => modelHealthBrandGroups\(data\?\.providers \?\? \[\]\)/);
    assert.match(src, /\{groups\.map\(\(group\) =>/);
    assert.doesNotMatch(src, /\{providers\.map\(/, 'the adapter-group map is gone');
});

test('check-in passes bare amounts; the locale-owned $ renders exactly once at original precision', () => {
    const src = read(`${HOME}/check-in.tsx`);
    assert.match(src, /formatCheckInAmount\(status\.reward_amount\)/);
    assert.match(src, /formatCheckInAmount\(status\.reward_min\)/);
    assert.match(src, /formatCheckInAmount\(status\.reward_max\)/);
    assert.match(src, /formatCheckInAmount\(status\.last_amount\)/);
    assert.match(src, /formatCheckInAmount\(status\.balance\)/);
    assert.match(src, /formatCheckInAmount\(data\.reward\)/);
    assert.doesNotMatch(src, /formatUSD/, 'the component must not add the locale-owned $ again');
    assert.doesNotMatch(src, /reward_amount\s*[*+/]/, 'the reward number must not be converted');

    // Same interpolation next-intl performs: literal locale $ + the bare formatted amount.
    const render = (template, value) => template.replace(/\{amount\}/g, checkInFormat.formatCheckInAmount(value));
    const cases = [
        ['奖励 ${amount}', 12.3456, '奖励 $12.3456'],
        ['獎勵 ${amount}', 1.234567, '獎勵 $1.234567'],
        ['Reward ${amount}', 1.5, 'Reward $1.5'],
        ['已到账 ${amount}', 0.000001, '已到账 $0.000001'],
        ['已到帳 ${amount}', 2.25, '已到帳 $2.25'],
        ['余额 ${amount}', 12.3456, '余额 $12.3456'],
        ['Balance ${amount}', 12.3456, 'Balance $12.3456'],
    ];
    for (const [template, value, expected] of cases) {
        const rendered = render(template, value);
        assert.equal(rendered, expected, `unexpected interpolation: ${rendered}`);
        assert.equal((rendered.match(/\$/g) ?? []).length, 1, `exactly one $: ${rendered}`);
        assert.doesNotMatch(rendered, /\$\$/, `no doubled currency symbol: ${rendered}`);
    }
    const randomRange = `${checkInFormat.formatCheckInAmount(1.5)}-${checkInFormat.formatCheckInAmount(2.5)}`;
    const randomRendered = '奖励 ${amount}'.replace('{amount}', randomRange);
    assert.equal(randomRendered, '奖励 $1.5-2.5', 'random mode preserves both original numbers');
    assert.equal((randomRendered.match(/\$/g) ?? []).length, 1, 'random mode also has exactly one $');
});
