import type { StateStorage } from 'zustand/middleware';

/**
 * 浏览器持久层的唯一实现：任何一次读写都不许把页面打挂。
 * - 没有 window（SSR / Node）时读返回 null、写直接忽略：服务端进程不留任何状态，
 *   免得某个请求实例化一次 auth store 就把它的 token 带进下一个请求；
 * - 浏览器正常路径只认 localStorage，所以别的标签页登出后这里立刻读到新值，不吃旧缓存；
 * - 一旦某次操作抛错（隐私模式、策略禁用、配额满、只读），这个实例整体切到内存并保持：
 *   写盘失败的那次改动仍在本会话生效，删除用 null 墓碑，已删掉的 token 不会被旧盘值复活。
 */
export function createSafeStorage(): StateStorage {
    const memory = new Map<string, string | null>();
    let degraded = false;

    const disk = (): Storage | null => {
        if (degraded || typeof window === 'undefined') return null;
        try {
            return window.localStorage;
        } catch {
            // 隐私模式 / 被策略禁用：连 window.localStorage 这个 getter 都会抛。
            degraded = true;
            return null;
        }
    };

    const cached = (name: string): string | null => memory.get(name) ?? null;

    return {
        getItem: (name) => {
            const storage = disk();
            if (!storage) return cached(name);
            try {
                const value = storage.getItem(name);
                // 成功读到的值（含 null）也进内存：降级后沿用最后一次跨标签页看到的值，不回放旧值。
                memory.set(name, value);
                return value;
            } catch {
                degraded = true;
                return cached(name);
            }
        },
        setItem: (name, value) => {
            if (typeof window === 'undefined') return;
            memory.set(name, value);
            const storage = disk();
            if (!storage) return;
            try {
                storage.setItem(name, value);
            } catch {
                // 配额满 / 只读：本次不落盘，本会话内的值照常生效。
                degraded = true;
            }
        },
        removeItem: (name) => {
            if (typeof window === 'undefined') return;
            memory.set(name, null);
            const storage = disk();
            if (!storage) return;
            try {
                storage.removeItem(name);
            } catch {
                degraded = true;
            }
        },
    };
}
