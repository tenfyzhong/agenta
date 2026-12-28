import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { releaseVersion, resolveTag, targets } from '../package.mjs';

const source = fileURLToPath(new URL('../..', import.meta.url));

function fixture(t) {
    const dir = mkdtempSync(join(tmpdir(), 'agenta distribution '));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    return dir;
}

test('release archives cover the four supported Go targets and use stable tags', () => {
    assert.deepEqual([...targets].sort(), ['darwin-amd64', 'darwin-arm64', 'linux-amd64', 'linux-arm64']);
    for (const tag of ['1.2.3', 'v1.2.3']) assert.equal(releaseVersion(tag), '1.2.3');
    for (const invalid of [undefined, '', 'dev', '1.2', '1.2.03', '1.2.3-rc.1', '../1.2.3', 'v1.2.3\nref=main']) {
        assert.throws(() => releaseVersion(invalid), /tag/);
    }
});

test('release inputs must identify a checked-out tag from main, including on manual retries', t => {
    const cwd = fixture(t);
    const git = (...args) => execFileSync('git', ['-c', 'user.name=Agenta Test',
        '-c', 'user.email=agenta@example.org', ...args], {
        cwd, encoding: 'utf8', env: { PATH: process.env.PATH, HOME: cwd, GIT_CONFIG_NOSYSTEM: '1' },
    }).trim();
    git('init', '-q', '-b', 'fixture');
    git('commit', '-s', '--allow-empty', '-m', 'initial');
    git('tag', '1.2.3');
    git('update-ref', 'refs/remotes/origin/main', 'HEAD');
    const first = git('rev-parse', 'HEAD');
    assert.equal(resolveTag('1.2.3', cwd), first);
    assert.throws(() => resolveTag('1.2.4', cwd), /tag/);
    git('commit', '-s', '--allow-empty', '-m', 'unmerged');
    git('tag', '1.2.4');
    assert.throws(() => resolveTag('1.2.3', cwd), /checkout/);
    assert.throws(() => resolveTag('1.2.4', cwd), /main/);
});

test('make release produces a checksummed, runnable standalone archive', t => {
    const dir = fixture(t);
    const target = process.platform + '-' + (process.arch === 'x64' ? 'amd64' : process.arch);
    const archive = 'agenta-v1.2.3-' + target + '.tar.gz';
    const dist = join(dir, 'output');
    const make = value => execFileSync('make', ['release', 'TAG=v1.2.3', 'TARGET=' + value], {
        cwd: source, env: { ...process.env, DIST: dist }, stdio: 'pipe',
    });
    assert.throws(() => make('../unsupported'), /target/);
    assert.ok(!existsSync(dist));
    make(target);
    assert.deepEqual(readdirSync(dist).sort(), ['SHA256SUMS', archive]);
    const file = join(dist, archive);
    const digest = createHash('sha256').update(readFileSync(file)).digest('hex');
    assert.equal(readFileSync(join(dist, 'SHA256SUMS'), 'utf8'), digest + '  ' + archive + '\n');
    const extracted = join(dir, 'extracted');
    mkdirSync(extracted);
    execFileSync('tar', ['-xzf', file, '-C', extracted]);
    assert.deepEqual(readdirSync(extracted).sort(), ['LICENSE', 'README.md', 'agenta']);
    const cli = (...args) => execFileSync(join(extracted, 'agenta'), args, {
        encoding: 'utf8', env: { HOME: dir, PATH: process.env.PATH },
    });
    assert.equal(cli('version').trim(), '1.2.3');
    assert.equal(JSON.parse(cli('paths')).data, join(dir, '.local/share/agenta'));
    assert.match(cli('help'), /agenta install/);
    const preview = cli('install', '--dry-run', 'all');
    assert.match(preview, /Would install/);
    for (const name of ['agy', 'claude', 'codex', 'omp', 'opencode', 'pi']) {
        assert.ok(preview.includes(name));
    }
    assert.match(cli('uninstall', '--help'), /agenta uninstall/);
    assert.ok(!existsSync(join(dir, '.local/share/agenta')));
    assert.ok(!existsSync(join(dir, '.codex/config.toml')));
});
