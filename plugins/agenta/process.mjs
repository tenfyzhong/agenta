import { spawn } from 'node:child_process';
import { createInterface } from 'node:readline';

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
    'plan_required', 'plan_review_required', 'plan_superseded', 'plan_conflict', 'plan_read_required', 'coverage_required',
    'stance_required', 'worker_selection',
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

// Only the previous turn ID is needed to cancel its pending exit.
// Never send the user's draft or manual prompt to the broker.
export function reportTakeover(report, session, last) {
    if (!last || last.takenOver) return;
    last.takenOver = true;
    return report('takeover', session, last.turn);
}

export function lifecycleReport(invoke, notify) {
    let pending = Promise.resolve();
    return (kind, session, turn, text = '') => {
        const event = { kind, session, turn, text };
        pending = pending.then(() => invoke(['hook', 'event'], event)).catch(notify);
        return pending;
    };
}

export function callArgs(method) {
    if (typeof method !== 'string' || method.length > 32 || !/^[a-z][a-z-]*(?:\.[a-z][a-z-]*)*$/.test(method)) {
        throw new Error('Invalid Agenta method');
    }
    if (['event', 'offline', 'next', 'stop'].includes(method) || /^(dashboard|wait)\./.test(method)) {
        throw new Error('Agenta lifecycle methods are reserved');
    }
    return ['call', method];
}

export function isShellTool(name) {
    return name === 'bash' || name === 'shell' || name === 'powershell';
}

export function parseDelegateReceipt(raw) {
    let value = raw;
    if (typeof value === 'string') {
        const trimmed = value.trim();
        if (!trimmed.startsWith('{')) return;
        try {
            value = JSON.parse(trimmed);
        } catch {
            return;
        }
    }
    if (!value || typeof value !== 'object') return;
    if (typeof value.team !== 'string' || !/^g[A-Za-z0-9]+$/.test(value.team)) return;
    const cursor = typeof value.cursor === 'number' && Number.isInteger(value.cursor) && value.cursor >= 0 ? value.cursor : 0;
    if (value.watch_command !== `agenta wait --team ${value.team} --after ${cursor}`) return;
    return { team: value.team, cursor };
}

// A delegation receipt gives the latest inbox position, which can be ahead
// of what an existing listener has actually seen. Resume from the latter.
export function teamWatchers(watch, notify) {
    const active = new Map();
    function stop(team) {
        const entry = active.get(team);
        active.delete(team);
        entry?.handle?.stop();
    }
    function start({ team, cursor }, session, onPrompt, origin) {
        const previous = active.get(team);
        if (previous) {
            if (previous.session === session) previous.recheck = Math.max(previous.recheck, cursor);
            return;
        }
        const entry = { session, after: cursor, recheck: -1 };
        active.set(team, entry);
        entry.handle = watch(team, cursor, event => {
            if (active.get(team) !== entry) return;
            if (Number.isSafeInteger(event?.cursor)) entry.after = Math.max(entry.after, event.cursor);
            if (event?.all_done) {
                stop(team);
                // A terminal page may predate a second delegation. Recheck
                // once from the last emitted cursor, never the receipt cursor.
                if (entry.after <= entry.recheck) start({ team, cursor: entry.after }, session, onPrompt, origin);
            }
            if (typeof event?.prompt === 'string' && event.prompt.trim()) onPrompt(team, event.prompt);
        }, error => {
            if (active.get(team) !== entry) return;
            stop(team);
            notify(error);
        }, origin);
    }
    return {
        start,
        close(session) {
            for (const [team, entry] of active) {
                if (session === undefined || entry.session === session) stop(team);
            }
        },
    };
}

export function watchTeam(team, after, onEvent, onError, origin) {
    const args = ['wait', '--team', team, '--after', String(after || 0), '--stream'];
    const child = spawn(process.env.AGENTA_BIN || 'agenta', args, {
        stdio: ['ignore', 'pipe', 'ignore'],
        env: origin && {
            ...process.env,
            AGENTA_MAIN_AGENT: origin.agent,
            AGENTA_MAIN_SESSION: sessionEnvValue(origin.session),
        },
    });
    const rl = createInterface({ input: child.stdout });
    let closed = false;
    rl.on('line', (line) => {
        if (closed) return;
        const trimmed = line.trim();
        if (!trimmed) return;
        try {
            onEvent(JSON.parse(trimmed));
        } catch {
            // Ignore malformed lines.
        }
    });
    child.on('error', (err) => {
        if (!closed && onError) onError(err);
    });
    child.once('close', (code, signal) => {
        if (!closed && onError) onError(new Error(`Agenta wait for ${team} ended (${signal ?? code}). Check agenta call receive.`));
    });
    return {
        stop() {
            if (closed) return;
            closed = true;
            rl.close();
            if (child.exitCode === null && child.signalCode === null) {
                child.kill('SIGTERM');
            }
        },
    };
}
