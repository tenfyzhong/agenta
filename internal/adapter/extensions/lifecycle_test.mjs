import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { attach, attachRoot } from '../../../plugins/agenta/native.mjs';
import { openCodeLifecycle } from '../../../plugins/agenta/workers/opencode/index.mjs';
import { openCodeRootLifecycle } from '../../../plugins/agenta/opencode/root.mjs';
import { setupWorkerBridge } from '../../../plugins/agenta/workers/opencode/server.mjs';
import { deliveryID, run } from '../../../plugins/agenta/process.mjs';

async function commandFixture(t, body = 'cat >/dev/null\ncat "$0.stderr" >&2\nexit 1\n') {
    const directory = await mkdtemp(join(tmpdir(), 'agenta-command-'));
    const binary = join(directory, 'agenta');
    const previous = process.env.AGENTA_BIN;
    t.after(async () => {
        if (previous === undefined) delete process.env.AGENTA_BIN;
        else process.env.AGENTA_BIN = previous;
        await rm(directory, { recursive: true, force: true });
    });
    await writeFile(binary, '#!/bin/sh\n' + body, { mode: 0o700 });
    process.env.AGENTA_BIN = binary;
    return async (args, stderr) => {
        await writeFile(binary + '.stderr', stderr);
        return run(args, {});
    };
}

test('the native command exposes structured plan errors from calls', async (t) => {
    const call = await commandFixture(t);
    for (const error of ['plan_required', 'plan_review_required', 'plan_superseded', 'plan_conflict', 'plan_read_required', 'coverage_required', 'stance_required']) {
        const problem = { error, message: 'Plan needs attention.', instructions: ['Run the requested plan operation.'] };
        await assert.rejects(call(['call', 'delegate'], JSON.stringify(problem) + '\n'), {
            message: JSON.stringify(problem),
        });
    }
});

test('the native command preserves actionable worker selection errors', async (t) => {
    const call = await commandFixture(t);
    const problem = { error: 'worker_selection', message: 'Unsupported effort', instructions: ['Check workers.list'] };
    await assert.rejects(call(['call', 'delegate'], JSON.stringify(problem) + '\n'), {
        message: JSON.stringify(problem),
    });
    await assert.rejects(call(['call', 'delegate'], JSON.stringify({ ...problem, extra: 'private' })), {
        message: 'Agenta command failed (1)',
    });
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

test('the native command passes root metadata only to its own child', async (t) => {
    await commandFixture(t, [
        'cat >/dev/null',
        'printf \'{"agent":"%s","session":"%s","title":"%s"}\\n\' "$AGENTA_MAIN_AGENT" "$AGENTA_MAIN_SESSION" "$AGENTA_SESSION_TITLE"',
    ].join('\n'));
    const origin = { agent: 'pi', session: 'native-session', title: 'Review Changes' };
    assert.deepEqual(await run(['call', 'delegate'], {}, undefined, origin), origin);
    const legacyTitle = { ...origin, title: 'legacy\0title' };
    assert.deepEqual(await run(['call', 'delegate'], {}, undefined, legacyTitle), { ...origin, title: '' });
    assert.deepEqual(await run(['call', 'delegate'], {}), { agent: '', session: '', title: '' });
});

function fixture(provider, managed = true, options = {}) {
    const events = new Map();
    const reported = [];
    const sent = [];
    const names = [];
    const toolCalls = [];
    const toolOrigins = [];
    const notices = [];
    const ctx = {
        sessionManager: { getSessionId: () => 'native-session' },
        isIdle: () => true,
        hasPendingMessages: () => false,
        ui: {
            getEditorText: () => ctx.draft ?? '',
            notify: (...args) => notices.push(args),
        },
    };
    const api = {
        on(name, handler) { events.set(name, handler); },
        registerTool(tool) { api.tool = tool; },
        async sendUserMessage(prompt) {
            sent.push(prompt);
            return events.get('input')?.({ text: prompt, source: 'extension' }, ctx);
        },
        setSessionName(title) { names.push(title); },
    };
    const run = async (args, params, _signal, origin) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call') {
            toolCalls.push([args[1], params]);
            toolOrigins.push(origin);
        }
        return { prompt: 'Validate access checks\nAgenta delivery next2. Read the task.' };
    };
    const worker = attach(api, provider, run, { polling: false, managed, ...options });
    return { api, ctx, reported, sent, names, notices, toolCalls, toolOrigins, worker, tool: api.tool, emit: (name, event) => events.get(name)?.(event, ctx) };
}

test('Pi and OMP attach native origin metadata only to root calls', async () => {
    for (const agent of ['pi', 'omp']) {
        const root = fixture(agent, false);
        root.api.getSessionName = () => 'Review Changes';
        await root.emit('session_start', {});
        const params = { title: 'Inspect requests', main_agent: 'spoofed', main_session: 'untrusted' };
        await root.tool.execute('root-call', { method: 'delegate', params });
        assert.deepEqual(root.toolCalls, [['delegate', params]]);
        assert.deepEqual(root.toolOrigins, [{ agent, session: 'native-session', title: 'Review Changes' }]);

        const worker = fixture(agent);
        worker.api.getSessionName = root.api.getSessionName;
        await worker.emit('session_start', {});
        await worker.tool.execute('worker-call', { method: 'delegate', params });
        assert.deepEqual(worker.toolOrigins, [undefined]);
    }
});

test('Pi blocks a marked initial delivery when its active model or level changed', async () => {
    const host = fixture('pi', true, { expectedModel: 'openai/intended', expectedEffort: 'high' });
    host.ctx.model = { provider: 'openai', id: 'fallback' };
    host.ctx.thinkingLevel = 'off';
    await host.emit('session_start', {});
    assert.equal(await host.emit('input', { text: 'Human prompt', source: 'interactive' }), undefined);
    assert.deepEqual(host.toolCalls, []);

    const result = await host.emit('input', {
        text: 'Review Selection\nAgenta delivery first1. Receive your task.',
        source: 'interactive',
    });
    assert.deepEqual(result, { action: 'handled' });
    assert.equal(host.toolCalls.length, 1);
    const [[method, payload]] = host.toolCalls;
    assert.equal(method, 'block');
    assert.equal(payload.delivery, 'first1');
    assert.match(payload.text, /openai\/intended.*openai\/fallback/);
    assert.match(payload.text, /high.*off/);
    assert.deepEqual(host.notices, [[payload.text, 'warning']]);
    assert.deepEqual(host.reported, []);

    host.ctx.model = { provider: 'openai', id: 'intended' };
    host.ctx.thinkingLevel = 'high';
    await host.worker.poll();
    assert.deepEqual(host.toolCalls.map(([method]) => method), ['block', 'next']);
    assert.equal(host.sent.length, 1);
});

test('Pi checks agent-submitted follow-ups with the current session selection', async () => {
    const host = fixture('pi', true, { expectedModel: 'intended', expectedEffort: 'high' });
    host.ctx.model = { provider: 'openai', id: 'intended' };
    host.api.getThinkingLevel = () => 'high';
    const text = 'Agenta delivery first1. Receive your task.';
    await host.emit('session_start', {});
    assert.equal(await host.emit('input', { text }), undefined);
    await host.emit('message_start', { message: { role: 'user', content: text } });
    await host.emit('agent_settled', {});
    host.api.getThinkingLevel = () => 'off';
    await host.worker.poll();
    assert.equal(host.sent.length, 1);
    assert.deepEqual(host.toolCalls.map(([method, { delivery }]) => [method, delivery]), [
        ['next', undefined],
        ['block', 'next2'],
    ]);
    assert.match(host.toolCalls[1][1].text, /high.*off/);
});

test('Pi leaves unconfigured and unmanaged inputs on the normal path', async () => {
    for (const host of [fixture('pi'), fixture('pi', false, { expectedModel: 'intended' })]) {
        await host.emit('session_start', {});
        assert.equal(await host.emit('input', { text: 'Agenta delivery first1. Receive your task.' }), undefined);
        assert.deepEqual(host.toolCalls, []);
    }
});

test('delivery markers can follow one valid English title line', () => {
    const marker = 'Agenta delivery task1. Read the task.';
    assert.equal(deliveryID(marker), 'task1');
    assert.equal(deliveryID('Agenta delivery worker. Cleanup\n' + marker), 'task1');
    assert.equal(deliveryID('Build source index (phase 1) / DB + API #4\n' + marker), 'task1');
    assert.equal(deliveryID('a'.repeat(72) + '\n' + marker), 'task1');
    for (const prefix of ['a'.repeat(73), ' Build source index', 'Café index', 'Title\r', 'Title\n\n', 'Title\nExtra line', '123 / #4', '$(command)']) {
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
    test(provider + ' routes dotted methods and rejects malformed names', async () => {
        const host = fixture(provider);
        const params = { draft_id: 'draft' };
        await host.tool.execute('request', { method: 'plan.create', params });
        await host.tool.execute('request', { method: 'roles.list' });
        await host.tool.execute('request', { method: 'workers.list' });
        const calls = [['plan.create', params], ['roles.list', {}], ['workers.list', {}]];
        for (const method of ['.plan', 'plan.', 'plan..create', 'plan/create', '--plan', 'p'.repeat(33), 'plan.create\n']) {
            await assert.rejects(host.tool.execute('request', { method }), /Invalid Agenta method/);
        }
        assert.deepEqual(host.toolCalls, calls);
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
        assert.deepEqual(host.reported.at(-1), { ...host.reported[1], kind: 'takeover', text: '' });
        host.ctx.draft = '';
        await host.worker.poll();
        await host.worker.poll();
        assert.deepEqual(host.sent, ['Validate access checks\nAgenta delivery next2. Read the task.']);
    });

    test(provider + ' keeps the worker open on manual follow-up without forwarding the prompt', async () => {
        const host = fixture(provider);
        await host.emit('session_start', {});
        await host.emit('message_start', { message: { role: 'user', content: 'Agenta delivery task1. Read.' } });
        await host.emit(provider === 'pi' ? 'agent_settled' : 'agent_end', {});
        await host.emit('message_start', { message: { role: 'user', content: 'private question' } });
        const manual = host.reported.at(-1);
        assert.notEqual(manual.turn, host.reported[1].turn);
        assert.equal(manual.kind, 'start');
        assert.equal(manual.text, '');
        await host.worker.poll();
        assert.deepEqual(host.sent, []);
        await host.emit(provider === 'pi' ? 'agent_settled' : 'agent_end', {});
        assert.deepEqual(host.reported.at(-1), { ...manual, kind: 'stop' });
    });

    test(provider + ' retains interrupted active turn on manual prompt for takeover and retry polling', async () => {
        const host = fixture(provider);
        await host.emit('session_start', {});
        // Case 1: first active turn interrupted before settlement (last was undefined).
        await host.emit('message_start', { message: { role: 'user', content: 'Agenta delivery task1. Read.' } });
        const firstTurn = host.reported[0].turn;
        await host.emit('message_start', { message: { role: 'user', content: 'human interruption on turn 1' } });
        const manual1 = host.reported.at(-1).turn;
        assert.notEqual(manual1, firstTurn);
        assert.deepEqual(host.reported.map(event => [event.kind, event.turn]), [
            ['start', firstTurn],
            ['interrupt', firstTurn],
            ['start', manual1],
        ]);
        // The user may run the explicit inbox command after the manual turn.
        await host.emit(provider === 'pi' ? 'agent_settled' : 'agent_end', {});
        await host.worker.poll(true);
        assert.deepEqual(host.sent, ['Validate access checks\nAgenta delivery next2. Read the task.']);

        // Case 2: subsequent active turn interrupted must report the second turn, not stale firstTurn.
        host.reported.length = 0;
        await host.emit('message_start', { message: { role: 'user', content: 'Agenta delivery task2. Read.' } });
        const secondTurn = host.reported[0].turn;
        assert.notEqual(secondTurn, firstTurn);
        await host.emit('message_start', { message: { role: 'user', content: 'human interruption on turn 2' } });
        const manual2 = host.reported.at(-1).turn;
        assert.notEqual(manual2, secondTurn);
        assert.deepEqual(host.reported.filter(event => event.kind !== 'delivery_failed').map(event => [event.kind, event.turn]), [
            ['start', secondTurn],
            ['interrupt', secondTurn],
            ['start', manual2],
        ]);
        assert.deepEqual(host.reported.filter(event => event.kind === 'delivery_failed').map(event => event.turn), ['next2']);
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

test('OpenCode reports the matching delivery and manual turn without private text', async () => {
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
    const original = pending.text;
    pending.text = 'private question';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'manual' } });
    await close();
    assert.deepEqual(reported.map(event => [event.kind, event.session, event.turn, event.text]), [
        ['start', 'session', 'message', original],
        ['stop', 'session', 'message', 'Public result'],
        ['start', 'session', 'manual', ''],
        ['exit', 'session', 'manual', ''],
    ]);
});

test('OpenCode reports the interrupted delivery before a manual turn', async () => {
    const events = new Map();
    const reported = [];
    const pending = { type: 'user', text: 'Build source index\nAgenta delivery task1. Read the task.' };
    const context = {
        ui: { router: { current: () => ({ type: 'session', sessionID: 'session' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: { message: { get: () => pending } },
        },
        client: { session: { async update() {} } },
    };
    const close = openCodeLifecycle(context, async (_args, event) => { reported.push(event); }, { managed: true });

    // Case 1: manual message interrupts the very first active turn (last was undefined).
    const firstText = pending.text;
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'msg1' } });
    pending.text = 'human takeover during first turn';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'manual1' } });
    assert.deepEqual(reported.map(event => [event.kind, event.session, event.turn, event.text]), [
        ['start', 'session', 'msg1', firstText],
        ['interrupt', 'session', 'msg1', ''],
        ['start', 'session', 'manual1', ''],
    ]);
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    assert.deepEqual(reported.at(-1), { kind: 'stop', session: 'session', turn: 'manual1', text: '' });

    // Case 2: manual message interrupts a subsequent active turn (must report msg2, not stale msg1).
    reported.length = 0;
    const secondText = 'Follow up\nAgenta delivery task2. Read the task.';
    pending.text = secondText;
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'msg2' } });
    pending.text = 'human takeover during second turn';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'manual2' } });
    assert.deepEqual(reported.map(event => [event.kind, event.session, event.turn, event.text]), [
        ['start', 'session', 'msg2', secondText],
        ['interrupt', 'session', 'msg2', ''],
        ['start', 'session', 'manual2', ''],
    ]);
    await close();
});

test('OpenCode fetches a follow-up only after an explicit idle-session command when polling is disabled', async () => {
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
    }, { managed: true, polling: false });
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

test('OpenCode waits for explicit handback before auto-polling after manual takeover', async () => {
    const events = new Map();
    const prompts = [];
    let running = true;
    let requested = 0;
    let brokerTakenOver = true;
    const pending = { type: 'user', text: 'Agenta delivery first. Read the task.' };
    const context = {
        ui: { router: { current: () => ({ type: 'session', sessionID: 'session' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: {
                status: () => running ? 'running' : 'idle',
                message: { get: () => pending },
            },
        },
        client: { session: { async prompt(params) { prompts.push(params); } } },
    };
    const close = openCodeLifecycle(context, async (args) => {
        if (args[0] === 'call' && args[1] === 'read') {
            return { taken_over: brokerTakenOver };
        }
        if (args[0] === 'call' && args[1] === 'next') {
            requested++;
            if (requested === 1) {
                return { prompt: 'Round two\nAgenta delivery next2. Read the task.' };
            }
            return { prompt: 'Round three\nAgenta delivery next3. Read the task.' };
        }
        return {};
    }, { managed: true, polling: true, pollIntervalMs: 15 });

    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'msg1' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    await new Promise(resolve => setTimeout(resolve, 40));
    assert.equal(requested, 0, 'must not auto-poll while OpenCode session status is running');

    running = false;
    await new Promise(resolve => setTimeout(resolve, 60));
    assert.equal(requested, 1);
    assert.deepEqual(prompts, [{ sessionID: 'session', text: 'Round two\nAgenta delivery next2. Read the task.' }]);

    // Deliver the auto-polled turn, finish it, then simulate manual human takeover.
    pending.text = 'Round two\nAgenta delivery next2. Read the task.';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'msg2' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    pending.text = 'human takes over the pane';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'session', inboxID: 'manual1' } });
    const before = requested;
    await new Promise(resolve => setTimeout(resolve, 60));
    assert.equal(requested, before, 'auto-polling must stop after manual takeover');
    await events.get('session.execution.succeeded')({ data: { sessionID: 'session' } });
    brokerTakenOver = false;
    await new Promise(resolve => setTimeout(resolve, 60));
    assert.ok(requested > before, 'explicit handback should restore automatic follow-ups');
    await close();
});

test('OpenCode recovers from prompt rejection and confirms bound session across route switches', async () => {
    const events = new Map();
    const reported = [];
    let currentRoute = { type: 'session', sessionID: 'ses_oc1' };
    let failNextPrompt = true;
    let promptCalls = 0;
    let nextCalls = 0;
    const pending = { type: 'user', text: 'Agenta delivery first1. Read the task.' };
    const context = {
        ui: {
            router: { current: () => currentRoute },
            toast: { show() {} },
        },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: {
                status: () => 'idle',
                message: { get: () => pending },
            },
        },
        client: {
            session: {
                async prompt() {
                    promptCalls++;
                    if (failNextPrompt) {
                        failNextPrompt = false;
                        throw new Error('session busy');
                    }
                },
            },
        },
    };
    let command;
    context.keymap = { layer(factory) { [command] = factory().commands; } };
    const close = openCodeLifecycle(context, async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call' && args[1] === 'next') {
            nextCalls++;
            return { prompt: `Follow up\nAgenta delivery next${nextCalls}. Read the task.` };
        }
        return {};
    }, { managed: true, polling: false });

    // Bind initial session and finish first turn.
    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc1', inboxID: 'msg1' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc1' } });

    // Prompt rejects -> must clear submitted and report delivery_failed so queue does not wedge.
    await command.run();
    assert.equal(promptCalls, 1);
    const failed = reported.find(ev => ev.kind === 'delivery_failed');
    assert.ok(failed, 'expected delivery_failed hook event on prompt rejection');
    assert.equal(failed.turn, 'next1');

    // Subsequent delivery succeeds even if user switched routes before inbox.delivered arrives.
    await command.run();
    assert.equal(promptCalls, 2);
    currentRoute = { type: 'home' };
    pending.text = 'Follow up\nAgenta delivery next2. Read the task.';
    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc1', inboxID: 'msg2' } });
    assert.ok(
        reported.some(ev => ev.kind === 'start' && ev.session === 'ses_oc1' && ev.turn === 'msg2'),
        'bound session delivery confirmation must not be dropped on route switch',
    );
    await close();
});

test('OpenCode unblocks hung prompt and missing confirmation without auto-resubmitting', async () => {
    for (const mode of ['hung_prompt', 'missing_confirmation']) {
        const events = new Map();
        const reported = [];
        const prompts = [];
        let nextCalls = 0;
        let resolveHung;
        const messages = new Map([
            ['msg1', { type: 'user', text: 'Agenta delivery first1. Read the task.' }],
        ]);
        const context = {
            ui: {
                router: { current: () => ({ type: 'session', sessionID: 'ses_oc_timeout' }) },
                toast: { show() {} },
            },
            data: {
                on(name, handler) { events.set(name, handler); return () => events.delete(name); },
                session: {
                    status: () => 'idle',
                    message: { get: (_sid, id) => messages.get(id) },
                },
            },
            client: {
                session: {
                    prompt(params) {
                        prompts.push(params);
                        if (prompts.length === 1 && mode === 'hung_prompt') {
                            return new Promise(resolve => { resolveHung = resolve; });
                        }
                        return Promise.resolve();
                    },
                },
            },
        };
        let command;
        context.keymap = { layer(factory) { [command] = factory().commands; } };
        const close = openCodeLifecycle(context, async (args, params) => {
            if (args[0] === 'hook') reported.push(params);
            if (args[0] === 'call' && args[1] === 'next') {
                nextCalls++;
                if (nextCalls === 1) return { prompt: 'Turn two\nAgenta delivery next1. Read the task.' };
                if (nextCalls === 2) return { prompt: 'Turn two retry\nAgenta delivery next2. Read the task.' };
                return { prompt: '' };
            }
            return {};
        }, { managed: true, polling: false, promptTimeoutMs: 25, confirmTimeoutMs: 25 });

        await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_timeout', inboxID: 'msg1' } });
        await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc_timeout' } });

        // Kick off delivery next1: either prompt hangs or resolves without inbox.delivered.
        const runPromise = command.run();
        await new Promise(resolve => setTimeout(resolve, 60));
        assert.equal(prompts.length, 1, `${mode}: must never auto-resubmit timed-out delivery`);
        const failures = reported.filter(ev => ev.kind === 'delivery_failed');
        assert.equal(failures.length, 1, `${mode}: expected exactly one delivery_failed report`);
        assert.equal(failures[0].turn, 'next1');
        assert.equal(command.enabled(), true, `${mode}: queue must not stay wedged after timeout`);

        // Owner retries with next2 -> plugin must accept and deliver next2 cleanly.
        await command.run();
        assert.equal(prompts.length, 2, `${mode}: expected retried next2 prompt submission`);
        messages.set('msg2', { type: 'user', text: 'Turn two retry\nAgenta delivery next2. Read the task.' });
        await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_timeout', inboxID: 'msg2' } });
        assert.ok(
            reported.some(ev => ev.kind === 'start' && ev.turn === 'msg2'),
            `${mode}: retried delivery must confirm cleanly`,
        );

        // Late settlement of the hung first prompt must not emit duplicate delivery_failed or clobber state.
        if (resolveHung) resolveHung();
        await runPromise;
        assert.equal(reported.filter(ev => ev.kind === 'delivery_failed').length, 1);
        await close();
    }
});

test('OpenCode retries transient unavailable message.get on inbox.delivered before confirming', async () => {
    const events = new Map();
    const reported = [];
    let reads = 0;
    let nextCalls = 0;
    const context = {
        ui: {
            router: { current: () => ({ type: 'session', sessionID: 'ses_oc_race' }) },
            toast: { show() {} },
        },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: {
                status: () => 'idle',
                message: {
                    get(_sid, id) {
                        if (id === 'msg1') return { type: 'user', text: 'Agenta delivery first1. Read the task.' };
                        reads++;
                        if (reads < 3) return undefined;
                        return { type: 'user', text: 'Delayed read\nAgenta delivery next1. Read the task.' };
                    },
                },
            },
        },
        client: { session: { async prompt() {} } },
    };
    let command;
    context.keymap = { layer(factory) { [command] = factory().commands; } };
    const close = openCodeLifecycle(context, async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call' && args[1] === 'next') {
            nextCalls++;
            if (nextCalls === 1) return { prompt: 'Delayed read\nAgenta delivery next1. Read the task.' };
            return { prompt: '' };
        }
        return {};
    }, { managed: true, polling: false, confirmTimeoutMs: 120, messageRetryMs: 10, messageRetries: 5 });

    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_race', inboxID: 'msg1' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc_race' } });

    await command.run();
    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_race', inboxID: 'msg2' } });
    await new Promise(resolve => setTimeout(resolve, 150));

    assert.equal(reported.filter(ev => ev.kind === 'delivery_failed').length, 0, 'transient message.get miss must not fail delivery');
    assert.ok(reported.some(ev => ev.kind === 'start' && ev.turn === 'msg2'), 'expected start confirmation after retry read');
    await close();
});

test('OpenCode ignores delayed timed-out delivery A after replacement B is active', async () => {
    const events = new Map();
    const reported = [];
    const messages = new Map([
        ['msg1', { type: 'user', text: 'Agenta delivery first1. Read the task.' }],
    ]);
    let nextCalls = 0;
    const context = {
        ui: {
            router: { current: () => ({ type: 'session', sessionID: 'ses_oc_stale' }) },
            toast: { show() {} },
        },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: {
                status: () => 'idle',
                message: { get: (_sid, id) => messages.get(id) },
            },
        },
        client: { session: { async prompt() {} } },
    };
    let command;
    context.keymap = { layer(factory) { [command] = factory().commands; } };
    const close = openCodeLifecycle(context, async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call' && args[1] === 'next') {
            nextCalls++;
            if (nextCalls === 1) return { prompt: 'Attempt A\nAgenta delivery delA. Read the task.' };
            if (nextCalls === 2) return { prompt: 'Attempt B\nAgenta delivery delB. Read the task.' };
            return { prompt: '' };
        }
        return {};
    }, { managed: true, polling: false, promptTimeoutMs: 20, confirmTimeoutMs: 20 });

    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_stale', inboxID: 'msg1' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc_stale' } });

    // Attempt A times out without confirmation.
    await command.run();
    await new Promise(resolve => setTimeout(resolve, 50));
    assert.ok(reported.some(ev => ev.kind === 'delivery_failed' && ev.turn === 'delA'));

    // Owner retries -> Attempt B is claimed and starts.
    await command.run();
    messages.set('msgB', { type: 'user', text: 'Attempt B\nAgenta delivery delB. Read the task.' });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_stale', inboxID: 'msgB' } });
    assert.ok(reported.some(ev => ev.kind === 'start' && ev.turn === 'msgB'));

    // Delayed inbox.delivered for timed-out A arrives while B is active -> must NOT interrupt B!
    messages.set('msgA', { type: 'user', text: 'Attempt A\nAgenta delivery delA. Read the task.' });
    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_stale', inboxID: 'msgA' } });
    assert.equal(
        reported.filter(ev => ev.kind === 'interrupt' && ev.turn === 'msgB').length,
        0,
        'delayed timed-out delivery A must NOT interrupt active replacement B',
    );

    // B finishes cleanly and reports stop for msgB.
    await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc_stale' } });
    assert.ok(reported.some(ev => ev.kind === 'stop' && ev.turn === 'msgB'));
    await close();
});

test('OpenCode preserves event order when execution interrupts during message.get retry', async () => {
    const events = new Map();
    const reported = [];
    let reads = 0;
    let nextCalls = 0;
    const context = {
        ui: {
            router: { current: () => ({ type: 'session', sessionID: 'ses_oc_order' }) },
            toast: { show() {} },
        },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: {
                status: () => 'idle',
                message: {
                    get(_sid, id) {
                        if (id === 'msg1') return { type: 'user', text: 'Agenta delivery first1. Read the task.' };
                        if (id === 'msg3') return { type: 'user', text: 'Next turn\nAgenta delivery next2. Read the task.' };
                        reads++;
                        if (reads < 3) return undefined;
                        return { type: 'user', text: 'Interrupted turn\nAgenta delivery next1. Read the task.' };
                    },
                },
            },
        },
        client: { session: { async prompt() {} } },
    };
    let command;
    context.keymap = { layer(factory) { [command] = factory().commands; } };
    const close = openCodeLifecycle(context, async (args, params) => {
        if (args[0] === 'hook') reported.push(params);
        if (args[0] === 'call' && args[1] === 'next') {
            nextCalls++;
            if (nextCalls === 1) return { prompt: 'Interrupted turn\nAgenta delivery next1. Read the task.' };
            if (nextCalls === 2) return { prompt: 'Next turn\nAgenta delivery next2. Read the task.' };
            return { prompt: '' };
        }
        return {};
    }, { managed: true, polling: false, confirmTimeoutMs: 200, messageRetryMs: 15, messageRetries: 5 });

    await events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_order', inboxID: 'msg1' } });
    await events.get('session.execution.succeeded')({ data: { sessionID: 'ses_oc_order' } });

    await command.run();
    // Fire inbox.delivered (which will miss message.get twice) AND immediately fire execution.interrupted before read resolves!
    const deliveredP = events.get('session.inbox.delivered')({ data: { sessionID: 'ses_oc_order', inboxID: 'msg2' } });
    const interruptedP = events.get('session.execution.interrupted')({ data: { sessionID: 'ses_oc_order' } });
    await Promise.all([deliveredP, interruptedP]);

    const kinds = reported.filter(ev => ev.turn === 'msg2').map(ev => ev.kind);
    assert.deepEqual(kinds, ['start', 'interrupt'], 'execution.interrupted must run after delayed inbox.delivered read');
    assert.equal(command.enabled(), true, 'active turn must not be stranded after interrupt during lookup');

    // Next delivery must be claimable immediately.
    await command.run();
    assert.equal(nextCalls, 2);
    await close();
});

test('Pi and OMP root extensions watch delegated teams and wake only when idle and editor is empty', async () => {
    for (const provider of ['pi', 'omp']) {
        const events = new Map();
        const sent = [];
        const watches = [];
        let stopped = 0;
        let idle = false;
        let draft = 'user typing';
        let registeredTool = false;
        const ctx = {
            sessionManager: { getSessionId: () => 'root-session' },
            isIdle: () => idle,
            hasPendingMessages: () => false,
            ui: { getEditorText: () => draft, notify: () => {} },
        };
        const api = {
            on(name, handler) { events.set(name, handler); },
            registerTool() { registeredTool = true; },
            async sendUserMessage(prompt) { sent.push(prompt); },
        };
        const watch = (team, after, onEvent, onError, origin) => {
            const entry = { team, after, onEvent, origin };
            watches.push(entry);
            return { stop() { stopped++; } };
        };
        attachRoot(api, provider, { managed: false, watch });
        assert.equal(registeredTool, false);
        await events.get('session_start')?.({}, ctx);

        const toolName = 'bash';
        await events.get('message_end')?.({
            message: {
                role: 'toolResult',
                toolName,
                content: [{ type: 'text', text: JSON.stringify({ team: 'gteam1', cursor: 3, watch_command: 'agenta wait --team gteam1 --after 3' }) }],
            },
        }, ctx);
        assert.equal(watches.length, 1);
        assert.equal(watches[0].team, 'gteam1');
        assert.equal(watches[0].after, 3);
        assert.deepEqual(watches[0].origin, { agent: provider, session: 'root-session' });

        // Emit event while busy and editor has draft -> must wait.
        watches[0].onEvent({ team: 'gteam1', cursor: 5, prompt: 'Agenta update for team gteam1. Call receive.', events: [{ seq: 5 }], all_done: true });
        assert.deepEqual(sent, []);

        idle = true;
        await events.get(provider === 'pi' ? 'agent_settled' : 'agent_end')?.({}, ctx);
        assert.deepEqual(sent, []);

        draft = '';
        await events.get(provider === 'pi' ? 'agent_settled' : 'agent_end')?.({}, ctx);
        assert.deepEqual(sent, ['Agenta update for team gteam1. Call receive.']);

        await events.get('session_shutdown')?.({}, ctx);
        assert.equal(stopped, 1);
    }
});

function delegationReceipt(team, cursor) {
    return [{ type: 'text', text: JSON.stringify({ team, cursor, watch_command: `agenta wait --team ${team} --after ${cursor}` }) }];
}

for (const provider of ['pi', 'omp', 'opencode']) {
    test(`${provider} retains every team's wake and reuses active watchers`, async (t) => {
        const handlers = new Map();
        const on = (name, handler) => { handlers.set(name, handler); };
        const sent = [];
        const notices = [];
        const watches = [];
        const watch = (team, after, emit, error) => {
            watches.push({ team, after, emit, error });
            return { stop() {} };
        };
        let idle = false;
        let delegate, settle;
        if (provider === 'opencode') {
            const close = openCodeRootLifecycle({
                ui: { toast: { show: ({ message }) => notices.push(message) } },
                data: { on, session: { status: () => idle ? 'idle' : 'running' } },
                client: { session: { prompt: async ({ text }) => sent.push(text) } },
            }, { managed: false, watch });
            t.after(close);
            delegate = (content) => handlers.get('session.part.updated')({ data: { sessionID: 'root',
                part: { type: 'tool', name: 'shell', state: { status: 'completed', content } } } });
            settle = () => handlers.get('session.execution.succeeded')({ data: { sessionID: 'root' } });
        } else {
            attachRoot({ on, sendUserMessage: async text => sent.push(text) }, provider, { managed: false, watch });
            t.after(() => handlers.get('session_shutdown')());
            handlers.get('session_start')({}, { isIdle: () => idle, hasPendingMessages: () => false,
                ui: { getEditorText: () => '', notify: text => notices.push(text) } });
            delegate = content => handlers.get('message_end')({ message: { role: 'toolResult', toolName: 'bash', content } });
            settle = () => handlers.get(provider === 'pi' ? 'agent_settled' : 'agent_end')();
        }
        delegate(delegationReceipt('gA', 1));
        delegate(delegationReceipt('gA', 5));
        delegate(delegationReceipt('gB', 0));
        assert.deepEqual(watches.map(w => [w.team, w.after]), [['gA', 1], ['gB', 0]]);
        watches[0].emit({ cursor: 6, prompt: 'first team', all_done: true });
        watches[1].emit({ cursor: 1, prompt: 'second team', all_done: true });
        assert.equal(watches.length, 2, 'no restart when the stream covered the latest receipt');
        assert.deepEqual(sent, []);
        idle = true;
        await settle();
        assert.deepEqual(sent, ['first team\nsecond team']);
        delegate(delegationReceipt('gC', 0));
        watches.at(-1).error(new Error('watch interrupted'));
        assert.deepEqual(notices, ['watch interrupted']);
        delegate(delegationReceipt('gC', 0));
        assert.equal(watches.length, 4, 'retry after listener exit');
        watches[2].emit({ prompt: 'stale', all_done: true });
        assert.equal(sent.length, 1, 'ignore callbacks from a closed listener');

        // An older all_done page may already be in the pipe when we delegate again.
        delegate(delegationReceipt('gC', 7));
        assert.equal(watches.length, 4);
        watches[3].emit({ cursor: 5, all_done: true });
        assert.equal(watches.length, 5, 'recheck a stale terminal page once');
        assert.equal(watches[4].after, 5, 'do not skip unread events before the new receipt');
        watches[4].emit({ cursor: 5, all_done: true });
        assert.equal(watches.length, 5, 'no restart loop for an empty inbox');
    });
}

test('Pi and OMP root extensions no-op inside managed workers', () => {
    const registered = [];
    const api = { on(name) { registered.push(name); } };
    attachRoot(api, 'pi', { managed: true });
    assert.deepEqual(registered, []);
});

test('OpenCode root plugin watches delegated teams and wakes the idle session', async () => {
    const events = new Map();
    const prompts = [];
    const watches = [];
    let stopped = 0;
    let status = 'running';
    const context = {
        ui: { router: { current: () => ({ type: 'session', sessionID: 'ses_root1' }) } },
        data: {
            on(name, handler) { events.set(name, handler); return () => events.delete(name); },
            session: { status: () => status },
        },
        client: { session: { async prompt(params) { prompts.push(params); } } },
    };
    const watch = (team, after, onEvent) => {
        const entry = { team, after, onEvent };
        watches.push(entry);
        return { stop() { stopped++; } };
    };
    const close = openCodeRootLifecycle(context, { managed: false, watch });
    await events.get('session.part.updated')?.({
        data: {
            sessionID: 'ses_root1',
            part: {
                type: 'tool',
                name: 'shell',
                state: {
                    status: 'completed',
                    content: [{ type: 'text', text: JSON.stringify({ team: 'gteam2', cursor: 1, watch_command: 'agenta wait --team gteam2 --after 1' }) }],
                },
            },
        },
    });
    assert.equal(watches.length, 1);
    watches[0].onEvent({ team: 'gteam2', cursor: 2, prompt: 'Agenta update for team gteam2.', events: [{ seq: 2 }], all_done: true });
    assert.deepEqual(prompts, []);

    status = 'idle';
    await events.get('session.execution.succeeded')?.({ data: { sessionID: 'ses_root1' } });
    assert.deepEqual(prompts, [{ sessionID: 'ses_root1', text: 'Agenta update for team gteam2.' }]);

    await close();
    assert.equal(stopped, 1);
});

test('OpenCode root plugin no-ops inside managed workers', async () => {
    const subscribed = [];
    const context = {
        data: { on(name) { subscribed.push(name); return () => {}; } },
    };
    const close = openCodeRootLifecycle(context, { managed: true });
    assert.deepEqual(subscribed, []);
    await close();
});


test('OpenCode worker bridge sends only structured Agenta CLI calls', async () => {
    const calls = [];
    let tool;
    const ctx = { tool: { transform(edit) {
        edit({ add(value) { tool = value; } });
    } } };
    const invoke = async (argv, params) => {
        calls.push([argv, params]);
        return { events: [] };
    };
    await setupWorkerBridge(ctx, { managed: false, invoke });
    assert.equal(tool, undefined);
    await setupWorkerBridge(ctx, { managed: true, invoke });
    assert.equal(tool.name, 'agenta');
    assert.equal(tool.options.codemode, false);
    assert.deepEqual(await tool.execute({ method: 'receive' }, {}), { content: '{"events":[]}' });
    assert.deepEqual(calls, [[['call', 'receive'], {}]]);
    for (const method of ['stop;echo injected', 'next', 'event', 'offline', 'dashboard.snapshot']) {
        await assert.rejects(tool.execute({ method }, {}));
    }
    assert.equal(calls.length, 1);
});
