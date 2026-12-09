import {
    buildCurvePath,
    buildHubToRowPath,
    buildSubToRowPath,
    type StageBox,
} from './flight-geometry';

const NS = 'http://www.w3.org/2000/svg';
const SLOW_EVERY = 1000 / 15;

export type WireStyle = { color: string; live: boolean; lit: boolean; rest: boolean };

export function reduceMotion(): boolean {
    return typeof window !== 'undefined' && !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
}

export function breatheOpacity(now: number): string {
    return (1 - 0.55 * (1 - Math.cos((2 * Math.PI * (now % 1200)) / 1200)) / 2).toFixed(3);
}

/**
 * 负责 3 层 SVG 的几何测绘、静态/点亮连线 (.rt-wires)、
 * 以及 15fps 独立 GPU 合成层 (.rt-flows) 与呼吸等待点的驱动。
 */
export class WireLayerManager {
    private readonly stageEl: HTMLElement;
    private readonly wiresSvg: SVGSVGElement;
    private readonly flowsSvg: SVGSVGElement;
    private readonly skySvg: SVGSVGElement;
    private readonly hubEl: HTMLElement;
    private readonly heldGroup: SVGGElement;
    private readonly wires = new Map<string, SVGPathElement>();
    private readonly copies = new Map<string, SVGPathElement>();
    readonly wireOf = new Map<HTMLElement, string>();
    readonly agentWire = new Map<string, string>();
    readonly agentBoxes = new Map<string, StageBox>();
    hub: StageBox | null = null;

    private slowTimer: ReturnType<typeof setInterval> | null = null;
    private destroyed = false;
    private visible = true;

    constructor(
        stageEl: HTMLElement,
        wiresSvg: SVGSVGElement,
        flowsSvg: SVGSVGElement,
        skySvg: SVGSVGElement,
        hubEl: HTMLElement,
        heldGroup: SVGGElement
    ) {
        this.stageEl = stageEl;
        this.wiresSvg = wiresSvg;
        this.flowsSvg = flowsSvg;
        this.skySvg = skySvg;
        this.hubEl = hubEl;
        this.heldGroup = heldGroup;
    }

    syncGeometry(
        agentEls: Map<string, HTMLElement>,
        rowEls: Map<string, HTMLElement>,
        foldEls?: Map<string, { el: HTMLElement; parentKey?: string }>,
        activeWires?: Map<string, WireStyle>
    ): void {
        if (this.destroyed) return;
        const stage = this.stageEl.getBoundingClientRect();
        if (!stage.width || !stage.height) return;
        const boxes = new Map<HTMLElement, StageBox>();
        const seen = new Set<string>();
        const folds = new Map<string, StageBox>();
        const box = (el: HTMLElement): StageBox => {
            const found = boxes.get(el);
            if (found) return found;
            const rect = el.getBoundingClientRect();
            const l = rect.left - stage.left;
            const t = rect.top - stage.top;
            const next: StageBox = {
                l, t, r: l + rect.width, b: t + rect.height,
                w: rect.width, h: rect.height, cx: l + rect.width / 2, cy: t + rect.height / 2,
            };
            boxes.set(el, next);
            return next;
        };
        const hub = (this.hub = box(this.hubEl));
        const agents = new Map<string, StageBox>();
        const rows = new Map<string, StageBox>();
        let bottom = hub.b;
        agentEls.forEach((el, key) => {
            const at = box(el);
            agents.set(key, at);
            this.agentBoxes.set(key, at);
            bottom = Math.max(bottom, at.b);
        });
        rowEls.forEach((el, key) => rows.set(key, box(el)));
        foldEls?.forEach((entry, key) => folds.set(key, box(entry.el)));
        const viewBox = `0 0 ${stage.width} ${stage.height}`;
        for (const svg of [this.wiresSvg, this.flowsSvg, this.skySvg]) {
            if (svg.getAttribute('viewBox') !== viewBox) svg.setAttribute('viewBox', viewBox);
        }
        agents.forEach((at, key) => {
            seen.add(`agent:${key}`);
            const d = hub.l > at.r
                ? buildCurvePath(at.r, at.cy, (at.r + hub.l) / 2, hub.l, hub.cy)
                : `M${at.cx} ${at.b} L${hub.cx} ${hub.t}`;
            this.agentWire.set(key, d);
            this.writeWire(`agent:${key}`, d, activeWires?.get(`agent:${key}`));
        });
        rows.forEach((at, key) => {
            seen.add(`row:${key}`);
            this.writeWire(`row:${key}`, buildHubToRowPath(hub, at, bottom), activeWires?.get(`row:${key}`), rowEls.get(key));
        });
        foldEls?.forEach((entry, key) => {
            seen.add(`fold:${key}`);
            const rowBox = folds.get(key) ?? box(entry.el);
            const parentBox = entry.parentKey ? folds.get(entry.parentKey) : undefined;
            const d = parentBox ? buildSubToRowPath(parentBox, rowBox) : buildHubToRowPath(hub, rowBox, bottom);
            this.writeWire(`fold:${key}`, d, activeWires?.get(`fold:${key}`), entry.el);
        });
        for (const [key, path] of this.wires) {
            if (!seen.has(key)) {
                path.remove();
                this.wires.delete(key);
            }
        }
        this.syncFlows(activeWires);
        this.slowMove();
    }

    setVisible(visible: boolean): void {
        this.visible = visible;
        if (visible) this.slowMove();
        else this.stopSlow();
    }

    slowMove(): void {
        if (this.slowTimer || this.destroyed || !this.visible) return;
        if (!this.copies.size && !this.heldGroup.childElementCount) return;
        this.slowTick();
        this.slowTimer = setInterval(this.slowTick, SLOW_EVERY);
    }

    stopSlow(): void {
        if (!this.slowTimer) return;
        clearInterval(this.slowTimer);
        this.slowTimer = null;
        this.flowsSvg.style.removeProperty('--rt-dash');
        this.flowsSvg.style.removeProperty('opacity');
        this.heldGroup.style.removeProperty('opacity');
    }

    destroy(): void {
        this.destroyed = true;
        this.stopSlow();
        this.copies.forEach((copy) => copy.remove());
        this.copies.clear();
        this.wires.forEach((wire) => wire.remove());
        this.wires.clear();
    }

    private writeWire(key: string, d: string, style?: WireStyle, el?: HTMLElement): void {
        let path = this.wires.get(key);
        if (!path) {
            path = document.createElementNS(NS, 'path');
            this.wiresSvg.appendChild(path);
            this.wires.set(key, path);
        }
        if (path.getAttribute('d') !== d) path.setAttribute('d', d);
        path.classList.toggle('live', !!style?.live);
        path.classList.toggle('lit', !!style?.lit);
        path.classList.toggle('rest', !!style?.rest);
        if (style?.color) path.style.setProperty('--rt-agent', style.color);
        else path.style.removeProperty('--rt-agent');
        if (el) this.wireOf.set(el, d);
    }

    private syncFlows(activeWires?: Map<string, WireStyle>): void {
        const live = new Set<string>();
        activeWires?.forEach((style, key) => {
            const source = style.live ? this.wires.get(key) : undefined;
            if (!source?.getAttribute('d')) return;
            live.add(key);
            let copy = this.copies.get(key);
            if (!copy) {
                copy = document.createElementNS(NS, 'path');
                this.flowsSvg.appendChild(copy);
                this.copies.set(key, copy);
            }
            if (copy.getAttribute('d') !== source.getAttribute('d')) copy.setAttribute('d', source.getAttribute('d') ?? '');
            if (style.color) copy.style.setProperty('--rt-agent', style.color);
            else copy.style.removeProperty('--rt-agent');
            source.classList.add('flown');
        });
        for (const [key, copy] of this.copies) {
            if (!live.has(key)) {
                copy.remove();
                this.copies.delete(key);
                this.wires.get(key)?.classList.remove('flown');
            }
        }
    }

    private slowTick = (): void => {
        const live = this.copies.size > 0;
        const held = this.heldGroup.childElementCount > 0;
        if ((!live && !held) || this.destroyed) {
            this.stopSlow();
            return;
        }
        const now = performance.now();
        if (live) {
            if (reduceMotion()) {
                this.flowsSvg.style.opacity = breatheOpacity(now);
                this.flowsSvg.style.removeProperty('--rt-dash');
            } else {
                this.flowsSvg.style.setProperty('--rt-dash', `${((-(now % 700) / 700) * 8).toFixed(2)}px`);
                this.flowsSvg.style.removeProperty('opacity');
            }
        }
        if (held) this.heldGroup.style.opacity = breatheOpacity(now);
        else this.heldGroup.style.removeProperty('opacity');
    };
}
