// Run from web/: node --test tests/channel-plan-api-audit.test.cjs
//
// 渠道 × 方案在 API 层的三条口径（非 UI）：
//   1 列表 select()：后端给 null / 缺字段 / 乱序重复 → 前端恒为升序去重的 number[]
//   2 复制渠道：克隆载荷不带 access_plan_ids（复制不替用户决定挂哪些档，与 name_copy 同一条规矩）
//   3 新建渠道成功后必须让方案列表失效：新建时可以顺手绑方案，方案页的路由/成员是后端重建的，
//      不刷新就会拿着旧的 member_channel_ids 显示
//
// 1 与 2 是运行时行为（真跑 hooks 的 select / mutationFn）；
// 3 是源码结构守卫：这一行很容易在后续重构里被顺手删掉，而它是方案页数据会不会变陈旧的唯一保证。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

const read = (rel) => fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
const apiTypes = load('src/api/endpoints/channel/hooks/types.ts');
const amount = (value) => ({ raw: value, formatted: { value: String(value), unit: '' } });

test('列表 select()：access_plan_ids 一律归一成升序去重数组（null/缺失都不炸）', () => {
    const { useChannelList } = load('src/api/endpoints/channel/hooks/list.ts', {
        '@tanstack/react-query': { useQuery: (options) => options },
        '../client': { apiClient: { get: async () => [] } },
        './types': apiTypes,
        '@/lib/utils': {
            formatCount: (value) => amount(value ?? 0),
            formatMoney: (value) => amount(value ?? 0),
            formatTime: (value) => amount(value ?? 0),
        },
    });
    const select = useChannelList().select;
    const row = (extra) => ({
        id: 7, name: 'x', type: 0, stats: {
            input_token: 1, output_token: 2, input_cost: 0, output_cost: 0,
            request_success: 1, request_failed: 0, wait_time: 0,
        }, keys: [], base_urls: [], custom_header: [], ...extra,
    });
    const out = select([
        row({ access_plan_ids: [3, 1, 1] }),
        row({ access_plan_ids: null }),
        row({}),
        row({ access_plan_ids: [] }),
    ]);
    assert.deepEqual(out.map((item) => item.raw.access_plan_ids), [[1, 3], [], [], []]);
    assert.ok(out.every((item) => Array.isArray(item.raw.access_plan_ids)), '恒为数组，不是 null/undefined');
});

test('复制渠道：克隆载荷不带 access_plan_ids（复制不等于复制绑定）', async () => {
    const posted = [];
    const client = {
        getQueryData: () => [{ id: 1, name: 'Upstream' }],
        invalidateQueries: () => {},
    };
    const { useCopyChannel } = load('src/api/endpoints/channel/hooks/mutations.ts', {
        '@tanstack/react-query': { useMutation: (options) => options, useQueryClient: () => client },
        '../client': { apiClient: { post: async (url, body) => { posted.push({ url, body }); return { id: 2 }; } } },
        '@/api/error-message': { getApiErrorMessage: (e, fallback) => (e && typeof e === 'object' && 'message' in e ? String(e.message) : (fallback ?? 'error')) },
        '@/components/common/Toast': { toast: { success() {}, error() {} } },
        '@/lib/logger': { logger: { log() {}, error() {} } },
        '@/lib/channel-capabilities': load('src/lib/channel-capabilities.ts'),
        './types': apiTypes,
    });
    const channel = {
        id: 1, name: 'Upstream', type: 0, enabled: true, priority: 0, max_concurrent: 0,
        rpm_limit: 0, tpm_limit: 0, queue_size: 0, queue_timeout_ms: 0, key_select_strategy: 0,
        disable_circuit_breaker: false, race_mode: false, race_key_concurrency: 2, race_delay_ms: 0,
        base_urls: [{ url: 'https://example.com', delay: 0 }],
        keys: [{ id: 3, enabled: true, channel_key: 'sk-fixture-copy-1234', remark: '' }],
        model: 'gpt-4o', custom_model: '', discovered_models: [], selected_models: ['gpt-4o'],
        anthropic_context_1m: false, thinking_to_content: false, capabilities: [], proxy: false,
        auto_sync: false, custom_header: [], cloak: { mode: 'auto', profile_id: 0, shape: '' },
        channel_proxy: '', param_override: '', match_regex: '',
        openai_chat_path: '', openai_models_path: '', openai_embeddings_path: '', openai_images_path: '',
        model_mapping: {},
        // 源渠道绑了方案：克隆里**不**跟着发，避免复制出一个用户没确认过的绑定
        access_plan_ids: [2, 5],
    };
    const copied = await useCopyChannel().mutationFn(channel);
    assert.equal(posted.length, 1);
    assert.equal(posted[0].url, '/api/v1/channel/create');
    assert.equal(Object.hasOwn(posted[0].body, 'access_plan_ids'), false, '复制不发绑定');
    assert.equal(posted[0].body.name, 'Upstream_copy');
    assert.equal(posted[0].body.enabled, false, '复制默认停用（既有规矩）');
    assert.equal(copied.newName, 'Upstream_copy');
});

test('Channel 类型：access_plan_ids 是前端恒数组字段，服务端形状允许 null/缺省', () => {
    const source = read('src/api/endpoints/channel/hooks/types.ts');
    const channelBody = source.slice(source.indexOf('export type Channel = {'), source.indexOf('// Internal type: backend may return null'));
    assert.match(channelBody, /access_plan_ids: number\[\];/, '客户端 Channel 恒为数组');
    const serverBody = source.slice(source.indexOf('export type ChannelServer ='), source.indexOf('export type CreateChannelRequest'));
    assert.match(serverBody, /access_plan_ids\?: number\[\] \| null;/, '服务端可能不给或给 null');
    assert.match(source, /export function normalizePlanIds\(ids: readonly number\[\] \| null \| undefined\): number\[\]/);
});

test('新建渠道成功后要刷新方案列表（新建会带绑定，成员/路由由后端重建）', () => {
    const source = read('src/api/endpoints/channel/hooks/mutations.ts');
    const create = source.slice(source.indexOf('export function useCreateChannel'), source.indexOf('export function useCopyChannel'));
    assert.match(create, /invalidateQueries\(\{ queryKey: \['channels', 'list'\] \}\)/);
    assert.match(create, /invalidateQueries\(\{ queryKey: \['access-plans', 'list'\] \}\)/,
        '新建可以带 access_plan_ids，后端会重建方案成员/路由，方案页必须失效重拉');
    // 对照：复制/更新/删除/启用早就都有这条；新建是后来补上的，这里连同它们一起钉死
    for (const fn of ['useCopyChannel', 'useUpdateChannel', 'useDeleteChannel', 'useEnableChannel']) {
        const start = source.indexOf(`export function ${fn}`);
        const nextFn = source.indexOf('\nexport function ', start + 1);
        const body = nextFn === -1 ? source.slice(start) : source.slice(start, nextFn);
        assert.match(body, /\['access-plans', 'list'\]/, `${fn} 必须失效方案列表`);
    }
});
