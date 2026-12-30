// Treat a gateway request ID as an opaque decimal string. Channel numbers and
// upstream IDs still belong to the existing free-text search.
const limit = '9223372036854775807';
export function validLogID(raw: string) {
    return /^[1-9]\d{0,18}$/.test(raw) && (raw.length < limit.length || raw <= limit);
}

export function pastedLogID(raw: string): string | undefined {
    const text = raw.trim();
    if (/^#\d+$/.test(text)) return validLogID(text.slice(1)) ? text.slice(1) : undefined;
    const hits = new Set<string>();
    // Parse our public error suffix, copied request header, or a standalone
    // label, not upstream_request_id / arbitrary JSON fields or a numeric substring.
    const pattern = /(?:^|\(|（|\n)\s*(?:request[ _-]id|x-request-id|请求(?:编号|号|\s*ID))\s*[:：]\s*([0-9]+)\s*(?=$|[）)\r\n])/gi;
    for (const match of text.matchAll(pattern)) {
        if (!validLogID(match[1])) return;
        hits.add(match[1]);
    }
    if (hits.size === 1) return [...hits][0];
}
