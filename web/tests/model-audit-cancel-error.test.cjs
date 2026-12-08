'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const path = require('node:path');
const { load } = require('./load-typescript.cjs');

/**
 * 取消检测任务失败时，任务很可能还在后台跑、还在花钱。
 *
 * Queue（记录页行内取消）和 TasksView（进行中卡片）都要有可见提示，但提示只能
 * 有一份：一次失败弹两条同样是 bug。这里锁住共享的 options 和两个调用点。
 */

const read = (file) => readFileSync(path.join(__dirname, '..', file), 'utf8');

function loadQueue() {
    const toasts = [];
    const toast = new Proxy({}, {
        get: (_target, kind) => (...args) => toasts.push([String(kind), ...args]),
    });
    const jsx = (type, props) => ({ type, props });
    const module = load('src/components/modules/model-audit/Queue.tsx', {
        react: { useState: (initial) => [initial, () => {}] },
        'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
        'next-intl': { useTranslations: () => (key) => key },
        'lucide-react': new Proxy({}, { get: (_target, name) => String(name) }),
        '@/components/ui/button': new Proxy({}, { get: (_target, name) => String(name) }),
        '@/components/common/Toast': { toast },
        '@/lib/utils': { cn: (...args) => args.filter(Boolean).join(' ') },
        '@/api/endpoints/model-audit': {
            useAuditJobs: () => ({ data: [] }),
            useCancelAuditJob: () => ({ mutate: () => {}, isPending: false, variables: undefined }),
            useDeleteAuditJob: () => ({ mutate: () => {}, isPending: false }),
            useDeleteAuditJobs: () => ({ mutate: () => {}, isPending: false }),
            useClearFinishedAuditJobs: () => ({ mutate: () => {}, isPending: false }),
        },
        './QueueRows': { JobRow: () => null },
    });
    return { module, toasts };
}

test('cancel failure is surfaced once with the real API error', () => {
    const { module, toasts } = loadQueue();
    assert.equal(typeof module.cancelFailureOptions, 'function');
    const options = module.cancelFailureOptions();
    assert.equal(typeof options.onError, 'function');
    options.onError(new Error('上游任务已结束'));
    assert.equal(toasts.length, 1, 'exactly one toast per failed cancel');
    assert.equal(toasts[0][0], 'error');
    assert.match(toasts[0][1], /取消/);
    assert.equal(toasts[0][2].description, '上游任务已结束');
});

test('Queue and TasksView both use the shared cancel-failure options', () => {
    const queue = read('src/components/modules/model-audit/Queue.tsx');
    assert.match(queue, /import \{ getApiErrorMessage \} from '\.\.\/\.\.\/\.\.\/api\/error-message'/);
    assert.match(queue, /export function cancelFailureOptions\(\): \{ onError: \(error: unknown\) => void \}/);
    assert.match(queue, /toast\.error\('取消失败，任务可能还在跑', \{ description: getApiErrorMessage\(error\) \}\)/);
    assert.match(queue, /onCancel=\{\(\) => cancelJob\.mutate\(job\.id, cancelFailureOptions\(\)\)\}/);

    const tasks = read('src/components/modules/model-audit/TasksView.tsx');
    assert.match(tasks, /import \{ ModelAuditQueue, cancelFailureOptions \} from '\.\/Queue'/);
    assert.match(tasks, /onCancel=\{\(\) => cancelJob\.mutate\(job\.id, cancelFailureOptions\(\)\)\}/);
    // 两边都只调这一份，不再各自写第二段 toast。
    assert.doesNotMatch(tasks, /toast\.error\(/);
});
