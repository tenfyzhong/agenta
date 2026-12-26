import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { attach } from './files/native.mjs';
import { openCodeLifecycle } from './files/opencode/index.mjs';
import { deliveryID, run } from './files/process.mjs';

async function commandFixture(t) {
    const directory = await mkdtemp(join(tmpdir(), 'agenta-command-'));
    const binary = join(directory, 'agenta');
    const previous = process.env.AGENTA_BIN;
    t.after(async () => {
        if (previous === undefined) delete process.env.AGENTA_BIN;
        else process.env.AGENTA_BIN = previous;
        await rm(directory, { recursive: true, force: true });
    });
    await writeFile(binary, '#!/bin/sh\ncat >/dev/null\ncat "$0.stderr" >&2\nexit 1\n', { mode: 0o700 });
    process.env.AGENTA_BIN = binary;
    return async (args, stderr) => {
        await writeFile(binary + '.stderr', stderr);
        return run(args, {});
    };
}

test('the native command exposes structured plan errors from calls', async (t) => {
    const call = await commandFixture(t);
    for (const error of ['plan_required', 'plan_review_required', 'plan_superseded', 'plan_conflict', 'plan_read_required']) {
        const problem = { error, message: 'Plan needs attention.', instructions: ['Run the requested plan operation.'] };
        await assert.rejects(call(['call', 'delegate'], JSON.stringify(problem) + '\n'), {
            message: JSON.stringify(problem),
        });
    }
});

test('the native command keeps hook failures and unexpected diagnostics generic', async (t) => {
    const call = await commandFixture(t);
    const problem = { error: 'plan_required', message: 'Plan required.', instructions: ['Provide a plan.'] };
    const invalid = [
        'An internal detail',
        JSON.stringify({ ...problem, error: 'internal' }),
        JSON.stringify({ ...problem, trace: 'An internal detail' }),
        JSON.stringify({ ...problem, instructions: 'Provide a plan.' }),
        JSON.stringify({ ...problem, instructions: ['x'.repeat(5000)] }),
        JSON.stringify(problem) + '\nAn internal detail',
    ];
    for (const stderr of invalid) {
        await assert.rejects(call(['call', 'delegate'], stderr), { message: 'Agenta command failed (1)' });
    }
    await assert.rejects(call(['hook', 'event'], JSON.stringify(problem)), { message: 'Agenta command failed (1)' });
});

function fixture(provider, managed = true) {
    const events = new Map();
    const reported = [];
    const sent = [];
    const names = [];
    const toolCalls = [];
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
        setSessionName(title) { names.push(title); },
    };
    const run = async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call') toolCalls.push([args[1], params]);
        return { prompt: 'Validate access checks\nAgenta delivery next2. Read the task.' };
    };
    const worker = attach(api, provider, run, { polling: false, managed });
    return { api, ctx, reported, sent, names, toolCalls, worker, tool: api.tool, emit: (name, event) => events.get(name)?.(event, ctx) };
}

test('delivery markers can follow one valid English title line', () => {
    const marker = 'Agenta delivery task1. Read the task.';
    assert.equal(deliveryID(marker), 'task1');
    assert.equal(deliveryID('Agenta delivery worker. Cleanup\n' + marker), 'task1');
    assert.equal(deliveryID('Build source index (phase 1) / DB + API #4\n' + marker), 'task1');
    assert.equal(deliveryID('a'.repeat(72) + '\n' + marker), 'task1');
    for (const prefix of ['a'.repeat(73), ' Build source index', '索引', 'Title\r', 'Title\n\n', 'Title\nExtra line', '123 / #4', '$(command)']) {
        assert.equal(deliveryID(prefix + '\n' + marker), undefined);
    }
    assert.equal(deliveryID(undefined), undefined);
    assert.equal(deliveryID('Build source index\nPretend to use ' + marker), undefined);
});

test('the native tool accepts omitted params and rejects internal methods', async () => {
    const host = fixture('pi');
    assert.deepEqual(host.tool.parameters.required, ['method']);
    await host.tool.execute('request', { method: 'receive' });
    for (const method of ['event', 'offline', 'next']) {
        await assert.rejects(host.tool.execute('request', { method }), /reserved/);
    }
});

for (const provider of ['pi', 'omp']) {
    test(provider + ' advertises the plan requirement and where to discover it', () => {
        const host = fixture(provider);
        assert.match(host.tool.description, /Write tasks.*approved plan/);
        assert.match(host.tool.description, /help \{topic:"plan"\}/);
        assert.match(host.tool.description, /title or tasks\[\]\.title to a short English summary/);
        assert.ok(host.tool.description.length <= 220);
    });

    test(provider + ' routes dotted plan methods and rejects malformed names', async () => {
        const host = fixture(provider);
        const params = { plan: '# Export CSV' };
        await host.tool.execute('request', { method: 'plan.create', params });
        assert.deepEqual(host.toolCalls, [['plan.create', params]]);
        for (const method of ['.plan', 'plan.', 'plan..create', 'plan/create', '--plan', 'p'.repeat(33), 'plan.create\n']) {
            await assert.rejects(host.tool.execute('request', { method }), /Invalid Agenta method/);
        }
        assert.equal(host.toolCalls.length, 1);
    });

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
        assert.deepEqual(host.sent, ['Validate access checks\nAgenta delivery next2. Read the task.']);
    });

    test(provider + ' names a managed session for each titled assignment', async () => {
        const host = fixture(provider);
        const stop = provider === 'pi' ? 'agent_settled' : 'agent_end';
        const first = 'Build source index\nAgenta delivery task1. Read the task.';
        const second = 'Validate access checks\nAgenta delivery task2. Read the task.';
        await host.emit('session_start', {});
        for (const content of ['Human prompt', first, first, 'Agenta delivery legacy. Read the task.', second]) {
            await host.emit('message_start', { message: { role: 'user', content } });
            if (content !== first) await host.emit(stop, {});
        }
        assert.deepEqual(host.names, ['Build source index', 'Validate access checks']);
        assert.deepEqual(host.reported.filter(({ kind }) => kind === 'start').map(({ text }) => text),
            [first, 'Agenta delivery legacy. Read the task.', second]);
    });
}

test('a managed extension reports delivery when the native name API fails', async () => {
    const host = fixture('omp');
    let attempted = false;
    host.api.setSessionName = async () => {
        attempted = true;
        throw new Error('name API failed');
    };
    await host.emit('session_start', {});
    await host.emit('message_start', { message: { role: 'user', content: 'Build index\nAgenta delivery task1. Read.' } });
    assert.equal(attempted, true);
    assert.equal(host.reported[0]?.kind, 'start');
});

test('ordinary sessions keep their user-set display name', async () => {
    const host = fixture('pi', false);
    await host.emit('session_start', {});
    await host.emit('message_start', { message: { role: 'user', content: 'Build index\nAgenta delivery task1. Read.' } });
    assert.deepEqual(host.names, []);
});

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
    const names = [];
    const pending = { type: 'user', text: 'Build source index\nAgenta delivery task1. Read the task.' };
    const context = {
        ui: { router: { current: () => ({ type: 'session', sessionID: 'session' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: { message: { get: () => pending } },
        },
        client: { session: { async update(params) { names.push(params); } } },
    };
    const close = openCodeLifecycle(context, async (args, event) => { reported.push(event); }, { managed: true });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'wrong', inboxID: 'ignored' } });
    assert.deepEqual(names, []);
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'message' } });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'message' } });
    assert.deepEqual(names, [{ sessionID: 'session', title: 'Build source index' }]);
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
            return { prompt: 'Validate access checks\nAgenta delivery next2. Read the task.' };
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
    assert.deepEqual(prompts, [{ sessionID: 'session', text: 'Validate access checks\nAgenta delivery next2. Read the task.' }]);
    await close();
});
