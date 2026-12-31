import { deliveryID, lifecycleReport, parseDelivery, publicReply, reportTakeover, run, setDeliveryTitle } from '../../process.mjs';

export function openCodeLifecycle(context, invoke = run, {
    managed = !!process.env.AGENTA_TOKEN,
    polling = managed,
    pollIntervalMs = 1000,
} = {}) {
    let session;
    let active;
    let last;
    let closed = false;
    let requested = false;
    let takenOver = false;
    let offered;
    let submitted;
    let timer;
    const acknowledged = new Set();
    const disposers = [];
    const notify = (error) => context.ui.toast?.show({
        title: 'Agenta', message: error.message, variant: 'warning',
    });
    const report = lifecycleReport(invoke, notify);
    const on = (type, handler) => {
        disposers.push(context.data.on(type, ({ data }) => {
            if (closed || !data?.sessionID) return;
            if (session && data.sessionID !== session) return;
            return handler(data);
        }));
    };

    function startPolling() {
        if (!polling || closed || takenOver || timer) return;
        timer = setInterval(() => { void receiveNext(false); }, pollIntervalMs);
        timer.unref?.();
    }

    function stopPolling() {
        clearInterval(timer);
        timer = undefined;
    }

    on('session.inbox.delivered', async ({ sessionID, inboxID }) => {
        const route = context.ui.router.current();
        if (typeof inboxID !== 'string') return;
        if (!session && (route.type !== 'session' || route.sessionID !== sessionID)) return;
        const user = context.data.session.message.get(sessionID, inboxID);
        if (user?.type !== 'user' || acknowledged.has(inboxID)) return;
        const text = user.text || '';
        if (active) {
            const previous = active;
            last = previous;
            active = undefined;
            await report('interrupt', session, previous.turn);
        }
        const assignment = parseDelivery(text);
        if (!assignment) {
            takenOver = true;
            stopPolling();
            if (managed) await reportTakeover(report, session, last);
            return;
        }
        if (assignment.id === submitted) submitted = undefined;
        session = sessionID;
        active = { turn: inboxID, assistants: new Set(), parts: new Map(), remaining: 60000 };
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
        return !!session && !closed && !active && !submitted
            && route.type === 'session' && route.sessionID === session
            && context.data.session.status?.(session) === 'idle';
    }

    async function receiveNext(manual = true) {
        if (requested || (!manual && takenOver) || !ready()) return;
        requested = true;
        let claimedID;
        try {
            if (!offered) {
                const next = await invoke(['call', 'next'], {});
                if (deliveryID(next?.prompt)) offered = next.prompt;
            }
            if (!offered) return;
            claimedID = deliveryID(offered);
            if ((!manual && takenOver) || !ready()) {
                offered = undefined;
                await report('delivery_failed', session, claimedID, 'worker unavailable before prompt submission');
                return;
            }
            submitted = claimedID;
            const text = offered;
            offered = undefined;
            await context.client.session.prompt({ sessionID: session, text });
        } catch (error) {
            if (claimedID && submitted === claimedID) submitted = undefined;
            if (claimedID) {
                await report('delivery_failed', session, claimedID, error?.message || 'prompt submission failed');
            }
            notify(error);
        } finally {
            requested = false;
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
        for (const dispose of disposers) if (typeof dispose === 'function') dispose();
        if (session && (active || last)) await report('exit', session, (active ?? last).turn);
    };
    on('session.deleted', close);
    return close;
}

export default {
    id: 'agenta',
    setup: openCodeLifecycle,
};
