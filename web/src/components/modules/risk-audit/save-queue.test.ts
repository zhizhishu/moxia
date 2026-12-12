import { test } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- node --test 原生类型剥离要求显式 .ts 扩展名，tsconfig 未开 allowImportingTsExtensions
import { createConfigSaveQueue } from './save-queue.ts';

type Draft = { a: boolean; b: boolean; text: string };
type TextDraft = { text: string };
type Done = (ok: boolean) => void;
type Step = { next: Draft; done: Done };
type Runner = (next: Draft, done: Done) => void;

const draft = (): Draft => ({ a: false, b: false, text: '' });

/** 记录每次 run 的 next 与 done，由用例自己按顺序回调 done（模拟请求成功/失败）。 */
function recorder(): { runs: Step[]; run: Runner } {
    const runs: Step[] = [];
    const run: Runner = (next, done) => { runs.push({ next, done }); };
    return { runs, run };
}

test('a fresh queue is idle and has no latest', () => {
    const queue = createConfigSaveQueue<Draft>();
    assert.equal(queue.busy(), false);
    assert.equal(queue.latest(), undefined);
});

test('two fast enqueues: one in flight only, the second updater sees the first next', () => {
    const queue = createConfigSaveQueue<Draft>();
    const rec = recorder();
    const base = draft();

    const first = queue.enqueue((prev) => ({ ...prev, a: true }), base, rec.run);
    // 第二次调用时传进来的 base 是页面手上的旧草稿：忙时必须忽略它。
    const second = queue.enqueue((prev) => ({ ...prev, b: true }), { ...base, text: 'stale' }, rec.run);

    assert.equal(rec.runs.length, 1, '第一个还在途，第二个只能排队');
    assert.deepEqual(first, { a: true, b: false, text: '' });
    assert.deepEqual(second, { a: true, b: true, text: '' }, '第二次叠在第一次的 next 上，不是拿旧草稿互相覆盖');
    assert.equal(queue.busy(), true);

    rec.runs[0].done(true);
    assert.equal(rec.runs.length, 2, '前一个 done 之后同步启动下一个');
    assert.deepEqual(rec.runs[1].next, { a: true, b: true, text: '' }, 'payload 同时包含两次改动');
    assert.equal(queue.busy(), true);

    rec.runs[1].done(true);
    rec.runs[1].done(true);
    assert.equal(rec.runs.length, 2, '重复 done 不会再启动什么');
    assert.equal(queue.busy(), false);
    assert.deepEqual(queue.latest(), { a: true, b: true, text: '' });
});

test('idle saves use the caller base, a busy queue chains from latest', () => {
    const queue = createConfigSaveQueue<Draft>();
    const rec = recorder();
    const base = { a: false, b: false, text: 'draft' };

    assert.deepEqual(queue.peek((prev) => ({ ...prev, text: prev.text + '!' }), base), { a: false, b: false, text: 'draft!' });
    assert.equal(queue.latest(), undefined, 'peek 只算不写');

    queue.enqueue((prev) => ({ ...prev, a: true }), base, rec.run);
    const chained = queue.enqueue((prev) => ({ ...prev, text: prev.text + '?' }), { a: false, b: false, text: 'ignored' }, rec.run);
    assert.deepEqual(chained, { a: true, b: false, text: 'draft?' }, '忙时底稿是队列的 latest，不是新传的 base');
});

test('tail failure reverts latest to the last confirmed value', () => {
    const queue = createConfigSaveQueue<Draft>();
    const rec = recorder();
    const base = draft();

    queue.enqueue((prev) => ({ ...prev, a: true }), base, rec.run);
    rec.runs[0].done(true);
    const confirmed = { a: true, b: false, text: '' };
    assert.deepEqual(queue.latest(), confirmed, '成功后 confirmed 就是该次 next');

    // 页面第二次保存时手上的草稿就是上一次真存下去的那份。
    queue.enqueue((prev) => ({ ...prev, b: true }), confirmed, rec.run);
    assert.equal(queue.busy(), true);
    assert.deepEqual(queue.latest(), { a: true, b: true, text: '' });
    rec.runs[1].done(false);
    assert.equal(queue.busy(), false);
    assert.deepEqual(queue.latest(), confirmed, '尾部失败回退到最后确认值，不留在没存进去的草稿上');
});

test('a mid-queue failure keeps latest and still runs the queued save', () => {
    const queue = createConfigSaveQueue<Draft>();
    const rec = recorder();
    const base = draft();

    queue.enqueue((prev) => ({ ...prev, a: true }), base, rec.run);
    queue.enqueue((prev) => ({ ...prev, b: true }), base, rec.run);

    rec.runs[0].done(false);
    assert.equal(rec.runs.length, 2, '非尾部失败，后面排队的照常执行');
    assert.deepEqual(rec.runs[1].next, { a: true, b: true, text: '' }, '排队时 payload 已含前一次的改动，保留 latest');
    assert.deepEqual(queue.latest(), { a: true, b: true, text: '' });
});

test('three fast clicks: latest survives a save started from the waiting queue', () => {
    const queue = createConfigSaveQueue<TextDraft>();
    const runs: { next: TextDraft; done: Done }[] = [];
    const run = (next: TextDraft, done: Done) => { runs.push({ next, done }); };
    const base: TextDraft = { text: '' };

    // 空闲时连点三下：只有 A 在途，B、C 排队，latest 已经是最后的 ABC。
    queue.enqueue((prev) => ({ text: prev.text + 'a' }), base, run);
    queue.enqueue((prev) => ({ text: prev.text + 'b' }), base, run);
    queue.enqueue((prev) => ({ text: prev.text + 'c' }), base, run);
    assert.equal(runs.length, 1, '三连点只发出一次保存');
    assert.equal(queue.latest()?.text, 'abc', 'latest 是最后一次 enqueue 的 next');

    runs[0].done(true);
    assert.equal(runs.length, 2, 'done 后同步启动排队中的保存');
    assert.equal(runs[1].next.text, 'ab', '第二个 payload 是 AB');
    assert.equal(queue.latest()?.text, 'abc', 'latest 仍是 ABC，没被 AB 拉回去');

    let prevSeen = '';
    const fourth = queue.enqueue((prev) => { prevSeen = prev.text; return { text: prev.text + 'd' }; }, base, run);
    assert.equal(prevSeen, 'abc', 'D 的 updater 拿到的 prev 是 ABC');
    assert.equal(fourth.text, 'abcd', 'D 叠加后是 ABCD');

    // 依次落定：payload 只能按 A→AB→ABC→ABCD 走，服务端最后也含 C、D。
    runs[1].done(true);
    runs[2].done(true);
    runs[3].done(true);
    assert.deepEqual(runs.map((step) => step.next.text), ['a', 'ab', 'abc', 'abcd'], 'payload 依次是 A、AB、ABC、ABCD');
    assert.equal(queue.busy(), false);
    assert.equal(queue.latest()?.text, 'abcd');
});

test('a done counts once: a late success cannot fake-confirm a failed save', () => {
    const queue = createConfigSaveQueue<Draft>();
    const rec = recorder();
    const base = { a: false, b: false, text: 'confirmed' };

    queue.enqueue((prev) => ({ ...prev, a: true }), base, rec.run);
    queue.enqueue((prev) => ({ ...prev, b: true }), base, rec.run);

    rec.runs[0].done(false);
    rec.runs[0].done(true);
    assert.equal(rec.runs.length, 2);

    rec.runs[1].done(false);
    assert.equal(queue.busy(), false);
    assert.deepEqual(queue.latest(), base, '一次都没确认成功：回到入队时的底稿（重复 done 没被算成成功）');
});
