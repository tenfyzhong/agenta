import { spawn } from 'node:child_process';

const deliveryMarker = /^Agenta delivery ([A-Za-z0-9]+)\./;
const titledDelivery = /^([A-Za-z0-9][A-Za-z0-9 .,+&()_:\/#-]{0,71})\nAgenta delivery ([A-Za-z0-9]+)\./;

export function parseDelivery(text) {
    if (typeof text !== 'string') return;
    const titled = titledDelivery.exec(text);
    if (titled && /[A-Za-z]/.test(titled[1])) return { id: titled[2], title: titled[1] };
    const legacy = deliveryMarker.exec(text);
    if (legacy) return { id: legacy[1] };
}

export const deliveryID = (text) => parseDelivery(text)?.id;

export async function setDeliveryTitle(title, setName) {
    if (!title) return;
    try {
        await setName(title);
    } catch {
        // A host without a working title setter can still deliver the task.
    }
}

const maxErrorBytes = 4096;
const callErrors = new Set([
    'plan_required', 'plan_review_required', 'plan_superseded', 'plan_conflict', 'plan_read_required',
    'worker_selection',
]);

function structuredCallError(output) {
    let problem;
    try {
        problem = JSON.parse(output);
    } catch {
        return;
    }
    if (!problem || typeof problem !== 'object' || Object.keys(problem).length !== 3) return;
    const { error, message, instructions } = problem;
    if (!callErrors.has(error) || typeof message !== 'string' || !message.trim() ||
        !Array.isArray(instructions) || !instructions.length ||
        !instructions.every((instruction) => typeof instruction === 'string' && instruction.trim())) return;
    return JSON.stringify({ error, message, instructions });
}

function sessionEnvValue(value) {
    return typeof value === 'string' && !value.includes('\0') ? value : '';
}

export function run(args, input, signal, origin) {
    return new Promise((resolve, reject) => {
        const capturesError = args[0] === 'call';
        const child = spawn(process.env.AGENTA_BIN || 'agenta', args, {
            stdio: ['pipe', 'pipe', capturesError ? 'pipe' : 'ignore'],
            env: origin && {
                ...process.env,
                AGENTA_MAIN_AGENT: origin.agent,
                AGENTA_MAIN_SESSION: sessionEnvValue(origin.session),
                AGENTA_SESSION_TITLE: sessionEnvValue(origin.title),
            },
            signal,
            timeout: 65000,
        });
        const buffers = [];
        let bytes = 0;
        const errorBuffers = [];
        let errorBytes = 0;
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
        child.stderr?.on('data', (chunk) => {
            errorBytes += chunk.length;
            if (errorBytes <= maxErrorBytes) errorBuffers.push(chunk);
        });
        child.once('close', (code) => {
            if (code !== 0) {
                const detail = code === 1 && capturesError && errorBytes <= maxErrorBytes
                    ? structuredCallError(Buffer.concat(errorBuffers).toString('utf8'))
                    : undefined;
                reject(new Error(detail ?? `Agenta command failed (${code ?? 'interrupted'})`));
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
