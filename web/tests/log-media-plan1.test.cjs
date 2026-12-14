const assert = require('node:assert/strict');
const { test } = require('node:test');
const { load } = require('./load-typescript.cjs');

const log = 'src/components/modules/log';
const { formatEndpointName } = load(log + '/item/format.ts');
const { humanizeEndpoint } = load(log + '/humanize.ts');

test('日志卡片和详情使用相同的接口名，路径和接口码都能查到中文', () => {
    for (const [key, label] of Object.entries({
        gemini_generate_content: 'Gemini 生成', gemini_stream_generate_content: 'Gemini 流式生成',
        images: '图片生成', images_generations: '图片生成', images_edits: '图片编辑',
        videos: '视频生成', videos_create: '视频生成', videos_poll: '视频进度查询',
    })) {
        assert.equal(formatEndpointName(key), key);
        assert.equal(humanizeEndpoint(key), label);
    }
    assert.equal(humanizeEndpoint(formatEndpointName('/v1/images/edits')), '图片编辑');
    assert.equal(humanizeEndpoint(formatEndpointName('/v1beta/models/gemini:streamGenerateContent?alt=sse')), 'Gemini 流式生成');
});

const hash = 'ab12'.repeat(16);
const local = '/api/v1/log/image/' + hash;

function actions(fetchLogImage) {
    let slot, effect;
    const state = [];
    const { MediaTaskResultActions } = load(log + '/MediaTaskResultActions.tsx', {
        react: {
            useState(initial) {
                const i = slot++;
                return [state[i] ??= initial, (next) => { state[i] = next; }];
            },
            useEffect(fn) { effect = fn; },
        },
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_, key) => key }),
        '@/components/ui/button': { Button: 'Button' },
        '@/components/ui/dialog': { Dialog: 'Dialog', DialogContent: 'DialogContent', DialogHeader: 'DialogHeader', DialogTitle: 'DialogTitle' },
        '@/api/endpoints/log': { fetchLogImage },
    });
    function render(result_url, kind = 'image') {
        slot = 0;
        const tree = MediaTaskResultActions({ task: { result_url, kind, task_id: 'log-7' } });
        if (!tree) return null;
        const [preview, download, , dialog] = tree.props.children;
        const child = dialog.props.children;
        const body = child && child.type(child.props);
        return { preview, download, media: body && body.props.children[1], effect };
    }
    return render;
}

test('站内图片按需鉴权，预览和下载各自释放 Blob，不裸连管理员接口', async (t) => {
    const requests = [], revoked = [], clicked = [];
    let type = '';
    const render = actions(async (id) => { requests.push(id); return new Blob(['image'], { type }); });
    t.mock.method(URL, 'createObjectURL', (blob) => {
        assert.ok(blob instanceof Blob);
        return 'blob:' + requests.length;
    });
    t.mock.method(URL, 'revokeObjectURL', (url) => revoked.push(url));
    const previous = globalThis.document;
    t.after(() => { if (previous) globalThis.document = previous; else delete globalThis.document; });
    globalThis.document = { createElement: () => ({ click() { clicked.push([this.href, this.download]); } }) };

    const { preview, download } = render(local);
    assert.deepEqual(requests, []);
    assert.equal(download.props.href, undefined);
    preview.props.onClick();
    const dialog = render(local);
    assert.equal(dialog.media.props.src, undefined);
    const cleanup = dialog.effect();
    await new Promise(setImmediate);
    assert.equal(render(local).media.props.src, 'blob:1');
    cleanup();
    await download.props.onClick();
    assert.deepEqual(requests, [hash, hash]);
    assert.deepEqual(clicked, [['blob:2', 'moxia-image-' + hash.slice(0, 12) + '.png']]);
    assert.deepEqual(revoked, ['blob:1', 'blob:2']);
    for (const [mime, ext] of [['image/jpeg', 'jpg'], ['image/webp', 'webp'], ['image/gif', 'gif'], ['image/png', 'png']]) {
        type = mime;
        await download.props.onClick();
        assert.deepEqual(clicked.at(-1), [revoked.at(-1), 'moxia-image-' + hash.slice(0, 12) + '.' + ext]);
    }
});

test('不完整 hash 或额外路径不渲染；外链即使长得像站内图也不带鉴权', () => {
    const render = actions(() => assert.fail('外链不应调用 fetchLogImage'));
    for (const url of [local.slice(0, -1), local + '/extra', local + '?id=1']) assert.equal(render(url), null);
    for (const kind of ['image', 'video']) {
        const url = 'https://cdn.example.org' + local;
        const { preview, download } = render(url, kind);
        assert.equal(download.props.children.props.href, url);
        preview.props.onClick();
        const dialog = render(url, kind);
        assert.equal(dialog.effect(), undefined);
        assert.equal(dialog.media.type, kind === 'image' ? 'img' : 'video');
        assert.equal(dialog.media.props.src, url);
    }
});
