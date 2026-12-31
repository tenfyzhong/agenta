import { isShellTool, parseDelegateReceipt, teamWatchers, visibleText, watchTeam } from '../process.mjs';

export function openCodeRootLifecycle(context, { managed = !!process.env.AGENTA_TOKEN, watch = watchTeam } = {}) {
    if (managed) return async () => {};
    let closed = false;
    let retryTimer;
    const disposers = [];
    const pending = new Map();
    const notify = (error) => context.ui?.toast?.show?.({
        title: 'Agenta', message: error.message, variant: 'warning',
    });
    const watchers = teamWatchers(watch, notify);

    async function flush(sessionID) {
        if (closed || !sessionID) return;
        const prompts = pending.get(sessionID);
        if (!prompts) return;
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
            await context.client.session.prompt({ sessionID, text: [...prompts.values()].join('\n') });
        } catch (error) {
            notify(error);
        }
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
        if (receipt) watchers.start(receipt, sessionID, (team, prompt) => {
            if (!pending.has(sessionID)) pending.set(sessionID, new Map());
            pending.get(sessionID).set(team, prompt);
            void flush(sessionID);
        }, { agent: 'opencode', session: sessionID });
    });
    on('session.execution.succeeded', ({ sessionID }) => { void flush(sessionID); });
    on('session.execution.failed', ({ sessionID }) => { void flush(sessionID); });
    on('session.execution.interrupted', ({ sessionID }) => { void flush(sessionID); });

    const close = async () => {
        if (closed) return;
        closed = true;
        clearTimeout(retryTimer);
        retryTimer = undefined;
        watchers.close();
        pending.clear();
        for (const dispose of disposers) if (typeof dispose === 'function') dispose();
    };
    on('session.deleted', ({ sessionID }) => {
        pending.delete(sessionID);
        watchers.close(sessionID);
    });
    return close;
}

export default {
    id: 'agenta-root',
    setup: openCodeRootLifecycle,
};
