import { randomUUID } from 'node:crypto';
import { callArgs, isShellTool, deliveryID, lifecycleReport, parseDelegateReceipt, parseDelivery, publicReply, reportTakeover, run, setDeliveryTitle, teamWatchers, visibleText, watchTeam } from './process.mjs';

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
    let manualTurn;
    let offered;
    let submitted;
    let blockedInput = false;
    let waiting = false;
    let stopped = false;
    let timer;
    const notify = (error) => context?.ui?.notify?.(error.message, 'warning');
    const report = lifecycleReport(invoke, notify);

    function ready() {
        return !stopped && (last || blockedInput) && !active && !manualTurn && !submitted
            && context?.isIdle?.() === true
            && context.hasPendingMessages?.() === false
            && context.ui?.getEditorText?.() === '';
    }

    async function withdrawOffer() {
        const id = deliveryID(offered) ?? submitted;
        offered = undefined;
        submitted = undefined;
        if (id) await report('delivery_failed', session, id, 'worker taken over before confirmation');
    }

    async function poll(manual = false) {
        if (waiting) return;
        waiting = true;
        try {
            if (managed && last && !active && !manualTurn && !submitted && context?.ui?.getEditorText?.()) {
                await reportTakeover(report, session, last);
                await withdrawOffer();
                return;
            }
            if (!ready()) return;
            if (last) last.takenOver = false;
            if (!offered) {
                const next = await invoke(['call', 'next'], manual ? { manual: true } : {});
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
            last = previous;
            active = undefined;
            await report('interrupt', session, previous.turn);
        }
        if (manualTurn) {
            const previous = manualTurn;
            manualTurn = undefined;
            await report('stop', session, previous);
        }
        if (!delivery) {
            if (managed && last) {
                await withdrawOffer();
                manualTurn = randomUUID();
                await report('start', session, manualTurn);
            }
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
        if (provider === 'omp' && (event.willContinue === true || event.isTerminal === false)) return;
        if (manualTurn) {
            const turn = manualTurn;
            manualTurn = undefined;
            await report('stop', session, turn);
            return;
        }
        if (!active) return;
        last = active;
        active = undefined;
        const interrupted = event.aborted || last.aborted || last.failed;
        await report(interrupted ? 'interrupt' : 'stop', session, last.turn, interrupted ? '' : last.reply);
    });
    api.on('session_shutdown', async () => {
        stopped = true;
        clearInterval(timer);
        if (session && (active || manualTurn || last)) {
            await report('exit', session, active?.turn ?? manualTurn ?? last.turn);
        }
    });
    api.registerCommand?.('agenta-inbox', {
        description: 'Check for an Agenta message when the editor is idle and empty',
        handler: () => poll(true),
    });
    api.registerTool({
        name: 'agenta',
        label: 'Agenta',
        description: 'Run an Agenta CLI method for this worker. Start with receive. Use help for method options.',
        parameters: paramsSchema,
        async execute(_id, { method, params = {} }, signal) {
            const origin = managed ? undefined : {
                agent: provider,
                session,
                title: api.getSessionName?.() ?? context?.sessionManager?.getSessionName?.(),
            };
            const result = await invoke(callArgs(method), params, signal, origin);
            return { content: [{ type: 'text', text: JSON.stringify(result) }], details: result };
        },
    });
    return { poll };
}

export function attachRoot(api, provider, {
    managed = !!process.env.AGENTA_TOKEN,
    watch = watchTeam,
} = {}) {
    if (managed) return {};
    let context;
    const pending = new Map();
    let sending = false;
    let stopped = false;
    let retryTimer;
    const watchers = teamWatchers(watch, error => context?.ui?.notify?.(error.message, 'warning'));

    function ready() {
        return !stopped && !sending && pending.size > 0
            && context?.isIdle?.() === true
            && context.hasPendingMessages?.() === false
            && context.ui?.getEditorText?.() === '';
    }

    function scheduleFlush() {
        if (stopped || retryTimer || !pending.size) return;
        retryTimer = setTimeout(() => {
            retryTimer = undefined;
            void flush();
        }, 1000);
        retryTimer.unref?.();
    }

    async function flush() {
        if (!pending.size || stopped) return;
        if (!ready()) {
            scheduleFlush();
            return;
        }
        clearTimeout(retryTimer);
        retryTimer = undefined;
        sending = true;
        const prompt = [...pending.values()].join('\n');
        pending.clear();
        try {
            await api.sendUserMessage(prompt);
        } catch (error) {
            context?.ui?.notify?.(error.message, 'warning');
        } finally {
            sending = false;
            if (pending.size) scheduleFlush();
        }
    }

    api.on('session_start', (_event, current) => {
        watchers.close();
        pending.clear();
        context = current;
        stopped = false;
    });
    api.on('message_end', ({ message }) => {
        if (stopped || message?.role !== 'toolResult' || !isShellTool(message.toolName) || message.isError) return;
        const receipt = parseDelegateReceipt(visibleText(message.content));
        if (receipt) watchers.start(receipt, context, (team, prompt) => {
            pending.set(team, prompt);
            void flush();
        }, { agent: provider, session: context?.sessionManager?.getSessionId?.() });
    });
    api.on(provider === 'pi' ? 'agent_settled' : 'agent_end', () => {
        void flush();
    });
    api.on('session_shutdown', () => {
        stopped = true;
        clearTimeout(retryTimer);
        retryTimer = undefined;
        watchers.close();
        pending.clear();
    });
    return { flush };
}
