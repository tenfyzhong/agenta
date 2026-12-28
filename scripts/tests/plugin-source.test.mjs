import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';

import { refreshPluginCheckout } from '../plugin-source.mjs';

const git = (cwd, ...args) => execFileSync('git', ['-C', cwd, '-c', 'core.hooksPath=/dev/null',  ...args], {
    encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
}).trim();

test('plugin install fast-forwards the tracked branch in place', (t) => {
    const root = mkdtempSync(join(tmpdir(), 'agenta-plugin-'));
    t.after(() => rmSync(root, { recursive: true, force: true }));
    const upstream = join(root, 'upstream');
    const install = join(root, 'install');
    git(root, 'init', '--initial-branch', 'main', upstream);
    git(upstream, 'switch', '--create', 'plugin-test');
    writeFileSync(join(upstream, 'test.txt'), 'initial');
    git(upstream, 'add', 'test.txt');
    git(upstream, '-c', 'user.name=Plugin Test', '-c', 'user.email=plugin@example.com', '-c', 'commit.gpgSign=false', 'commit', '-m', 'Initial package');
    git(root, 'clone', '--branch', 'plugin-test', upstream, install);

    writeFileSync(join(upstream, 'test.txt'), 'updated');
    git(upstream, '-c', 'user.name=Plugin Test', '-c', 'user.email=plugin@example.com', '-c', 'commit.gpgSign=false', 'commit', '-am', 'Update package');
    assert.equal(refreshPluginCheckout(install), 'updated');
    assert.equal(readFileSync(join(install, 'test.txt'), 'utf8'), 'updated');
    assert.equal(git(install, 'branch', '--show-current'), 'plugin-test');

    writeFileSync(join(install, 'test.txt'), 'uncommitted');
    assert.equal(refreshPluginCheckout(install), 'local');
    assert.equal(readFileSync(join(install, 'test.txt'), 'utf8'), 'uncommitted');
    git(install, 'branch', '--unset-upstream');
    git(install, 'restore', 'test.txt');
    assert.equal(refreshPluginCheckout(install), 'local');
});
