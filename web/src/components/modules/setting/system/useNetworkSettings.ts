import { useRef, useState } from 'react';

export function useNetworkSettings() {
    const [proxyUrl, setProxyUrl] = useState('');
    const [trustedProxies, setTrustedProxies] = useState('');
    const [statsSaveInterval, setStatsSaveInterval] = useState('');
    const [corsAllowOrigins, setCorsAllowOrigins] = useState('');
    const [corsInputValue, setCorsInputValue] = useState('');
    const initialProxyUrl = useRef('');
    const initialTrustedProxies = useRef('');
    const initialStatsSaveInterval = useRef('');
    const initialCorsAllowOrigins = useRef('');
    return {
        proxyUrl, setProxyUrl, initialProxyUrl,
        trustedProxies, setTrustedProxies, initialTrustedProxies,
        statsSaveInterval, setStatsSaveInterval, initialStatsSaveInterval,
        corsAllowOrigins, setCorsAllowOrigins, initialCorsAllowOrigins,
        corsInputValue, setCorsInputValue,
    };
}
