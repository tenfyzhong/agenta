import { randomUUID } from 'node:crypto';
import { deliveryID, lifecycleReport, parseDelegateReceipt, parseDelivery, publicReply, reportTakeover, run, setDeliveryTitle, visibleText, watchTeam } from './process.mjs';

const kind = Symbol.for('TypeBox.Kind');
const optional = Symbol.for('TypeBox.Optional');
const paramsSchema = {
    [kind]: 'Object',
    type: 'object',
    properties: {
        method: { [kind]: 'String', type: 'string', minLength: 1 },
        params: {
            [kind]: 'Object',
            [optional]: 'Optional',
            type: 'object',
            properties: {},
            additionalProperties: true,
        },
    },
    required: ['method'],
    additionalProperties: false,
};

export function attach(api, provider, invoke = run, {
    polling = !!process.env.AGENTA_TOKEN,
    managed = !!process.env.AGENTA_TOKEN,
    expectedModel = process.env.AGENTA_EXPECTED_MODEL,
    expectedEffort = process.env.AGENTA_EXPECTED_EFFORT,
} = {}) {
    let context;
    let session;
    let active;
    let last;
    let offered;
    let submitted;
    let blockedInput = false;
    let waiting = false;
    let stopped = false;
    let timer;
    const notify = (error) => context?.ui?.notify?.(error.message, 'warning');
    const report = lifecycleReport(invoke, notify);

    function ready() {
        return !stopped && (last || blockedInput) && !active && !submitted
            && context?.isIdle?.() === true
            && context.hasPendingMessages?.() === false
            && context.ui?.getEditorText?.() === '';
    }

    async function poll() {
        if (waiting) return;
        waiting = true;
        try {
            if (managed && last && !active && !submitted && context?.ui?.getEditorText?.()) {
                await reportTakeover(report, session, last);
                return;
            }
            if (!ready()) return;
            if (!offered) {
                const next = await invoke(['call', 'next'], {});
                if (deliveryID(next?.prompt)) offered = next.prompt;
            }
            if (!offered || !ready()) return;
            submitted = deliveryID(offered);
            const prompt = offered;
            offered = undefined;
            // Recheck the same idle, empty editor after claiming the delivery.
            // The native host submits the prompt through its ordinary turn path.
            await api.sendUserMessage(prompt);
        } catch (error) {
            // No automatic resend after an uncertain submission.
            notify(error);
        } finally {
            waiting = false;
        }
    }

    api.on('session_start', (_event, current) => {
        context = current;
        session = current.sessionManager.getSessionId();
        if (polling) {
            clearInterval(timer);
            timer = setInterval(() => { void poll(); }, 1000);
            timer.unref?.();
        }
    });
    if (provider === 'pi' && managed && (expectedModel || expectedEffort)) {
        // Pi can resolve a model pattern or clamp its thinking level at startup.
        // Check the effective selection for each managed delivery before a turn.
        api.on('input', async ({ text }, current) => {
            const delivery = deliveryID(text);
            if (stopped || !delivery) return;
            const differences = [];
            if (expectedModel) {
                const model = current.model;
                const qualified = model?.provider && model.id ? `${model.provider}/${model.id}` : model?.id;
                if (expectedModel !== model?.id && expectedModel !== qualified) {
                    differences.push(`expected model "${expectedModel}", active model "${qualified ?? 'unavailable'}"`);
                }
            }
            if (expectedEffort) {
                const level = current.thinkingLevel ?? api.getThinkingLevel?.();
                if (expectedEffort !== level) {
                    differences.push(`expected thinking level "${expectedEffort}", active level "${level ?? 'unavailable'}"`);
                }
            }
            if (differences.length === 0) return;
            const reason = `Pi worker selection mismatch (${differences.join('. ')}).`;
            try {
                await invoke(['call', 'block'], { delivery, text: reason });
            } catch (error) {
                notify(error);
            }
            if (delivery === submitted) submitted = undefined;
            blockedInput = true;
            notify(new Error(reason));
            return { action: 'handled' };
        });
    }
    api.on('message_start', async ({ message }) => {
        if (stopped || !session || message?.role !== 'user') return;
        const text = visibleText(message.content);
        const assignment = parseDelivery(text);
        const delivery = assignment?.id;
        if (active) {
            if (active.delivery === delivery) return;
            const previous = active;
            active = undefined;
            void report('interrupt', session, previous.turn);
        }
        if (!delivery) {
            if (managed) await reportTakeover(report, session, last);
            return;
        }
        if (delivery === submitted) submitted = undefined;
        active = { delivery, turn: randomUUID(), reply: '', aborted: false, failed: false };
        if (managed) void setDeliveryTitle(assignment.title, title => api.setSessionName?.(title));
        await report('start', session, active.turn, text);
    });
    api.on('message_end', ({ message }) => {
        if (!active || message?.role !== 'assistant') return;
        active.aborted = message.stopReason === 'aborted';
        active.failed = message.stopReason === 'error';
        if (active.aborted || active.failed) active.reply = '';
        const text = visibleText(message.content);
        if (text) active.reply = publicReply(text);
    });
    api.on(provider === 'pi' ? 'agent_settled' : 'agent_end', async (event) => {
        if (!active || (provider === 'omp' && (event.willContinue === true || event.isTerminal === false))) return;
        last = active;
        active = undefined;
        const interrupted = event.aborted || last.aborted || last.failed;
        await report(interrupted ? 'interrupt' : 'stop', session, last.turn, interrupted ? '' : last.reply);
    });
    api.on('session_shutdown', async () => {
        stopped = true;
        clearInterval(timer);
        if (session && (active || last)) {
            await report('exit', session, (active ?? last).turn);
        }
    });
    api.registerCommand?.('agenta-inbox', {
        description: 'Check for an Agenta message when the editor is idle and empty',
        handler: poll,
    });
    api.registerTool({
        name: 'agenta',
        label: 'Agenta',
        description: 'Delegate work to other coding agents/CLIs (codex, claude/Claude Code, agy/Antigravity, opencode, pi, omp) or configured roles/workers even without naming Agenta. Use receive for work. Discover roles.list and workers.list. For delegate role/worker/agent, set title or tasks[].title to a short English summary. Root sets team_title. Write tasks need an approved plan. See help {topic:"plan"}. Use plan.prepare and local Markdown, delegate by task_key, collect by batch and ack results.',
        parameters: paramsSchema,
        async execute(_id, { method, params = {} }, signal) {
            if (typeof method !== 'string' || method.length > 32 || !/^[a-z][a-z-]*(?:\.[a-z][a-z-]*)*$/.test(method)) {
                throw new Error('Invalid Agenta method');
            }
            if (['event', 'offline', 'next'].includes(method)) throw new Error(`${method} is a reserved Agenta lifecycle method`);
            const origin = managed ? undefined : {
                agent: provider,
                session,
                title: api.getSessionName?.() ?? context?.sessionManager?.getSessionName?.(),
            };
            const result = await invoke(['call', method], params, signal, origin);
            return { content: [{ type: 'text', text: JSON.stringify(result) }], details: result };
        },
    });
    return { poll };
}

function isAgentaTool(provider, name) {
    if (name === 'agenta') return true;
    if (provider === 'pi') return name === 'mcp__agenta__agenta';
    if (provider === 'omp') return name === 'mcp__agenta_agenta';
    return false;
}

export function attachRoot(api, provider, {
    managed = !!process.env.AGENTA_TOKEN,
    watch = watchTeam,
} = {}) {
    if (managed) return {};
    let context;
    let pendingPrompt = '';
    let sending = false;
    let stopped = false;
    let retryTimer;
    const watchers = new Map();

    function ready() {
        return !stopped && !sending && pendingPrompt !== ''
            && context?.isIdle?.() === true
            && context.hasPendingMessages?.() === false
            && context.ui?.getEditorText?.() === '';
    }

    function scheduleFlush() {
        if (stopped || retryTimer || !pendingPrompt) return;
        retryTimer = setTimeout(() => {
            retryTimer = undefined;
            void flush();
        }, 1000);
        retryTimer.unref?.();
    }

    async function flush() {
        if (!pendingPrompt || stopped) return;
        if (!ready()) {
            scheduleFlush();
            return;
        }
        clearTimeout(retryTimer);
        retryTimer = undefined;
        sending = true;
        const prompt = pendingPrompt;
        pendingPrompt = '';
        try {
            await api.sendUserMessage(prompt);
        } catch (error) {
            context?.ui?.notify?.(error.message, 'warning');
        } finally {
            sending = false;
            if (pendingPrompt) scheduleFlush();
        }
    }

    function startWatch(team, cursor) {
        if (stopped) return;
        const existing = watchers.get(team);
        if (existing && existing.cursor >= cursor) return;
        existing?.handle.stop();
        const handle = watch(team, cursor, (event) => {
            if (stopped) return;
            if (typeof event?.cursor === 'number' && watchers.has(team)) {
                watchers.get(team).cursor = Math.max(watchers.get(team).cursor, event.cursor);
            }
            if (typeof event?.prompt === 'string' && event.prompt.trim() !== '') {
                pendingPrompt = event.prompt;
                void flush();
            }
            if (event?.all_done) {
                watchers.get(team)?.handle.stop();
                watchers.delete(team);
            }
        });
        watchers.set(team, { cursor, handle });
    }

    api.on('session_start', (_event, current) => {
        context = current;
    });
    api.on('message_end', ({ message }) => {
        if (stopped || message?.role !== 'toolResult' || !isAgentaTool(provider, message.toolName)) return;
        const receipt = parseDelegateReceipt(visibleText(message.content));
        if (receipt) startWatch(receipt.team, receipt.cursor);
    });
    api.on(provider === 'pi' ? 'agent_settled' : 'agent_end', () => {
        void flush();
    });
    api.on('session_shutdown', () => {
        stopped = true;
        clearTimeout(retryTimer);
        retryTimer = undefined;
        for (const entry of watchers.values()) entry.handle.stop();
        watchers.clear();
    });
    return { flush };
}
