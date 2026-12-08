/**
 * MCP 复制出去的地址前缀。
 *
 * `NEXT_PUBLIC_API_BASE_URL` 的三种形态都要照顾到：
 *  - 空或 `.`（默认，前后端同源）：用当前页面的 origin；
 *  - 绝对地址（前后端分域部署）：原样用它，绝不把面板自己的域名拼进去；
 *  - 相对路径（反向代理前缀）：接在当前 origin 后面，保留前缀。
 *
 * origin 在服务端渲染阶段为空字符串，此时只有绝对地址能算出来——复制按钮
 * 会一直禁用，直到挂载后拿到真实 origin。
 */
const ABSOLUTE_URL = /^[a-z][a-z0-9+.-]*:\/\//i;

export function mcpEndpointBase(origin: string, apiBase: string | undefined): string {
    const relative = (apiBase ?? '').trim().replace(/^(\.\/)+/, '').replace(/\/+$/, '');
    if (!relative || relative === '.') return origin;
    if (ABSOLUTE_URL.test(relative)) return relative;
    if (!origin) return '';
    return `${origin}${relative.startsWith('/') ? '' : '/'}${relative}`;
}

/** 客户端要填的 MCP 服务地址；算不出来时返回空串，调用方据此禁用复制。 */
export function mcpServerUrl(origin: string, apiBase: string | undefined): string {
    const base = mcpEndpointBase(origin, apiBase);
    return base ? `${base}/mcp` : '';
}
