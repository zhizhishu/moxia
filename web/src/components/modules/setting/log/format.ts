export function formatBytes(bytes: number): string {
    if (!Number.isFinite(bytes) || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let value = bytes;
    let unitIndex = 0;
    while (value >= 1024 && unitIndex < units.length - 1) {
        value /= 1024;
        unitIndex += 1;
    }
    const digits = value >= 100 || unitIndex === 0 ? 0 : value >= 10 ? 1 : 2;
    return `${value.toFixed(digits)} ${units[unitIndex]}`;
}

// 「记录发给上游的实际请求」(upstream_request_body_log_enabled) 在后端用 SettingGetInt
// (strconv.Atoi) 读取、非 0 即开。所以这里必须读写 "1"/"0"：写 "true" 会被后端
// 解析失败而当成关闭。读取时也按同一规则解释，界面显示与后端实际行为保持一致。
export function parseUpstreamRequestBodyLog(value: string | undefined): boolean {
    const trimmed = (value ?? '').trim();
    if (!/^[+-]?\d+$/.test(trimmed)) return false;
    return Number.parseInt(trimmed, 10) !== 0;
}

export function formatUpstreamRequestBodyLog(enabled: boolean): string {
    return enabled ? '1' : '0';
}
