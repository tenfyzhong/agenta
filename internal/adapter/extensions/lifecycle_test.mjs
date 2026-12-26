import assert from 'node:assert/strict';
import test from 'node:test';
import { attach } from './files/native.mjs';
import { openCodeLifecycle } from './files/opencode/index.mjs';

function fixture(provider) {
    const events = new Map();
    const reported = [];
    const sent = [];
    const ctx = {
        sessionManager: { getSessionId: () => 'native-session' },
        isIdle: () => true,
        hasPendingMessages: () => false,
        ui: { getEditorText: () => ctx.draft ?? '' },
    };
    const api = {
        on(name, handler) { events.set(name, handler); },
        registerTool(tool) { api.tool = tool; },
        sendUserMessage(prompt) { sent.push(prompt); },
    };
    const run = async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        return { prompt: 'Agenta delivery next2. Read the task.' };
    };
    const worker = attach(api, provider, run, { polling: false });
    return { ctx, reported, sent, worker, tool: api.tool, emit: (name, event) => events.get(name)?.(event, ctx) };
}

test('the native tool accepts omitted params and rejects internal methods', async () => {
    const host = fixture('pi');
    assert.deepEqual(host.tool.parameters.required, ['method']);
    await host.tool.execute('request', { method: 'receive' });
    for (const method of ['event', 'offline', 'next']) {
        await assert.rejects(host.tool.execute('request', { method }), /reserved/);
    }
});

for (const provider of ['pi', 'omp']) {
    test(provider + ' reports one marked delivery and visible text only', async () => {
        const host = fixture(provider);
        await host.emit('session_start', {});
        await host.emit('message_start', { message: { role: 'user', content: 'Agenta delivery task1. Read the task.' } });
        await host.emit('message_end', { message: { role: 'assistant', content: [
            { type: 'thinking', thinking: 'private' },
            { type: 'text', text: 'Public result' },
        ], stopReason: 'stop' } });
        await host.emit(provider === 'pi' ? 'agent_settled' : 'agent_end', {});
        await host.emit(provider === 'pi' ? 'agent_settled' : 'agent_end', {});
        assert.deepEqual(host.reported.map(event => [event.kind, event.text]), [
            ['start', 'Agenta delivery task1. Read the task.'],
            ['stop', 'Public result'],
        ]);
        assert.equal(host.reported[0].turn, host.reported[1].turn);
        host.ctx.draft = 'human draft';
        await host.worker.poll();
        assert.deepEqual(host.sent, []);
        host.ctx.draft = '';
        await host.worker.poll();
        await host.worker.poll();
        assert.deepEqual(host.sent, ['Agenta delivery next2. Read the task.']);
    });
}

test('Pi interrupts an aborted delivery and ignores human prompts', async () => {
    const host = fixture('pi');
    await host.emit('session_start', {});
    await host.emit('message_start', { message: { role: 'user', content: 'Human prompt' } });
    await host.emit('agent_settled', {});
    await host.emit('message_start', { message: { role: 'user', content: 'Agenta delivery task1. Read the task.' } });
    await host.emit('agent_settled', { aborted: true });
    await host.emit('session_shutdown', {});
    assert.deepEqual(host.reported.map(event => event.kind), ['start', 'interrupt', 'exit']);
});

test('OpenCode reports only a matching delivered user message and native execution', async () => {
    const events = new Map();
    const reported = [];
    const pending = { type: 'user', text: 'Agenta delivery task1. Read the task.' };
    const context = {
        ui: { router: { current: () => ({ type: 'session', sessionID: 'session' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: { message: { get: () => pending } },
        },
    };
    const close = openCodeLifecycle(context, async (args, event) => { reported.push(event); });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'wrong', inboxID: 'ignored' } });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'message' } });
    await events.get('session.step.started')({ data: { sessionID: 'session', assistantMessageID: 'reply' } });
    await events.get('session.text.ended')({ data: { sessionID: 'session', assistantMessageID: 'reply', ordinal: 0, text: 'Public result' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    await close();
    assert.deepEqual(reported.map(event => [event.kind, event.session, event.turn, event.text]), [
        ['start', 'session', 'message', pending.text],
        ['stop', 'session', 'message', 'Public result'],
        ['exit', 'session', 'message', ''],
    ]);
});

test('OpenCode fetches a follow-up only after an explicit idle-session command', async () => {
    const events = new Map();
    const prompts = [];
    let command;
    let running = false;
    let requested = 0;
    const context = {
        keymap: { layer(factory) { [command] = factory().commands; } },
        ui: { router: { current: () => ({ type: 'session', sessionID: 'session' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: { status: () => running ? 'running' : 'idle',
                message: { get: () => ({ type: 'user', text: 'Agenta delivery first. Read the task.' }) } },
        },
        client: { session: { async prompt(params) { prompts.push(params); } } },
    };
    const close = openCodeLifecycle(context, async (args) => {
        if (args[0] === 'call') {
            requested++;
            return { prompt: 'Agenta delivery next2. Read the task.' };
        }
        return {};
    });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'message' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    running = true;
    await command.run();
    assert.equal(requested, 0);
    running = false;
    await command.run();
    await command.run();
    assert.equal(requested, 1);
    assert.deepEqual(prompts, [{ sessionID: 'session', text: 'Agenta delivery next2. Read the task.' }]);
    await close();
});
