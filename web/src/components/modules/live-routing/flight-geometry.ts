/**
 * 舞台几何与静态矢量常量（移植 Magpie Routing 舞台）：
 * 与飞行状态机拆开，保证单文件体量受控且几何逻辑可单独单测。
 */
export const MAGPIE_FLIER_SVG =
    '<g class="rt-lift"><g transform="scale(1.2) translate(-6.5 3.2)">'
    + '<path class="wing far" d="M-14.5 -3.4C-16.5 -9.5 -14.2 -15 -8.6 -18.6C-9.4 -12.6 -9.6 -7.4 -9.2 -3.2Z"/>'
    + '<path class="tail" d="M-31.5 3.1L-18.6 -1.8L-17.4 1.2L-30.8 4.6Z"/>'
    + '<ellipse class="body" cx="-12.2" cy="-1.4" rx="7.6" ry="3.9"/>'
    + '<ellipse class="belly" cx="-12.8" cy="0.4" rx="4.3" ry="1.6"/>'
    + '<circle class="body" cx="-4.9" cy="-3.7" r="3.1"/>'
    + '<path class="body" d="M-2.3 -4.8L1.4 -3.3L-2.3 -2.2Z"/>'
    + '<g class="wing near"><path d="M-15.6 -3.2C-17.8 -10.2 -15.2 -16.4 -8.4 -20.4C-9.3 -13.6 -9.4 -7.8 -8.8 -2.8Z"/>'
    + '<path class="bar" d="M-14.6 -5.6C-15.4 -10.4 -13.8 -14.4 -10.4 -17.2"/></g>'
    + '</g></g>';

export const COIN_SVG =
    '<g class="rt-coin-up"><g class="face"><circle r="7.5"/><circle class="rim" r="5.6"/>'
    + '<text class="sign" y="3.2">$</text></g><text class="amt" x="12" y="3.8"></text></g>';

/** 调用方色环：只用 Moxia 主题变量，深浅色由 CSS 换。 */
export const CALLER_COLORS: readonly string[] = [
    'var(--rt-c1)',
    'var(--rt-c2)',
    'var(--rt-c3)',
    'var(--rt-c4)',
    'var(--rt-c5)',
    'var(--rt-c6)',
];

/** 同一个键永远同色：稳定哈希，不随列表顺序变。 */
export function callerColor(key: string): string {
    let hash = 0;
    for (let index = 0; index < key.length; index += 1) {
        hash = (hash * 31 + key.charCodeAt(index)) >>> 0;
    }
    return CALLER_COLORS[hash % CALLER_COLORS.length];
}

type Point = [number, number];

/** 原版 S 曲线：按约 1000px 切等距小段，避免 WebKit 描边超长曲线掉帧。 */
export function buildCurvePath(x0: number, y0: number, mx: number, x3: number, y3: number): string {
    let a: Point = [x0, y0];
    let b: Point = [mx, y0];
    let c: Point = [mx, y3];
    const d: Point = [x3, y3];
    const lerp = (p: Point, q: Point, at: number): Point => [p[0] + (q[0] - p[0]) * at, p[1] + (q[1] - p[1]) * at];
    let path = `M${x0} ${y0}`;
    for (let n = Math.min(64, Math.ceil(Math.abs(y3 - y0) / 1000)); n > 1; n -= 1) {
        const at = 1 / n;
        const ab = lerp(a, b, at);
        const bc = lerp(b, c, at);
        const cd = lerp(c, d, at);
        const abc = lerp(ab, bc, at);
        const bcd = lerp(bc, cd, at);
        const mid = lerp(abc, bcd, at);
        path += ` C${ab[0]} ${ab[1]} ${abc[0]} ${abc[1]} ${mid[0]} ${mid[1]}`;
        a = mid;
        b = bcd;
        c = cd;
    }
    return `${path} C${b[0]} ${b[1]} ${c[0]} ${c[1]} ${x3} ${y3}`;
}

/** 舞台盒子：坐标相对舞台左上角。 */
export type StageBox = { l: number; t: number; r: number; b: number; w: number; h: number; cx: number; cy: number };

/** 网关节点 → 渠道行：宽屏走 S 曲线到行左缘；窄屏从网关下沿绕左侧折线通道。 */
export function buildHubToRowPath(hubBox: StageBox, rowBox: StageBox, srcsBottom: number): string {
    if (rowBox.l > hubBox.r) {
        return buildCurvePath(hubBox.r, hubBox.cy, (hubBox.r + rowBox.l) / 2, rowBox.l, rowBox.cy);
    }
    const x = rowBox.l - 12;
    const y = Math.max(hubBox.b, srcsBottom - 8);
    return `M${hubBox.cx} ${hubBox.b} L${hubBox.cx} ${y} C${hubBox.cx} ${y + 22} ${x} ${y + 2} ${x} ${y + 24}`
        + ` L${x} ${rowBox.cy - 10} Q${x} ${rowBox.cy} ${rowBox.l} ${rowBox.cy}`;
}

/** 折叠组里的子行：从组头右下方引短折线到自己那一行。 */
export function buildSubToRowPath(parentBox: StageBox, rowBox: StageBox): string {
    const x = parentBox.l + 9;
    return `M${parentBox.l} ${parentBox.cy} Q${x} ${parentBox.cy} ${x} ${parentBox.cy + 9}`
        + ` L${x} ${rowBox.cy - 9} Q${x} ${rowBox.cy} ${rowBox.l} ${rowBox.cy}`;
}
