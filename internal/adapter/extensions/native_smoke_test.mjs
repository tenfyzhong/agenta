import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

for (const provider of ['pi', 'omp']) {
    test(provider + ' loads the extension without user configuration or inference', {
        skip: !process.env.AGENTA_TEST_NATIVE,
        timeout: 20000,
    }, async (t) => {
        const directory = await mkdtemp(join(tmpdir(), 'agenta-native-'));
        const extension = fileURLToPath(new URL(`../../../plugins/agenta/workers/${provider}.ts`, import.meta.url));
        const flags = provider === 'pi'
            ? ['-e', extension, '--offline', '--no-context-files']
            : ['--trusted-extension', extension, '--offline', '--no-lsp', '--no-rules'];
        const blockReport = join(directory, 'block.json');
        let agentEnv = { OPENAI_API_KEY: 'test-only-no-model-requests' };
        if (provider === 'pi') {
            const binary = join(directory, 'agenta');
            await writeFile(binary, [
                '#!/bin/sh',
                'if [ "$1" = call ] && [ "$2" = block ]; then',
                '    /bin/cat > "$AGENTA_SMOKE_BLOCK_PATH"',
                'fi',
                'printf "{}\\n"',
                '',
            ].join('\n'), { mode: 0o700 });
            // No provider credentials are available even if the guard fails.
            agentEnv = {
                AGENTA_BIN: binary,
                AGENTA_TOKEN: 'credential-smoke',
                AGENTA_EXPECTED_MODEL: 'agenta/fixture-model',
                AGENTA_SMOKE_BLOCK_PATH: blockReport,
            };
        }
        const child = spawn(provider, ['--mode', 'rpc', '--no-extensions', '--no-skills',
            '--session-dir', join(directory, 'sessions'), ...flags], {
            cwd: directory,
            env: {
                PATH: process.env.PATH,
                TERM: 'xterm-256color',
                HOME: directory,
                XDG_CONFIG_HOME: join(directory, 'config'),
                XDG_DATA_HOME: join(directory, 'data'),
                XDG_CACHE_HOME: join(directory, 'cache'),
                XDG_STATE_HOME: join(directory, 'state'),
                PI_CODING_AGENT_DIR: join(directory, 'agent'),
                PI_OFFLINE: '1',
                ...agentEnv,
            },
            stdio: ['pipe', 'pipe', 'pipe'],
        });
        const exited = once(child, 'exit');
        const lines = createInterface({ input: child.stdout });
        let diagnostic = '';
        child.stderr.on('data', (chunk) => { diagnostic += chunk; });
        child.stdin.on('error', () => {});
        t.after(async () => {
            lines.close();
            if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
            await exited;
            await rm(directory, { recursive: true, force: true });
        });
        child.stdin.write(JSON.stringify({ id: 'smoke', type: 'get_commands' }) + '\n');
        if (provider === 'pi') {
            child.stdin.write(JSON.stringify({
                id: 'guard', type: 'prompt', message: 'Agenta delivery smoke1. Receive your task.',
            }) + '\n');
        }
        let commands;
        let guard;
        for await (const line of lines) {
            const event = JSON.parse(line);
            commands ??= event.data?.commands ?? event.commands;
            if (event.type === 'response' && event.id === 'guard') guard = event;
            if (Array.isArray(commands) && (provider !== 'pi' || guard)) break;
            diagnostic = (diagnostic + JSON.stringify({
                type: event.type, id: event.id, fields: Object.keys(event), error: event.error,
            }) + '\n').slice(-8000);
        }
        assert.ok(Array.isArray(commands), diagnostic);
        assert.ok(commands.some(command => command.name === 'agenta-inbox'));
        if (provider === 'pi') {
            assert.equal(guard?.success, true, JSON.stringify(guard));
            assert.equal(guard.data?.disposition, 'handled');
            const report = JSON.parse(await readFile(blockReport, 'utf8'));
            assert.equal(report.delivery, 'smoke1');
            assert.match(report.text, /agenta\/fixture-model/);
        }
    });
}
