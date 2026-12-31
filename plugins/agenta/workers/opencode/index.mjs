import { deliveryID, lifecycleReport, parseDelivery, publicReply, run, setDeliveryTitle } from '../../process.mjs';

export function openCodeLifecycle(context, invoke = run, {
    managed = !!process.env.AGENTA_TOKEN,
    polling = managed,
    pollIntervalMs = 1000,
    promptTimeoutMs = 15000,
    confirmTimeoutMs = 10000,
    messageRetryMs = 50,
    messageRetries = 5,
} = {}) {
    let session;
    let active;
    let last;
    let closed = false;
    let inFlight;
    let takenOver = false;
    let manualTurn;
    let manualEpoch = 0;
    let offered;
    let pending;
    let timer;
    let eventQueue = Promise.resolve();
    const acknowledged = new Set();
    const timedOutDeliveries = new Set();
    const disposers = [];
    const notify = (error) => context.ui.toast?.show({
        title: 'Agenta', message: error.message, variant: 'warning',
    });
    const report = lifecycleReport(invoke, notify);
    const enqueue = (fn) => {
        const next = eventQueue.then(fn, fn);
        eventQueue = next.catch(() => {});
        return next;
    };
    const on = (type, handler) => {
        disposers.push(context.data.on(type, ({ data }) => {
            if (closed || !data?.sessionID) return;
            if (session && data.sessionID !== session) return;
            return enqueue(() => {
                if (closed) return;
                if (session && data.sessionID !== session) return;
                return handler(data);
            });
        }));
    };

    function startPolling() {
        if (!polling || closed || timer) return;
        timer = setInterval(() => { void receiveNext(false); }, pollIntervalMs);
        timer.unref?.();
    }

    function stopPolling() {
        clearInterval(timer);
        timer = undefined;
    }

    function clearPending(entry) {
        if (!entry) return;
        clearTimeout(entry.timer);
        entry.timer = undefined;
        if (pending === entry) pending = undefined;
    }

    function releaseAttempt(attempt) {
        if (!attempt) return;
        if (inFlight === attempt) inFlight = undefined;
    }

    async function failDelivery(entry, reason) {
        if (!entry || entry.confirmed || entry.failed || closed) return;
        entry.failed = true;
        timedOutDeliveries.add(entry.id);
        if (timedOutDeliveries.size > 64) {
            timedOutDeliveries.delete(timedOutDeliveries.values().next().value);
        }
        clearPending(entry);
        releaseAttempt(entry.attempt);
        await report('delivery_failed', session, entry.id, reason);
    }

    async function readUserMessage(sessionID, inboxID) {
        for (let attempt = 0; attempt <= messageRetries; attempt++) {
            if (closed || acknowledged.has(inboxID)) return undefined;
            const user = context.data.session.message.get(sessionID, inboxID);
            if (user?.type === 'user') return user;
            if (attempt < messageRetries) {
                await new Promise(resolve => {
                    const t = setTimeout(resolve, messageRetryMs);
                    t.unref?.();
                });
            }
        }
        return undefined;
    }

    on('session.inbox.delivered', async ({ sessionID, inboxID }) => {
        const route = context.ui.router.current();
        if (typeof inboxID !== 'string') return;
        if (!session && (route.type !== 'session' || route.sessionID !== sessionID)) return;
        if (acknowledged.has(inboxID)) return;
        const user = await readUserMessage(sessionID, inboxID);
        if (closed || user?.type !== 'user' || acknowledged.has(inboxID)) return;
        const text = user.text || '';
        const assignment = parseDelivery(text);
        if (assignment && active && timedOutDeliveries.has(assignment.id)) {
            // A delayed delivery that already timed out must never interrupt
            // a newer active replacement turn.
            acknowledged.add(inboxID);
            if (acknowledged.size > 128) acknowledged.delete(acknowledged.values().next().value);
            return;
        }
        if (active) {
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
        if (!assignment) {
            if (pending) await failDelivery(pending, 'worker taken over before confirmation');
            if (managed && session) {
                takenOver = true;
                manualEpoch++;
                manualTurn = inboxID;
                acknowledged.add(inboxID);
                if (acknowledged.size > 128) acknowledged.delete(acknowledged.values().next().value);
                await report('start', session, manualTurn);
            }
            return;
        }
        if (pending && pending.id === assignment.id) {
            const entry = pending;
            entry.confirmed = true;
            clearPending(entry);
            releaseAttempt(entry.attempt);
        }
        session = sessionID;
        active = { turn: inboxID, deliveryID: assignment.id, assistants: new Set(), parts: new Map(), remaining: 60000 };
        acknowledged.add(inboxID);
        if (acknowledged.size > 128) acknowledged.delete(acknowledged.values().next().value);
        startPolling();
        if (managed) void setDeliveryTitle(assignment.title, title => context.client?.session?.update?.({ sessionID, title }));
        await report('start', session, active.turn, text);
    });
    on('session.step.started', ({ assistantMessageID }) => {
        active?.assistants.add(assistantMessageID);
    });
    on('session.text.ended', ({ assistantMessageID, ordinal, text }) => {
        if (active?.remaining && active.assistants.has(assistantMessageID) && typeof text === 'string') {
            const part = `${assistantMessageID}:${ordinal}`;
            if (active.parts.has(part)) return;
            const bytes = Buffer.from(text).subarray(0, active.remaining);
            active.parts.set(part, bytes.toString('utf8'));
            active.remaining -= bytes.length;
        }
    });
    async function finish(kind) {
        if (manualTurn) {
            const turn = manualTurn;
            manualTurn = undefined;
            await report('stop', session, turn);
            return;
        }
        if (!active) return;
        last = active;
        active = undefined;
        const reply = kind === 'stop' ? publicReply([...last.parts.values()].join('\n')) : '';
        last.parts.clear();
        last.assistants.clear();
        await report(kind, session, last.turn, reply);
        if (polling && !takenOver) void receiveNext(false);
    }
    on('session.execution.succeeded', () => finish('stop'));
    on('session.execution.failed', () => finish('interrupt'));
    on('session.execution.interrupted', () => finish('interrupt'));

    function ready() {
        const route = context.ui.router.current();
        return !!session && !closed && !active && !manualTurn && !pending && !inFlight
            && route.type === 'session' && route.sessionID === session
            && context.data.session.status?.(session) === 'idle';
    }

    async function receiveNext(manual = true) {
        if (inFlight || !ready()) return;
        const attempt = {};
        inFlight = attempt;
        let entry;
        try {
            if (!manual && takenOver) {
                const epoch = manualEpoch;
                const status = await invoke(['call', 'read'], { ref: 'self' });
                if (status?.taken_over !== false || epoch !== manualEpoch || active || manualTurn || closed) {
                    releaseAttempt(attempt);
                    return;
                }
                takenOver = false;
            }
            if (!offered) {
                const next = await invoke(['call', 'next'], manual ? { manual: true } : {});
                if (deliveryID(next?.prompt)) offered = next.prompt;
            }
            if (!offered) {
                releaseAttempt(attempt);
                return;
            }
            const claimedID = deliveryID(offered);
            const route = context.ui.router.current();
            const available = !!session && !closed && !active && !manualTurn && !pending
                && route.type === 'session' && route.sessionID === session
                && context.data.session.status?.(session) === 'idle';
            if ((!manual && takenOver) || !available) {
                offered = undefined;
                releaseAttempt(attempt);
                await report('delivery_failed', session, claimedID, 'worker unavailable before prompt submission');
                return;
            }
            const text = offered;
            offered = undefined;
            entry = { id: claimedID, confirmed: false, failed: false, timer: undefined, attempt };
            pending = entry;
            entry.timer = setTimeout(() => {
                void failDelivery(entry, 'prompt submission timed out').catch(notify);
            }, promptTimeoutMs);
            entry.timer.unref?.();
            await context.client.session.prompt({ sessionID: session, text });
            releaseAttempt(attempt);
            if (!entry.confirmed && !entry.failed && !closed) {
                clearTimeout(entry.timer);
                entry.timer = setTimeout(() => {
                    void failDelivery(entry, 'delivery confirmation timed out').catch(notify);
                }, confirmTimeoutMs);
                entry.timer.unref?.();
            }
        } catch (error) {
            releaseAttempt(attempt);
            if (entry) {
                if (!entry.confirmed && !entry.failed) {
                    await failDelivery(entry, error?.message || 'prompt submission failed');
                    notify(error);
                }
            } else {
                notify(error);
            }
        }
    }

    context.keymap?.layer?.(() => ({
        mode: 'global',
        commands: [{
            id: 'agenta.inbox',
            title: 'Receive next Agenta task',
            group: 'Agenta',
            palette: true,
            slash: { name: 'agenta-inbox' },
            enabled: ready,
            run: () => receiveNext(true),
        }],
    }));

    const close = async () => {
        if (closed) return;
        closed = true;
        stopPolling();
        clearPending(pending);
        inFlight = undefined;
        for (const dispose of disposers) if (typeof dispose === 'function') dispose();
        if (session && (active || manualTurn || last)) await report('exit', session, active?.turn ?? manualTurn ?? last.turn);
    };
    on('session.deleted', close);
    return close;
}

export default {
    id: 'agenta',
    setup: openCodeLifecycle,
};
