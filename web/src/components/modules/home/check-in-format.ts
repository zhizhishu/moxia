/**
 * Check-in amounts are USD values rendered by locale strings that already carry the `$`
 * literal, e.g. `奖励 ${amount}`. Pass the bare formatted number only: the component must
 * never add a second currency symbol, and must not change the backend value (no FX/points
 * conversion). Precision matches the previous Home display: up to six fractional digits.
 */
export function formatCheckInAmount(value?: number): string {
    if (typeof value !== 'number' || Number.isNaN(value)) return '0';
    return new Intl.NumberFormat(undefined, {
        maximumFractionDigits: 6,
    }).format(value);
}
