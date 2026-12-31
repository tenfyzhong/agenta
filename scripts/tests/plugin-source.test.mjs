import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const project = fileURLToPath(new URL('../..', import.meta.url));

test('make plugin uses the published current branch without changing the checkout', t => {
    const root = mkdtempSync(join(tmpdir(), 'agenta-plugin-'));
    t.after(() => rmSync(root, { recursive: true, force: true }));
    const upstream = join(root, 'upstream');
    const checkout = join(root, 'checkout');
    const binary = join(root, 'agenta');
    execFileSync('go', ['build', '-o', binary, './cmd/agenta'], { cwd: project });
    const run = (cwd, tool, ...args) => execFileSync(tool, args, {
        cwd, encoding: 'utf8', stdio: 'pipe',
        env: { PATH: process.env.PATH, HOME: root, GIT_CONFIG_NOSYSTEM: '1' },
    });
    const git = (cwd, ...args) => run(cwd, 'git', '-c', 'user.name=Plugin Test',
        '-c', 'user.email=plugin@example.com', ...args);
    git(root, 'init', '-b', 'fix/example', upstream);
    const skill = 'plugins/agenta/skills/agenta/SKILL.md';
    mkdirSync(join(upstream, 'plugins/agenta/skills/agenta'), { recursive: true });
    writeFileSync(join(upstream, skill), 'published');
    git(upstream, 'add', '.');
    git(upstream, 'commit', '-s', '-m', 'Publish');
    git(root, 'clone', upstream, checkout);
    git(checkout, 'config', 'url.' + upstream + '.insteadOf', 'https://github.com/tenfyzhong/agenta.git');
    for (const name of ['Makefile', 'scripts']) symlinkSync(join(project, name), join(checkout, name));
    const install = () => run(checkout, 'make', '-s', 'plugin', 'GO=echo', 'OUTPUT=' + binary, 'HOSTS=opencode');
    writeFileSync(join(checkout, skill), 'unpublished');
    git(checkout, 'branch', '--unset-upstream');
    assert.match(install(), /github:tenfyzhong\/agenta#fix\/example::path:plugins\/agenta/);
    assert.equal(readFileSync(join(checkout, skill), 'utf8'), 'unpublished');
    const installed = join(root, '.config/opencode/skills/agenta/SKILL.md');
    assert.match(readFileSync(installed, 'utf8'), /^published/);
    writeFileSync(join(upstream, skill), 'remote update');
    git(upstream, 'commit', '-s', '-am', 'Refresh published skill');
    install();
    assert.match(readFileSync(installed, 'utf8'), /^remote update/);
    assert.equal(readFileSync(join(checkout, skill), 'utf8'), 'unpublished');
    git(checkout, 'switch', '-c', 'unpublished');
    assert.throws(install, /unpublished/);
    git(checkout, 'switch', '--detach');
    assert.throws(install, /detached HEAD/);
    assert.match(readFileSync(installed, 'utf8'), /^remote update/);
});
