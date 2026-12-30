import type { PetReply } from './assistant';

export type ChatProgress = { text: string; reads: string[] };
export type OnProgress = (progress: ChatProgress) => void;

// A streamed prefix is for display only. Neither a partial reply nor a read
// notification is a completed turn, an authorized draft or a write receipt.
export async function consumeChat(response: Response, signal: AbortSignal, publish: OnProgress): Promise<PetReply> {
    const type = response.headers.get('content-type')?.split(';')[0].trim().toLowerCase();
    if (type !== 'application/x-ndjson' || !response.body) throw new Error('Expected assistant stream');
    const reader = response.body.getReader();
    const decoder = new TextDecoder('utf-8', { fatal: true });
    let result: PetReply | undefined;
    let progress: ChatProgress = { text: '', reads: [] };
    let buffer = '', bytes = 0;
    const frame = (line: string) => {
        if (!line.trim()) return;
        if (result) throw new Error('Unexpected event after completion');
        const item = JSON.parse(line);
        switch (item?.type) {
            case 'delta':
                if (typeof item.text !== 'string') throw new Error('Invalid reply fragment');
                progress = { ...progress, text: progress.text + item.text };
                break;
            case 'read':
                if (typeof item.label !== 'string' || !item.label.trim() || item.label.length > 120 || progress.reads.length >= 3) {
                    throw new Error('Invalid read event');
                }
                progress = { ...progress, reads: [...progress.reads, item.label] };
                break;
            case 'done':
                if (typeof item.result?.reply !== 'string' || !item.result.reply.trim()) throw new Error('Missing assistant reply');
                result = item.result;
                return;
            case 'error':
                throw new Error('Assistant stream interrupted');
            default:
                throw new Error('Invalid assistant event');
        }
        publish(progress);
    };
    const abort = () => { void reader.cancel().catch(() => undefined); };
    signal.addEventListener('abort', abort, { once: true });
    try {
        for (;;) {
            signal.throwIfAborted();
            const part = await reader.read();
            signal.throwIfAborted();
            bytes += part.value?.byteLength ?? 0;
            if (bytes > 2 * 1024 * 1024) throw new Error('Oversized assistant response');
            buffer += decoder.decode(part.value, { stream: !part.done });
            const lines = buffer.split('\n');
            buffer = lines.pop() ?? '';
            for (const line of lines) {
                signal.throwIfAborted();
                frame(line);
            }
            if (part.done) break;
        }
        if (buffer.trim()) frame(buffer);
        signal.throwIfAborted();
        if (!result) throw new Error('Incomplete assistant response');
        return result;
    } catch (error) {
        abort();
        throw error;
    } finally {
        signal.removeEventListener('abort', abort);
        reader.releaseLock();
    }
}
