import type { RoutingTrace, RoutingTry } from '@/api/endpoints/routing/types';
import {
    CALLER_COLORS,
    COIN_SVG,
    MAGPIE_FLIER_SVG,
    buildCurvePath,
    buildHubToRowPath,
    buildSubToRowPath,
    callerColor,
    type StageBox,
} from './flight-geometry';
import { WireLayerManager, reduceMotion, type WireStyle } from './flight-wires';

export { CALLER_COLORS, MAGPIE_FLIER_SVG, buildCurvePath, buildHubToRowPath, buildSubToRowPath, callerColor };
export type { StageBox, WireStyle };

export type RoutingFlightEngineOptions = {
    stageEl: HTMLElement;
    wiresSvg: SVGSVGElement;
    flowsSvg: SVGSVGElement;
    skySvg: SVGSVGElement;
    hubEl: HTMLElement;
};
export type LaunchRouteFlightOptions = {
    callerKey: string;
    color: string;
    getRowEl: (channelId: number) => HTMLElement | null;
    onTickCaller?: () => void;
    onTickHub?: () => void;
    onHitChannel?: (channelId: number, badgeText: string) => void;
    savedCostText?: string;
    speed?: number;
};

const NS = 'http://www.w3.org/2000/svg';
const OUT_MS = 1200;
const HOP_MS = 900;
const BACK_MS = 620;
const HOME_MS = 1400;
const HOME_ERR_MS = 1350;
const SETTLE_MS = 220;
const TUCK_MS = 300;
const ALOFT = 8;
const COIN_MS = 1900;

type Leg = { d: string; rev?: boolean };
interface Moving {
    els: SVGPathElement[];
    lens: number[];
    rev: boolean[];
    total: number;
    t0: number;
    ms: number;
    done: () => void;
}
interface FlightState {
    id: number;
    dot: SVGCircleElement;
    bird: SVGGElement | null;
    trace: RoutingTrace;
    cancelled: boolean;
    moving: Moving | null;
    waiters: Array<{ pred: () => boolean; resolve: () => void }>;
}

function trySucceeded(attempt: RoutingTry): boolean {
    if (attempt.status === 'success') return true;
    if (['error', 'skipped', 'circuit_open', 'resting', 'risk_stop'].includes(attempt.status)) return false;
    if (typeof attempt.http_status === 'number' && attempt.http_status > 0) {
        return attempt.http_status >= 200 && attempt.http_status < 300;
    }
    return !attempt.error_msg;
}

function failureBadgeOf(attempt: RoutingTry): string {
    if (typeof attempt.http_status === 'number' && attempt.http_status >= 400) return String(attempt.http_status);
    const status = (attempt.status ?? '').trim();
    return status && status !== 'success' ? status : 'ERR';
}

/** 1:1 移植 Magpie 前景飞行引擎：振翅飞鸟、贝塞尔点运动、故障退回改道与缓存省钱金币。 */
export class RoutingFlightEngine {
    private readonly stageEl: HTMLElement;
    private readonly skySvg: SVGSVGElement;
    private readonly hubEl: HTMLElement;
    private readonly heldGroup: SVGGElement;
    private readonly wireLayer: WireLayerManager;
    private readonly flights = new Map<number, FlightState>();
    private readonly aloft = new Set<SVGGElement>();
    private readonly timers = new Set<ReturnType<typeof setTimeout>>();
    private raf = 0;
    private destroyed = false;
    private visible = true;
    private tuckTimer: ReturnType<typeof setTimeout> | null = null;

    constructor(options: RoutingFlightEngineOptions) {
        this.stageEl = options.stageEl;
        this.skySvg = options.skySvg;
        this.hubEl = options.hubEl;
        this.heldGroup = document.createElementNS(NS, 'g');
        this.heldGroup.setAttribute('class', 'rt-helds');
        this.skySvg.appendChild(this.heldGroup);
        this.wireLayer = new WireLayerManager(
            options.stageEl, options.wiresSvg, options.flowsSvg, options.skySvg, options.hubEl, this.heldGroup
        );
    }

    syncGeometry(
        agentEls: Map<string, HTMLElement>,
        rowEls: Map<string, HTMLElement>,
        foldEls?: Map<string, { el: HTMLElement; parentKey?: string }>,
        activeWires?: Map<string, WireStyle>
    ): void {
        this.wireLayer.syncGeometry(agentEls, rowEls, foldEls, activeWires);
    }

    launchRouteFlight(trace: RoutingTrace, options: LaunchRouteFlightOptions): void {
        if (this.destroyed) return;
        if (this.flights.has(trace.id)) {
            this.updateRoute(trace);
            return;
        }
        const dot = document.createElementNS(NS, 'circle');
        dot.setAttribute('class', 'pkt');
        dot.setAttribute('r', '4.5');
        dot.setAttribute('visibility', 'hidden');
        dot.style.setProperty('--rt-agent', options.color);
        this.skySvg.appendChild(dot);
        const flight: FlightState = { id: trace.id, dot, bird: null, trace, cancelled: false, moving: null, waiters: [] };
        this.flights.set(trace.id, flight);
        void this.run(flight, options).catch(() => undefined).finally(() => this.finishFlight(flight));
    }

    updateRoute(trace: RoutingTrace): void {
        const flight = this.flights.get(trace.id);
        if (!flight) return;
        flight.trace = trace;
        this.wake(flight);
    }

    hasFlight(id: number): boolean {
        return this.flights.has(id);
    }

    setVisible(visible: boolean): void {
        this.visible = visible;
        this.skySvg.classList.toggle('tucked', !visible);
        this.wireLayer.setVisible(visible);
    }

    onScroll(): void {
        if (this.destroyed) return;
        this.skySvg.classList.add('tucked');
        if (this.tuckTimer) clearTimeout(this.tuckTimer);
        this.tuckTimer = setTimeout(() => {
            this.tuckTimer = null;
            if (this.visible) this.skySvg.classList.remove('tucked');
        }, TUCK_MS);
    }

    clearFlights(): void {
        for (const flight of [...this.flights.values()]) this.finishFlight(flight);
        this.heldGroup.replaceChildren();
        for (const el of [...this.skySvg.querySelectorAll('.rt-coin, .via, .rt-flier')]) el.remove();
        this.aloft.clear();
    }

    destroy(): void {
        if (this.destroyed) return;
        this.destroyed = true;
        this.clearFlights();
        if (this.raf) cancelAnimationFrame(this.raf);
        this.raf = 0;
        if (this.tuckTimer) clearTimeout(this.tuckTimer);
        this.tuckTimer = null;
        for (const timer of this.timers) clearTimeout(timer);
        this.timers.clear();
        this.wireLayer.destroy();
        this.heldGroup.remove();
    }

    private scaled(ms: number, options: LaunchRouteFlightOptions): number {
        const speed = options.speed && options.speed > 0 ? options.speed : 1;
        return Math.max(90, Math.round(ms / speed));
    }

    private async run(flight: FlightState, options: LaunchRouteFlightOptions): Promise<void> {
        const agentD = this.wireLayer.agentWire.get(options.callerKey) ?? '';
        let index = 0;
        let fromCaller = true;
        options.onTickCaller?.();
        if (!(flight.trace.tries ?? []).length) {
            flight.bird = this.makeBird('req', options.color);
            await this.flyPath(flight, [{ d: agentD }], this.scaled(BACK_MS, options));
            this.away(flight.bird);
            flight.bird = null;
            await this.parkAtHub(flight, options, () => (flight.trace.tries?.length ?? 0) > 0 || flight.trace.done === true);
            fromCaller = false;
        }
        for (;;) {
            if (this.stopped(flight)) return;
            const trace = flight.trace;
            const tries = trace.tries ?? [];
            if (index >= tries.length) {
                if (trace.done) {
                    await this.returnHome(flight, options, agentD, '', true);
                    return;
                }
                await this.parkAtHub(flight, options, () => (flight.trace.tries?.length ?? 0) > index || flight.trace.done === true);
                fromCaller = false;
                continue;
            }
            const attempt = tries[index];
            const rowEl = options.getRowEl(attempt.channel_id);
            const rowD = rowEl ? (this.wireLayer.wireOf.get(rowEl) ?? '') : '';
            if (!rowD) {
                if (trace.done) {
                    await this.returnHome(flight, options, agentD, '', !trySucceeded(attempt));
                    return;
                }
                await this.parkAtHub(flight, options, () => {
                    const el = options.getRowEl(attempt.channel_id);
                    return (!!el && !!this.wireLayer.wireOf.get(el)) || flight.trace.done === true;
                });
                fromCaller = false;
                continue;
            }
            flight.bird = this.makeBird('req', options.color);
            const legs = fromCaller ? this.legsTo(agentD, rowD) : [{ d: rowD }];
            await this.flyPath(flight, legs, this.scaled(fromCaller ? OUT_MS : HOP_MS, options));
            if (this.stopped(flight)) return;
            if (fromCaller) options.onTickHub?.();
            this.arrive(flight);
            if (attempt.done) await this.delay(this.scaled(SETTLE_MS, options));
            else {
                await this.wait(flight, () => {
                    const item = flight.trace.tries?.[index];
                    return !item || item.done === true || flight.trace.done === true;
                });
            }
            if (this.stopped(flight)) return;
            this.release(flight);
            const current = flight.trace.tries?.[index] ?? attempt;
            if (current.done && trySucceeded(current)) {
                if (!flight.trace.done) await this.wait(flight, () => flight.trace.done === true);
                if (this.stopped(flight)) return;
                await this.returnHome(flight, options, agentD, rowD, false);
                return;
            }
            options.onHitChannel?.(attempt.channel_id, failureBadgeOf(current));
            flight.dot.classList.add('back', 'err');
            flight.dot.setAttribute('r', '4');
            await this.flyPath(flight, [{ d: rowD, rev: true }], this.scaled(BACK_MS, options));
            flight.dot.classList.remove('back', 'err');
            flight.dot.setAttribute('r', '4.5');
            options.onTickHub?.();
            index += 1;
            fromCaller = false;
        }
    }

    private async returnHome(
        flight: FlightState, options: LaunchRouteFlightOptions, agentD: string, rowD: string, failed: boolean
    ): Promise<void> {
        const back = this.makeBird('res', options.color);
        this.away(flight.bird);
        flight.bird = back;
        const via = this.viaPath();
        const legs: Leg[] = [];
        flight.dot.classList.add('back');
        if (failed) flight.dot.classList.add('err');
        flight.dot.setAttribute('r', '4');
        if (rowD) legs.push({ d: rowD, rev: true });
        if (via && rowD) legs.push({ d: via, rev: true });
        if (agentD) legs.push({ d: agentD, rev: true });
        await this.flyPath(flight, legs, this.scaled(failed ? HOME_ERR_MS : HOME_MS, options));
        if (this.stopped(flight)) return;
        this.away(back);
        flight.bird = null;
        options.onTickCaller?.();
        if (!failed && options.savedCostText) this.raiseCoin(options.callerKey, options.savedCostText);
    }

    private legsTo(agentD: string, rowD: string): Leg[] {
        const via = this.viaPath();
        const legs: Leg[] = [];
        if (agentD) legs.push({ d: agentD });
        if (via && agentD) legs.push({ d: via });
        if (rowD) legs.push({ d: rowD });
        return legs;
    }

    private viaPath(): string {
        const hub = this.wireLayer.hub;
        if (!hub?.w) return '';
        return `M${hub.l} ${hub.cy} C${hub.l - 12} ${hub.t - 18} ${hub.r + 12} ${hub.t - 18} ${hub.r} ${hub.cy}`;
    }

    private stopped(flight: FlightState): boolean {
        return flight.cancelled || this.destroyed;
    }

    private async parkAtHub(flight: FlightState, options: LaunchRouteFlightOptions, ready: () => boolean): Promise<void> {
        options.onTickHub?.();
        if (this.holdAtHub(flight)) await this.wait(flight, ready);
        else await this.delay(180);
        this.release(flight);
    }

    private delay(ms: number): Promise<void> {
        return new Promise<void>((resolve) => {
            const timer = setTimeout(() => { this.timers.delete(timer); resolve(); }, ms);
            this.timers.add(timer);
        });
    }

    private flyPath(flight: FlightState, legs: Leg[], ms: number): Promise<void> {
        return new Promise<void>((resolve) => {
            if (this.stopped(flight)) { resolve(); return; }
            const els: SVGPathElement[] = [];
            const lens: number[] = [];
            const rev: boolean[] = [];
            for (const leg of legs) {
                if (!leg.d) continue;
                const el = document.createElementNS(NS, 'path');
                el.setAttribute('class', 'via');
                el.setAttribute('d', leg.d);
                this.skySvg.appendChild(el);
                els.push(el);
                lens.push(el.getTotalLength?.() ?? 0);
                rev.push(!!leg.rev);
            }
            const total = lens.reduce((sum, length) => sum + length, 0);
            if (!total) {
                for (const el of els) el.remove();
                void this.delay(ms).then(resolve);
                return;
            }
            const moving: Moving = { els, lens, rev, total, t0: performance.now(), ms, done: resolve };
            flight.moving = moving;
            this.pose(flight, moving, 0);
            this.kick();
        });
    }

    private pose(flight: FlightState, moving: Moving, progress: number): void {
        const edge = Math.min(6, moving.total / 4);
        const at = edge + progress * (moving.total - 2 * edge);
        const point = this.pointAt(moving, at);
        if (!point) {
            flight.dot.setAttribute('visibility', 'hidden');
            flight.bird?.setAttribute('visibility', 'hidden');
            return;
        }
        flight.dot.setAttribute('cx', point.x.toFixed(1));
        flight.dot.setAttribute('cy', point.y.toFixed(1));
        flight.dot.removeAttribute('visibility');
        const bird = flight.bird;
        if (!bird) return;
        bird.removeAttribute('visibility');
        const before = this.pointAt(moving, Math.max(0, at - 3));
        const after = this.pointAt(moving, Math.min(moving.total, at + 3));
        let vx = before && after ? after.x - before.x : 1;
        const vy = before && after ? after.y - before.y : 0;
        if (Math.abs(vx) + Math.abs(vy) < 0.01) vx = 1;
        const bank = Math.max(-24, Math.min(24, (Math.atan2(vy, Math.abs(vx)) * 180) / Math.PI));
        bird.setAttribute('transform', `translate(${point.x.toFixed(1)} ${point.y.toFixed(1)}) scale(${vx < 0 ? -1 : 1} 1) rotate(${bank.toFixed(1)})`);
    }

    private pointAt(moving: Moving, distance: number): { x: number; y: number } | null {
        let rest = Math.max(0, Math.min(moving.total, distance));
        let index = 0;
        while (index < moving.lens.length - 1 && (rest > moving.lens[index] || !moving.lens[index])) {
            rest -= moving.lens[index];
            index += 1;
        }
        const el = moving.els[index];
        if (!el?.getPointAtLength) return null;
        return el.getPointAtLength(moving.rev[index] ? Math.max(0, moving.lens[index] - rest) : rest);
    }

    private kick(): void {
        if (this.raf || this.destroyed) return;
        this.raf = requestAnimationFrame(this.frame);
    }

    private frame = (time: number): void => {
        this.raf = 0;
        let busy = false;
        for (const flight of this.flights.values()) {
            const moving = flight.moving;
            if (!moving) continue;
            const k = moving.ms > 0 ? Math.min(1, Math.max(0, (time - moving.t0) / moving.ms)) : 1;
            this.pose(flight, moving, (1 - Math.cos(Math.PI * k)) / 2);
            if (k < 1) { busy = true; continue; }
            flight.moving = null;
            for (const el of moving.els) el.remove();
            moving.done();
        }
        if (busy) this.kick();
    };

    private arrive(flight: FlightState): void {
        this.away(flight.bird);
        flight.bird = null;
        flight.dot.classList.add('rt-held');
        this.heldGroup.appendChild(flight.dot);
        this.wireLayer.slowMove();
    }

    private release(flight: FlightState): void {
        flight.dot.classList.remove('rt-held');
        if (flight.dot.parentNode === this.heldGroup) this.skySvg.appendChild(flight.dot);
    }

    private holdAtHub(flight: FlightState): boolean {
        const rect = this.hubEl.getBoundingClientRect();
        const stage = this.stageEl.getBoundingClientRect();
        if (!rect.width) return false;
        flight.dot.setAttribute('cx', (rect.right - stage.left + 6).toFixed(1));
        flight.dot.setAttribute('cy', (rect.top + rect.height / 2 - stage.top).toFixed(1));
        flight.dot.removeAttribute('visibility');
        flight.dot.classList.add('rt-held');
        this.heldGroup.appendChild(flight.dot);
        this.wireLayer.slowMove();
        return true;
    }

    private makeBird(kind: 'req' | 'res', color: string): SVGGElement {
        for (const bird of this.aloft) if (!bird.isConnected) this.aloft.delete(bird);
        const oldest = this.aloft.size >= ALOFT ? this.aloft.values().next().value : undefined;
        if (oldest) this.away(oldest);
        const bird = document.createElementNS(NS, 'g');
        bird.setAttribute('class', `rt-flier ${kind}${reduceMotion() ? ' calm' : ''}`);
        bird.style.setProperty('--rt-agent', color);
        bird.innerHTML = MAGPIE_FLIER_SVG;
        this.skySvg.appendChild(bird);
        this.aloft.add(bird);
        return bird;
    }

    private away(bird: SVGGElement | null): void {
        if (!bird || bird.dataset.gone === '1') return;
        bird.dataset.gone = '1';
        this.aloft.delete(bird);
        const wait = bird.classList.contains('calm') ? 700 : 0;
        const show = setTimeout(() => { this.timers.delete(show); bird.classList.add('away'); }, wait);
        const drop = setTimeout(() => { this.timers.delete(drop); bird.remove(); }, wait + 450);
        this.timers.add(show);
        this.timers.add(drop);
    }

    private raiseCoin(callerKey: string, text: string): void {
        const at = this.wireLayer.agentBoxes.get(callerKey);
        if (!at) return;
        const coin = document.createElementNS(NS, 'g');
        coin.setAttribute('class', `rt-coin${reduceMotion() ? ' calm' : ''}`);
        coin.setAttribute('transform', `translate(${at.cx.toFixed(1)} ${(at.t - 10).toFixed(1)})`);
        coin.innerHTML = COIN_SVG;
        const amount = coin.querySelector('.amt');
        if (amount) amount.textContent = text;
        this.skySvg.appendChild(coin);
        const drop = setTimeout(() => { this.timers.delete(drop); coin.remove(); }, COIN_MS);
        this.timers.add(drop);
    }

    private wait(flight: FlightState, pred: () => boolean): Promise<void> {
        if (this.stopped(flight) || pred()) return Promise.resolve();
        return new Promise<void>((resolve) => flight.waiters.push({ pred, resolve }));
    }

    private wake(flight: FlightState): void {
        const waiting = flight.waiters;
        flight.waiters = [];
        for (const waiter of waiting) {
            if (waiter.pred()) waiter.resolve();
            else flight.waiters.push(waiter);
        }
    }

    private finishFlight(flight: FlightState): void {
        flight.cancelled = true;
        if (flight.moving) {
            for (const el of flight.moving.els) el.remove();
            flight.moving = null;
        }
        this.away(flight.bird);
        flight.bird = null;
        flight.dot.remove();
        this.wake(flight);
        if (this.flights.get(flight.id) === flight) this.flights.delete(flight.id);
    }
}
