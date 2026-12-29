// 配置保存队列：同一时刻最多一个保存在途，后面的按 FIFO 串行补发。连点两个开关时
// 第二次的 updater 拿到的 prev 就是第一次的 next，不会再拿旧草稿互相覆盖。
//
// 全同步（不用 Promise / 微任务）：页面的 setSetting.mutate 回调与测试替身都是同步调用的，
// 队列必须能在 enqueue 当场发起第一次保存、并在 done 里同步推进下一个，否则「刚点完就断言
// 已发出」的契约测不到。

export type SaveDone = (ok: boolean, invalidatePending?: boolean) => void;
export type SaveRunner<T> = (next: T, done: SaveDone) => void;
export type ConfigSaveQueue<T> = {
    /** 预演：按 enqueue 的同一口径算 next，不入队、不改状态（页面先拿它过保存闸门）。 */
    peek(updater: (prev: T) => T, base: T): T;
    /** 入队并立即返回 next；保存严格 FIFO 串行，同一时刻最多一个在途。 */
    enqueue(updater: (prev: T) => T, base: T, run: SaveRunner<T>): T;
    /** 还有在途或排队的保存。 */
    busy(): boolean;
    /** 最新状态（最后一次 enqueue 的 next；尾部失败回退后为最后确认值）。 */
    latest(): T | undefined;
};

type QueuedSave<T> = { next: T; run: SaveRunner<T> };

export function createConfigSaveQueue<T>(): ConfigSaveQueue<T> {
    let confirmed: T | undefined;
    let latest: T | undefined;
    let running = false;
    const waiting: QueuedSave<T>[] = [];
    // 底稿：忙时用队列的最新状态（后来的改动必须叠在前一次之上），空闲时才看调用方的草稿。
    const basis = (base: T): T => (running && latest !== undefined ? latest : base);
    const start = (next: T, run: SaveRunner<T>) => {
        running = true;
        let settled = false;
        run(next, (ok, invalidatePending = false) => {
            // 每个 done 只生效一次：重复/迟到的回调不能把假成功写进 confirmed。
            if (settled) return;
            settled = true;
            if (ok) confirmed = next;
            running = false;
            // A stale edition invalidates the assumptions of every queued mutation.
            if (invalidatePending) waiting.length = 0;
            const queued = waiting.shift();
            if (queued) {
                start(queued.next, queued.run);
                return;
            }
            // 尾部失败：回到最后一个确认值，界面不能停在没存进去的草稿上。
            if (!ok) latest = confirmed;
        });
    };
    return {
        peek: (updater, base) => updater(basis(base)),
        enqueue(updater, base, run) {
            // 空闲入队：调用方的草稿就是当前已确认值（下一次尾部失败要回到这里）。
            if (!running) confirmed = base;
            const next = updater(basis(base));
            // latest 只在这里推进：start 也可能是从等待队列里启动的较旧任务，在那里写 latest
            // 会把后来的改动倒退回去（A/B/C 三连点时 latest 被拉回 AB，再点 D 就丢 C）。
            latest = next;
            if (running) {
                waiting.push({ next, run });
                return next;
            }
            start(next, run);
            return next;
        },
        busy: () => running || waiting.length > 0,
        latest: () => latest,
    };
}
