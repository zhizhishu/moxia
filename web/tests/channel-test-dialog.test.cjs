'use strict';

// Run from web/: node --test tests/channel-test-dialog.test.cjs
// Channel-test dialog: per-endpoint prompts/stream flags, result tables, Scheme A
// mismatch switch, and the 390px static layout guard. Harness lives in
// channel-test-harness.test.cjs.
const test = require('node:test');
const assert = require('node:assert/strict');
const {
    dialogHarness, savedChannel, find, text, CHAT_MODEL, MODERATION_MODEL, EMBEDDING_MODEL,
    LONG_EMBEDDING_MODEL, LONG_SINGLE_TOKEN_MODEL, requestModels, jobWrite, rowTexts,
    collectLeaves, assertShrinkable, assertSelfBreakable,
} = require('./channel-test-harness.test.cjs');

test('dialog mixed tests send per-endpoint prompts and show sanitized image evidence', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.respond(async () => ({ results: [{ success: true, duration_ms: 20, upstream_path: 'https://upstream.example/v1/images/generations?token=private', response_preview: 'IMAGE_OK https://upstream.example/result.png token=private' }] }));
    h.render(); h.choice('Image Generation').props.onClick(); h.render();
    assert.equal(h.writes.length, 0);
    await h.run().props.onClick();
    h.render();
    const image = h.writes.find((request) => request.endpoint === 'openai_images_generations');
    const response = h.writes.find((request) => request.endpoint === 'openai_responses');
    assert.equal(image.prompt, 'a cute cat');
    assert.equal(image.stream, false);
    assert.match(response.prompt, /算式/);
    assert.equal(response.stream, true);
    assert.ok(h.writes.every((request) => request.test_upstream_endpoint === true));
    assert.match(text(h.tree()), /实际路径：\/v1\/images\/generations/);
    assert.match(text(h.tree()), /IMAGE_OK/);
    assert.doesNotMatch(text(h.tree()), /upstream\.example|private/);
});

test('same-mounted dialog keeps reopen choice but resets on type and id changes; selections lock during run', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render(); h.choice('Responses').props.onClick(); h.choice('Image Generation').props.onClick(); h.render();
    await h.run().props.onClick(); h.render();
    assert.ok(find(h.tree(), (node) => node.type === 'TableRow').length > 0);
    h.props.open = false; h.render(); h.props.open = true; h.render();
    assert.equal(h.choice('Image Generation').props['aria-pressed'], true);
    h.props.channel = { ...h.props.channel, type: 2 }; h.render();
    assert.equal(h.choice('Claude Messages').props['aria-pressed'], true);
    assert.equal(h.choice('Image Generation').props['aria-pressed'], false);
    assert.equal(find(h.tree(), (node) => node.type === 'TableRow').length, 0);
    const running = h.run().props.onClick(); h.render();
    assert.equal(h.choice('Chat').props.disabled, true);
    assert.equal(h.choice('sample-model').props.disabled, true);
    await running;
    assert.equal(h.writes.at(-1).endpoint, 'anthropic_messages');
    h.props.channel = { ...h.props.channel, id: 2 }; h.render();
    assert.equal(find(h.tree(), (node) => node.type === 'TableRow').length, 0);
});

test('switching Responses channel to Claude uses Claude test identity and sends chosen endpoint', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render(); h.choice('Responses').props.onClick(); h.choice('Claude Messages').props.onClick(); h.render();
    assert.match(text(h.tree()), /claude fixture/);
    assert.doesNotMatch(text(h.tree()), /codex fixture/);
    await h.run().props.onClick();
    assert.equal(h.writes[0].endpoint, 'anthropic_messages');
    assert.equal(h.writes[0].test_upstream_endpoint, true);
});


/* ---------------------- 对话框（多端点 × 多模型） ---------------------- */

test('dialog sends dedicated models to the selected dialogue endpoint and warns (Scheme A)', async () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.respond(async () => ({ results: [{ success: true, duration_ms: 20, upstream_path: 'https://upstream.example/v1/responses?token=private' }] }));
    h.render();
    // #93 原样：默认只选第一个（对话）模型
    assert.equal(h.choice(CHAT_MODEL).props['aria-pressed'], true);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], false);
    // 全选是 ui Button（不是胶囊），走单独的 selectAll 契约。
    h.selectAll().props.onClick();
    h.render();
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);

    // 只提示、不改路由：点名模型 + 推荐接口；按钮点下去才改选择。
    assert.match(text(h.tree()), /以下模型与部分所选接口可能不匹配，可能被上游拒绝（仅提示，不会自动改发）/);
    assert.match(text(h.tree()), /推荐接口：OpenAI Moderation（\/v1\/moderations）。/);
    assert.ok(h.mismatchSwitch(), '提示里必须有一颗显式切换按钮');
    assert.match(text(h.mismatchSwitch()), /^改用 OpenAI Moderation 测这 1 个模型$/);

    await h.run().props.onClick();
    h.render();

    // 🔴 直接运行：两条都发 openai_responses（没有偷偷改投）。
    assert.equal(h.writes.length, 2, '两个模型各一发');
    assert.ok(h.writes.every((request) => request.endpoint === 'openai_responses'), '专用模型绝不许被改投');
    assert.ok(jobWrite(h.writes, 'openai_responses', MODERATION_MODEL), '审查模型照人选的 Responses 发');
    assert.ok(h.writes.every((request) => request.stream === true), 'Responses 渠道恒流式');
    assert.match(jobWrite(h.writes, 'openai_responses', MODERATION_MODEL).prompt, /算式/);

    // 结果表如实显示真正发过的组合（Responses × 两个模型），路径已脱敏。
    const rows = rowTexts(h.tree());
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(MODERATION_MODEL)), '结果表要如实显示 Responses × 审查模型');
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(CHAT_MODEL)));
    assert.match(text(h.tree()), /实际路径：\/v1\/responses/);
    assert.doesNotMatch(text(h.tree()), /upstream\.example|private/);
    assert.match(text(h.tree()), /测试选中（2 组端点/);
});

test('dialog stream lock follows the selected endpoint, not an inferred one (Scheme A)', () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.choice(CHAT_MODEL).props.onClick();        // 取消对话模型
    h.choice(MODERATION_MODEL).props.onClick();  // 只留审查模型
    h.render();
    // 勾的还是 Responses（恒流式）：开关必须按它算，不许因为“模型像审查”就改成关。
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, true, '锁的判据是勾选的 Responses，不是推断出来的 moderations');
    assert.equal(toggle.props.disabled, true, 'Responses 恒流式：开关仍锁死');
    assert.match(text(h.tree()), /responses 恒流式返回，不能关闭/);
    assert.doesNotMatch(text(h.tree()), /仅支持非流式返回/, '没选专用端点就不许宣称非流式');
    // 提示同时在：审查模型确实会被发到 responses 上。
    assert.match(text(h.tree()), /可能被上游拒绝/);
    // 身份按选中的 Responses 算（codex），不会只剩 generic。
    assert.match(text(h.tree()), /codex fixture/);
    assert.match(text(h.tree()), /测试选中（1 组端点/);
});

test('dialog mismatch switch narrows endpoints and models without sending anything until run', async () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.selectAll().props.onClick();
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);

    const button = h.mismatchSwitch();
    assert.ok(button, '提示里必须有一颗显式切换按钮');
    assert.equal(button.props.disabled, false);
    button.props.onClick();
    assert.equal(h.writes.length, 0, '点切换按钮本身不许发任何请求');
    h.render();

    // 一键切换：端点只剩 openai_moderations，模型只剩 omni-moderation-latest。
    assert.equal(h.choice('OpenAI Moderation').props['aria-pressed'], true);
    assert.equal(h.choice('Responses').props['aria-pressed'], false);
    assert.equal(h.choice(MODERATION_MODEL).props['aria-pressed'], true);
    assert.equal(h.choice(CHAT_MODEL).props['aria-pressed'], false);
    // 换完就不再是不匹配（提示消失），流式开关按 moderations 锁死为关。
    assert.doesNotMatch(text(h.tree()), /可能被上游拒绝/);
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, false, '审查端点恒非流式：开关显示关');
    assert.equal(toggle.props.disabled, true, '没有可控端点：开关禁用');
    assert.match(text(h.tree()), /审查接口仅支持非流式返回，已自动关闭流式/);
    assert.match(text(h.tree()), /测试选中（1 组端点/);

    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1, '切完只有 1 组端点×模型');
    assert.equal(h.writes[0].endpoint, 'openai_moderations');
    assert.deepEqual(requestModels(h.writes[0]), [MODERATION_MODEL]);
    assert.equal(h.writes[0].stream, false, '审查端点必须 stream:false');
});

test('dialog locks each dedicated non-stream endpoint to stream:false on Responses and Anthropic channels', async () => {
    const channels = [
        { type: 1, defaultLabel: 'Responses' },
        { type: 2, defaultLabel: 'Claude Messages' },
    ];
    for (const { type, defaultLabel } of channels) {
        for (const label of ['Embeddings', 'OpenAI Decisions', 'OpenAI Moderation', 'Jev (SystemOne)']) {
            const h = dialogHarness(savedChannel({ type }));
            h.render();
            h.choice(defaultLabel).props.onClick(); // 关掉默认对话端点，只留这一个专用端点
            h.choice(label).props.onClick();
            h.render();
            const toggle = h.streamSwitch();
            assert.equal(toggle.props.checked, false, `${label} @ type ${type} 开关应显示关`);
            assert.equal(toggle.props.disabled, true, `${label} @ type ${type} 开关应禁用`);
            // 纯非流式说明：必须含「非流式」，且不许出现「真开真关」这句谎。
            assert.match(text(h.tree()), /仅支持非流式返回，已自动关闭流式/, `${label} @ type ${type} 说明要如实`);
            assert.doesNotMatch(text(h.tree()), /真开真关/, `${label} @ type ${type} 不许说可控`);
            await h.run().props.onClick();
            h.render();
            assert.equal(h.writes.length, 1, `${label} @ type ${type} 只发一发`);
            assert.equal(h.writes[0].stream, false, `${label} @ type ${type} 每次请求都要 stream:false`);
        }
    }
});

test('dialog keeps the streaming image endpoint a real stream job and does not lock it off', async () => {
    const h = dialogHarness(savedChannel({ type: 1 }));
    h.render();
    h.choice('Responses').props.onClick();
    h.choice('Streaming Image Generation').props.onClick();
    h.render();
    // 真正的流式端点：开关不能显示成「关」，否则和实际发出去的 stream:true 相反。
    assert.equal(h.streamSwitch().props.checked, true, '流式出图必须显示为流式');
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].endpoint, 'openai_images_generations_stream');
    assert.equal(h.writes[0].stream, true, '流式出图必须真发 stream:true');
    assert.equal(h.writes[0].prompt, 'a cute cat');
});

test('dialog keeps the stream switch usable when a controllable chat endpoint is mixed in', async () => {
    const h = dialogHarness(savedChannel({ type: 0 }));
    h.render();
    // 默认 Chat（可控）+ Embeddings（固定非流式）
    h.choice('Embeddings').props.onClick();
    h.render();
    assert.equal(h.streamSwitch().props.disabled, false, '混有可控端点时开关要能按');
    h.toggleStream(false);
    h.render();
    assert.equal(h.streamSwitch().props.checked, false);
    await h.run().props.onClick();
    h.render();
    const chatOff = jobWrite(h.writes, 'openai_chat', 'sample-model');
    const embeddingJob = jobWrite(h.writes, 'openai_embeddings', 'sample-model');
    assert.ok(chatOff && embeddingJob, '两个端点各一发');
    assert.equal(chatOff.stream, false, 'chat 端点真关');
    assert.equal(embeddingJob.stream, false, '嵌入端点无论如何都非流式');

    // 开回去再跑一轮：chat 真开，嵌入仍是 false。
    h.toggleStream(true);
    h.render();
    await h.run().props.onClick();
    h.render();
    const chats = h.writes.filter((request) => request.endpoint === 'openai_chat');
    const embeddings = h.writes.filter((request) => request.endpoint === 'openai_embeddings');
    assert.equal(chats.at(-1).stream, true, 'chat 端点真开');
    assert.equal(embeddings.at(-1).stream, false, '嵌入端点仍是 false');
});

test('batch verdict uses actual results, not successful promise settlement', async () => {
    for (const [responses, kind] of [
        [[{ success: false }], 'error'],
        [[null], 'error'],
        [[new Error('network')], 'error'],
        [[{ success: true }, { success: false }], 'warning'],
        [[{ success: false, attempts: [{ status: 'skipped' }] }], 'warning'],
        [[{ success: true, response_kind: 'tool_call' }], 'warning'],
        [[{ success: true }], 'success'],
    ]) {
        const h = dialogHarness(savedChannel({ type: 1, model: CHAT_MODEL, selected_models: [CHAT_MODEL] }));
        let cursor = 0;
        h.respond(() => {
            const result = responses[cursor++];
            if (result instanceof Error) throw result;
            return { results: result ? [result] : [] };
        });
        h.render();
        h.repeatInput().props.onChange({ target: { value: String(responses.length) } });
        h.render();
        await h.run().props.onClick();
        assert.equal(cursor, responses.length);
        assert.deepEqual(h.toasts.map((event) => event.kind), [kind]);
    }
});

test('dialog summary mode (repeat 2) lists the really requested endpoint and preserves repeat semantics', async () => {
    const h = dialogHarness(savedChannel({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    h.repeatInput().props.onChange({ target: { value: '2' } });
    h.render();
    // 重复次数旁的总数按真实组合算：1 组 × 2 轮 = 2 次请求（不是勾选数 × 轮次）。
    assert.match(text(h.tree()), /共 2 次请求/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 2, '重复 2 次 = 2 个请求');
    // 照人选的 Responses 发，不因模型像审查而改投；汇总模式仍不逐条写审计日志。
    assert.ok(h.writes.every((request) => request.endpoint === 'openai_responses'));
    assert.ok(h.writes.every((request) => request.stream === true), 'Responses 渠道恒流式');
    assert.ok(h.writes.every((request) => request.audit_log === false), '汇总模式不逐条写审计日志');
    const rows = rowTexts(h.tree());
    const responseRows = rows.filter((row) => row.includes('Responses'));
    assert.equal(responseRows.length, 1, '汇总行显示真实端点（一个模型就一行）');
});

test('dialog sends two jobs and keeps the warning when Responses and Moderation are both checked', async () => {
    // Scheme A：两条都要发（Responses 上那条是真实风险），绝不合并/去重/改投。
    const h = dialogHarness(savedChannel({ type: 1, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
    h.render();
    h.choice('OpenAI Moderation').props.onClick();
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    assert.equal(h.choice('OpenAI Moderation').props['aria-pressed'], true);
    // 审查模型仍会被发到 responses 上 → 照样提示。
    assert.match(text(h.tree()), /可能被上游拒绝/);
    assert.match(text(h.tree()), /测试选中（2 组端点/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 2, '两个端点各一发');
    const responses = jobWrite(h.writes, 'openai_responses', MODERATION_MODEL);
    const moderations = jobWrite(h.writes, 'openai_moderations', MODERATION_MODEL);
    assert.ok(responses, 'Responses 那一发必须真的发出去');
    assert.ok(moderations, '显式选的 Moderation 也发');
    assert.equal(responses.stream, true);
    assert.equal(moderations.stream, false, '审查端点恒非流式');
    // 混测说明：固定流 + 专用非流接口。
    assert.match(text(h.tree()), /专用非流接口（图片 \/ Embeddings \/ 审查 \/ 决策）自动非流式/);
    const rows = rowTexts(h.tree());
    assert.ok(rows.some((row) => row.includes('Responses') && row.includes(MODERATION_MODEL)));
    assert.ok(rows.some((row) => row.includes('OpenAI Moderation') && row.includes(MODERATION_MODEL)));
});

test('dialog keeps the embedding model on the selected Responses endpoint and warns with an Embeddings switch', async () => {
    const h = dialogHarness(savedChannel({ type: 1, model: EMBEDDING_MODEL, selected_models: [EMBEDDING_MODEL] }));
    h.render();
    assert.equal(h.choice('Responses').props['aria-pressed'], true);
    // 勾的是 Responses（恒流式）：开关按勾选端点显示为开、锁死；不因模型像嵌入就改成关。
    const toggle = h.streamSwitch();
    assert.equal(toggle.props.checked, true, '锁的判据是勾选的 Responses');
    assert.equal(toggle.props.disabled, true);
    assert.match(text(h.tree()), /responses 恒流式返回，不能关闭/);
    // 提示按嵌入端点分组，带真实路径与一键切换按钮。
    assert.match(text(h.tree()), /推荐接口：Embeddings（\/v1\/embeddings）。/);
    assert.match(text(h.mismatchSwitch()), /^改用 Embeddings 测这 1 个模型$/);
    await h.run().props.onClick();
    h.render();
    assert.equal(h.writes.length, 1);
    assert.equal(h.writes[0].endpoint, 'openai_responses', '不许把嵌入模型偷偷改投到 /v1/embeddings');
    assert.equal(h.writes[0].stream, true);
    assert.match(jobWrite(h.writes, 'openai_responses', EMBEDDING_MODEL).prompt, /算式/);
    assert.ok(rowTexts(h.tree()).some((row) => row.includes('Responses') && row.includes(EMBEDDING_MODEL)));
});

test('dialog keeps Claude and Gemini dialogue endpoints literal for dedicated models', async () => {
    // Scheme A：四种对话端点都照人选的发；不配流式锁的渠道（gemini）也不能被误伤成非流式。
    for (const { type, label, endpoint } of [
        { type: 2, label: 'Claude Messages', endpoint: 'anthropic_messages' },
        { type: 3, label: 'Gemini', endpoint: 'gemini_generate_content' },
    ]) {
        const h = dialogHarness(savedChannel({ type, model: MODERATION_MODEL, selected_models: [MODERATION_MODEL] }));
        h.render();
        assert.equal(h.choice(label).props['aria-pressed'], true, `type ${type} 默认勾的就是对话端点`);
        assert.match(text(h.tree()), /可能被上游拒绝/, `type ${type} 必须提示`);
        await h.run().props.onClick();
        h.render();
        assert.equal(h.writes.length, 1, `type ${type} 只发一发`);
        assert.equal(h.writes[0].endpoint, endpoint, `type ${type} 的对话端点必须原样发`);
        assert.equal(h.writes[0].stream, true, `type ${type} 恒流式（claude cloak=auto / gemini 默认开）`);
    }
});

/**
 * 390px 只能静态看树/class，**不许**冒充浏览器实测。
 *
 * 四件事在这里守着：
 *   1. 对话框里不许出现放不进 390px 的固定像素宽度（对话框本身是 100vw-1rem）；
 *   2. 不匹配提示（琥珀色）必须能收缩 + 换行：它点名了哪些模型会被发到当前对话接口上，
 *      一旦 nowrap 就会把整个对话框顶出屏，手机上等于没有提示；
 *   3. 一键切换按钮用的是 shared Button，基样式带 overflow-hidden whitespace-nowrap 与固定
 *      高度，必须自己覆盖成 h-auto + whitespace-normal，否则长端点名会被裁掉而不是换行；
 *   4. 长厂商模型名 / 长单 token 模型在提示里和在模型胶囊行里都不许把宽度顶死。
 */
test('390px layout: no oversized fixed widths; mismatch alert and switch button can shrink and wrap', () => {
    const h = dialogHarness(savedChannel({
        type: 1,
        model: `${CHAT_MODEL},${LONG_EMBEDDING_MODEL},${LONG_SINGLE_TOKEN_MODEL},${MODERATION_MODEL}`,
        selected_models: [CHAT_MODEL, LONG_EMBEDDING_MODEL, LONG_SINGLE_TOKEN_MODEL, MODERATION_MODEL],
    }));
    h.render();
    h.selectAll().props.onClick();
    h.render();

    const fixedWidths = [];
    for (const node of find(h.tree(), () => true)) {
        const cls = String(node.props?.className ?? '');
        for (const match of cls.matchAll(/(?:^|\s)(?:min-)?w-\[(\d+)px\]/g)) fixedWidths.push([Number(match[1]), cls]);
    }
    for (const [width, cls] of fixedWidths) {
        assert.ok(width <= 374, `固定宽度 ${width}px 放不进 390px 屏（对话框 100vw-1rem）：${cls}`);
    }

    // 琥珀色提醒容器**自己**必须带全 min-w-0 / max-w-full / break-words。
    // 不能只靠下面的 assertShrinkable：它只要求「祖先链里有人写了这三个 token 之一」，
    // 而标题 / 分组行 / 模型名三个子节点各自都带 break-words，所以「根本身漏写 break-words」
    // 这种回归照样能通过。这里直接找出那个容器并把三个 token 钉死在它自己的 class 上。
    const amberContainers = find(h.tree(), (node) => {
        const cls = String(node.props?.className ?? '');
        return /\bbg-amber-500\/10\b/.test(cls) && /\bborder-amber-500\/40\b/.test(cls);
    });
    assert.equal(amberContainers.length, 1, '琥珀色不匹配提醒容器必须唯一（就是运行键上方那一块）');
    const amberRoot = amberContainers[0];
    const amberClass = String(amberRoot.props.className);
    assert.match(amberClass, /\bborder-amber-500\/40\b/, '找错了节点：它必须是琥珀色提醒容器');
    assert.match(text(amberRoot), /可能被上游拒绝/, '找错了节点：容器里要有那句「可能被上游拒绝」说明');
    for (const token of ['min-w-0', 'max-w-full', 'break-words']) {
        assert.ok(
            new RegExp(`(^|\\s)${token}(\\s|$)`).test(amberClass),
            `琥珀色提醒容器自身必须声明 ${token}（实际：${amberClass}）`,
        );
    }
    assert.doesNotMatch(amberClass, /\bwhitespace-nowrap\b/, '提醒容器自己不许 nowrap');
    // 两个分组的一键切换按钮都必须在这块容器内部（提示与按钮同属一个可收缩的盒子）。
    assert.equal(
        find(amberRoot, (node) => node.type === 'Button' && text(node).startsWith('改用')).length,
        2,
        '两个分组的一键切换按钮必须都在提醒容器内',
    );

    // 不匹配提示本身（标题 + 分组行 + 模型名）必须能收缩换行。
    assertShrinkable(collectLeaves(h.tree(), (node) => /可能被上游拒绝/.test(text(node))), '不匹配提示标题');
    assertShrinkable(collectLeaves(h.tree(), (node) => /推荐接口：/.test(text(node))), '不匹配提示分组行');
    assertShrinkable(
        collectLeaves(h.tree(), (node) => text(node) === LONG_EMBEDDING_MODEL),
        '提示里的长模型名',
    );

    // 一键切换按钮：基样式是 overflow-hidden + whitespace-nowrap + 固定高度，必须被显式覆盖。
    const switchButtons = h.mismatchSwitches();
    assert.equal(switchButtons.length, 2, '两个不匹配分组各一颗切换按钮');
    for (const button of switchButtons) {
        const cls = String(button.props.className);
        assert.match(cls, /\bwhitespace-normal\b/, '按钮必须覆盖基样式的 whitespace-nowrap');
        assert.match(cls, /\bh-auto\b/, '按钮必须覆盖基样式的固定高度（h-8 / h-9）');
        assert.match(cls, /\bbreak-words\b/, '按钮文字要能断行');
        assert.doesNotMatch(cls, /\bwhitespace-nowrap\b/, '按钮自己不许声明 nowrap');
        assertShrinkable([{ node: button, chain: [cls] }], '一键切换按钮');
    }

    // 模型胶囊行：必须能换行，胶囊自己不许 nowrap（长名字不许把行顶宽）。
    const pillRow = find(h.tree(), (node) => /\bmax-h-40\b/.test(String(node.props?.className ?? '')))[0];
    assert.ok(pillRow, '模型胶囊行必须存在');
    assert.match(String(pillRow.props.className), /\bflex-wrap\b/, '模型胶囊行必须能换行');
    const longPill = h.choice(LONG_EMBEDDING_MODEL);
    assert.ok(longPill, '长厂商模型也是可选胶囊');
    assert.doesNotMatch(String(longPill.props.className), /\bwhitespace-nowrap\b/, '模型胶囊不许 nowrap');

    // 审查 D4：上面这些只保证「整颗胶囊能换行」，断不了胶囊内部的单 token。
    // 长单 token 的胶囊必须自己就 min-w-0 + max-w-full + 明确 anywhere 断词。
    assert.ok(LONG_SINGLE_TOKEN_MODEL.length >= 100, 'fixture 必须含 >=100 字符的长 token');
    assert.doesNotMatch(LONG_SINGLE_TOKEN_MODEL, /[-/\s]/, 'fixture 必须没有 - / 空白可供自然断行');
    assertSelfBreakable(h.choice(LONG_SINGLE_TOKEN_MODEL), '长单 token 模型胶囊');
    // 提示里的模型名同样不能只靠父容器：它自己就要能任意断词。
    for (const { node } of collectLeaves(h.tree(), (node) => text(node) === LONG_EMBEDDING_MODEL)) {
        assertSelfBreakable(node, '长厂商模型（提示里的 li / 模型胶囊）');
    }
});
