import { useEffect, useRef, useState } from 'react';
import { SettingKey, useSettingList } from '@/api/endpoints/setting';

// 后端种子值 "0" = 永久保留；缺这个键（旧库/旧版接口）时也按 0 显示，不把「永久」渲染成空框。
const DEFAULT_STATS_KEEP_PERIOD = '0';

export function useNetworkSettings() {
    const { data: settings } = useSettingList();
    const [proxyUrl, setProxyUrl] = useState('');
    const [trustedProxies, setTrustedProxies] = useState('');
    const [statsSaveInterval, setStatsSaveInterval] = useState('');
    const [statsKeepPeriod, setStatsKeepPeriod] = useState(DEFAULT_STATS_KEEP_PERIOD);
    const [corsAllowOrigins, setCorsAllowOrigins] = useState('');
    const [corsInputValue, setCorsInputValue] = useState('');
    const initialProxyUrl = useRef('');
    const initialTrustedProxies = useRef('');
    const initialStatsSaveInterval = useRef('');
    const initialStatsKeepPeriod = useRef(DEFAULT_STATS_KEEP_PERIOD);
    const initialCorsAllowOrigins = useRef('');
    // 只在已确认的服务端值变化时回灌：30 秒轮询回来的同值不覆盖正在编辑的草稿。
    useEffect(() => {
        const row = settings?.find(s => s.key === SettingKey.StatsKeepPeriod);
        if (!row) return;
        const value = row.value.trim() || DEFAULT_STATS_KEEP_PERIOD;
        if (value === initialStatsKeepPeriod.current) return;
        initialStatsKeepPeriod.current = value;
        queueMicrotask(() => setStatsKeepPeriod(value));
    }, [settings]);
    return {
        proxyUrl, setProxyUrl, initialProxyUrl,
        trustedProxies, setTrustedProxies, initialTrustedProxies,
        statsSaveInterval, setStatsSaveInterval, initialStatsSaveInterval,
        statsKeepPeriod, setStatsKeepPeriod, initialStatsKeepPeriod,
        corsAllowOrigins, setCorsAllowOrigins, initialCorsAllowOrigins,
        corsInputValue, setCorsInputValue,
    };
}
