import { deliveryID, lifecycleReport, parseDelegateReceipt, parseDelivery, publicReply, run, setDeliveryTitle, watchTeam } from '../process.mjs';

export function openCodeLifecycle(context, invoke = run, { managed = !!process.env.AGENTA_TOKEN, watch = watchTeam } = {}) {
    let session;
    let active;
    let last;
    let closed = false;
    let requested = false;
    let offered;
    let submitted;
    const acknowledged = new Set();
    const disposers = [];
    const rootWatchers = new Map();
    const rootPending = new Map();
    let rootRetry;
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

    on('session.inbox.delivered', async ({ sessionID, inboxID }) => {
        const route = context.ui.router.current();
        if (route.type !== 'session' || route.sessionID !== sessionID || typeof inboxID !== 'string') return;
        const user = context.data.session.message.get(sessionID, inboxID);
        if (user?.type !== 'user' || acknowledged.has(inboxID)) return;
        const text = user.text || '';
        if (active) {
            const previous = active;
            active = undefined;
            void report('interrupt', session, previous.turn);
        }
        const assignment = parseDelivery(text);
        if (!assignment) return;
        if (assignment.id === submitted) submitted = undefined;
        session = sessionID;
        active = { turn: inboxID, assistants: new Set(), parts: new Map(), remaining: 60000 };
        acknowledged.add(inboxID);
        if (acknowledged.size > 128) acknowledged.delete(acknowledged.values().next().value);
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
    }
    on('session.execution.succeeded', ({ sessionID }) => { void finish('stop'); if (!managed) void flushRoot(sessionID); });
    on('session.execution.failed', ({ sessionID }) => { void finish('interrupt'); if (!managed) void flushRoot(sessionID); });
    on('session.execution.interrupted', ({ sessionID }) => { void finish('interrupt'); if (!managed) void flushRoot(sessionID); });

    async function flushRoot(sessionID) {
        if (closed || managed || !sessionID) return;
        const prompt = rootPending.get(sessionID);
        if (!prompt) return;
        if (context.data.session.status?.(sessionID) !== 'idle') {
            if (!rootRetry) {
                rootRetry = setTimeout(() => {
                    rootRetry = undefined;
                    for (const sid of rootPending.keys()) void flushRoot(sid);
                }, 1000);
                rootRetry.unref?.();
            }
            return;
        }
        rootPending.delete(sessionID);
        try {
            await context.client?.session?.prompt?.({ sessionID, text: prompt });
        } catch (error) {
            notify(error);
        }
    }

    function watchRootTeam(sessionID, team, cursor) {
        if (closed || managed || !sessionID) return;
        const existing = rootWatchers.get(team);
        if (existing && existing.cursor >= cursor) return;
        existing?.handle.stop();
        const handle = watch(team, cursor, (event) => {
            if (closed) return;
            if (typeof event?.cursor === 'number' && rootWatchers.has(team)) {
                rootWatchers.get(team).cursor = Math.max(rootWatchers.get(team).cursor, event.cursor);
            }
            if (typeof event?.prompt === 'string' && event.prompt.trim() !== '') {
                rootPending.set(sessionID, event.prompt);
                void flushRoot(sessionID);
            }
            if (event?.all_done) {
                rootWatchers.get(team)?.handle.stop();
                rootWatchers.delete(team);
            }
        });
        rootWatchers.set(team, { sessionID, cursor, handle });
    }

    if (!managed) {
        on('session.part.updated', ({ sessionID, part }) => {
            if (!part || part.type !== 'tool' || part.name !== 'mcp__agenta__agenta' || part.state?.status !== 'completed') return;
            const receipt = parseDelegateReceipt(part.state.content);
            if (receipt) watchRootTeam(sessionID, receipt.team, receipt.cursor);
        });
    }

    function ready() {
        const route = context.ui.router.current();
        return !!session && !closed && !active && !submitted
            && route.type === 'session' && route.sessionID === session
            && context.data.session.status?.(session) === 'idle';
    }

    async function receiveNext() {
        if (requested || !ready()) return;
        requested = true;
        try {
            if (!offered) {
                const next = await invoke(['call', 'next'], {});
                if (deliveryID(next?.prompt)) offered = next.prompt;
            }
            if (!offered || !ready()) return;
            submitted = deliveryID(offered);
            const text = offered;
            offered = undefined;
            await context.client.session.prompt({ sessionID: session, text });
        } catch (error) {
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
            run: receiveNext,
        }],
    }));

    const close = async () => {
        if (closed) return;
        closed = true;
        clearTimeout(rootRetry);
        rootRetry = undefined;
        for (const entry of rootWatchers.values()) entry.handle.stop();
        rootWatchers.clear();
        rootPending.clear();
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
