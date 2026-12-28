import { isShellTool, parseDelegateReceipt, visibleText, watchTeam } from '../process.mjs';

export function openCodeRootLifecycle(context, { managed = !!process.env.AGENTA_TOKEN, watch = watchTeam } = {}) {
    if (managed) return async () => {};
    let closed = false;
    let retryTimer;
    const disposers = [];
    const watchers = new Map();
    const pending = new Map();
    const notify = (error) => context.ui?.toast?.show?.({
        title: 'Agenta', message: error.message, variant: 'warning',
    });

    async function flush(sessionID) {
        if (closed || !sessionID) return;
        const prompt = pending.get(sessionID);
        if (!prompt) return;
        if (context.data.session.status?.(sessionID) !== 'idle') {
            if (!retryTimer) {
                retryTimer = setTimeout(() => {
                    retryTimer = undefined;
                    for (const sid of pending.keys()) void flush(sid);
                }, 1000);
                retryTimer.unref?.();
            }
            return;
        }
        pending.delete(sessionID);
        try {
            await context.client?.session?.prompt?.({ sessionID, text: prompt });
        } catch (error) {
            notify(error);
        }
    }

    function startWatch(sessionID, team, cursor) {
        if (closed || !sessionID) return;
        const existing = watchers.get(team);
        if (existing && existing.cursor >= cursor) return;
        existing?.handle.stop();
        const handle = watch(team, cursor, (event) => {
            if (closed) return;
            if (typeof event?.cursor === 'number' && watchers.has(team)) {
                watchers.get(team).cursor = Math.max(watchers.get(team).cursor, event.cursor);
            }
            if (typeof event?.prompt === 'string' && event.prompt.trim() !== '') {
                pending.set(sessionID, event.prompt);
                void flush(sessionID);
            }
            if (event?.all_done) {
                watchers.get(team)?.handle.stop();
                watchers.delete(team);
            }
        });
        watchers.set(team, { sessionID, cursor, handle });
    }

    const on = (type, handler) => {
        disposers.push(context.data.on(type, ({ data }) => {
            if (closed || !data?.sessionID) return;
            return handler(data);
        }));
    };

    on('session.part.updated', ({ sessionID, part }) => {
        if (!part || part.type !== 'tool' || !isShellTool(part.name) || part.state?.status !== 'completed') return;
        const receipt = parseDelegateReceipt(visibleText(part.state.content));
        if (receipt) startWatch(sessionID, receipt.team, receipt.cursor);
    });
    on('session.execution.succeeded', ({ sessionID }) => { void flush(sessionID); });
    on('session.execution.failed', ({ sessionID }) => { void flush(sessionID); });
    on('session.execution.interrupted', ({ sessionID }) => { void flush(sessionID); });

    const close = async () => {
        if (closed) return;
        closed = true;
        clearTimeout(retryTimer);
        retryTimer = undefined;
        for (const entry of watchers.values()) entry.handle.stop();
        watchers.clear();
        pending.clear();
        for (const dispose of disposers) if (typeof dispose === 'function') dispose();
    };
    on('session.deleted', ({ sessionID }) => {
        pending.delete(sessionID);
        for (const [team, entry] of watchers.entries()) {
            if (entry.sessionID === sessionID) {
                entry.handle.stop();
                watchers.delete(team);
            }
        }
    });
    return close;
}

export default {
    id: 'agenta-root',
    setup: openCodeRootLifecycle,
};
