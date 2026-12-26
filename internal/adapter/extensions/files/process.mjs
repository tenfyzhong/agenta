import { spawn } from 'node:child_process';

export const deliveryID = (text) => /^Agenta delivery ([a-zA-Z0-9]+)\./.exec(text)?.[1];

export function run(args, input, signal) {
    return new Promise((resolve, reject) => {
        const child = spawn(process.env.AGENTA_BIN || 'agenta', args, {
            stdio: ['pipe', 'pipe', 'ignore'],
            signal,
            timeout: 65000,
        });
        const buffers = [];
        let bytes = 0;
        child.on('error', reject);
        child.stdin.on('error', reject);
        child.stdout.on('data', (chunk) => {
            bytes += chunk.length;
            if (bytes > 1048576) {
                child.kill();
                reject(new Error('Agenta response exceeded 1 MiB'));
            } else {
                buffers.push(chunk);
            }
        });
        child.once('close', (code) => {
            if (code !== 0) {
                reject(new Error(`Agenta command failed (${code ?? 'interrupted'})`));
                return;
            }
            const output = Buffer.concat(buffers).toString('utf8').trim();
            try {
                resolve(output === '' ? {} : JSON.parse(output));
            } catch {
                reject(new Error('Agenta returned invalid JSON'));
            }
        });
        child.stdin.end(JSON.stringify(input ?? {}));
    });
}

export function visibleText(content) {
    if (typeof content === 'string') return content;
    return (Array.isArray(content) ? content : [])
        .filter((part) => part.type === 'text' && typeof part.text === 'string')
        .map((part) => part.text)
        .join('\n');
}

export function publicReply(text) {
    return Buffer.from(text).subarray(0, 60000).toString('utf8');
}

export function lifecycleReport(invoke, notify) {
    let pending = Promise.resolve();
    return (kind, session, turn, text = '') => {
        const event = { kind, session, turn, text };
        pending = pending.then(() => invoke(['hook', 'event'], event)).catch(notify);
        return pending;
    };
}
