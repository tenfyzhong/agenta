import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const project = fileURLToPath(new URL('../..', import.meta.url));

function fixture(t) {
    const directory = mkdtempSync(join(tmpdir(), "agenta developer's tools "));
    t.after(() => rmSync(directory, { recursive: true, force: true }));
    return directory;
}

function make(root, ...args) {
    return execFileSync('make', ['-s', ...args, 'BREW=echo', 'PREFIX=' + root,
        'OUTPUT=' + join(root, 'build', 'agenta')], {
        cwd: project, encoding: 'utf8', stdio: 'pipe', env: { ...process.env, HOME: root,
            GOCACHE: process.env.GOCACHE || execFileSync('go', ['env', 'GOCACHE'], {encoding: 'utf8'}).trim(),
            GOMODCACHE: execFileSync('go', ['env', 'GOMODCACHE'], {encoding: 'utf8'}).trim() },
    }).trim();
}

test('make e2e runs uncached fixture and plan tests without installed agents', t => {
    const output = make(fixture(t), 'e2e', 'GO=echo');
    const command = output.split('\n').find(line => line.startsWith('test '));
    assert.ok(command, output);
    assert.match(command, / -count=1 /);
    assert.match(command, / \.\/cmd\/agenta$/);
    const filter = command.match(/ -run (\S+)/)[1];
    const listed = execFileSync('go', ['test', '-list', filter, './cmd/agenta'],
        { cwd: project, encoding: 'utf8' });
    assert.deepEqual(listed.split('\n').filter(line => line.startsWith('Test')).sort(), [
        'TestCollaborationEndToEnd',
        'TestDaemonAutoUpgrade',
        'TestDaemonDevRebuild',
        'TestDetachedDaemonAndOwnerStop',
        'TestInstallDesktopClients',
        'TestPlanLifecycleThroughCLI',
        'TestRexFixtureDelegationEndToEnd',
        'TestRexFixtureReviewEndToEnd',
        'TestRexFixtureRoleDelegationEndToEnd',
    ]);
});

test('local builds follow the highest reachable stable tag and current commit', t => {
    const root = fixture(t);
    for (const name of ['Makefile', 'scripts']) symlinkSync(join(project, name), join(root, name));
    const run = (cmd, ...args) => execFileSync(cmd, args, {
        cwd: root, encoding: 'utf8', env: { PATH: process.env.PATH, HOME: root, GIT_CONFIG_NOSYSTEM: '1' },
    }).trim();
    const git = (...args) => run('git', '-c', 'user.name=Agenta Test', '-c', 'user.email=test@example.org', ...args);
    const version = (...args) => run('make', '-s', 'build', 'GO=echo', ...args).match(/main.version=(\S+)/)[1];
    const commit = () => git('rev-parse', '--short=12', 'HEAD');
    assert.equal(version(), 'dev');
    git('init', '-q', '-b', 'fixture');
    git('commit', '-s', '--allow-empty', '-m', 'Initial');
    assert.equal(version(), '0.0.0+dev.' + commit());
    for (const tag of ['v1.9.0', '1.10.0', 'v2.0.0-rc.1', 'latest']) git('tag', tag);
    assert.equal(version('VERSION=local'), '1.10.0+dev.' + commit());
    git('commit', '-s', '--allow-empty', '-m', 'Next');
    git('tag', 'v1.11.0');
    assert.equal(version(), '1.11.0+dev.' + commit());
    assert.equal(version('VERSION=1.2.3'), '1.2.3');
    git('switch', '-q', '--detach', 'HEAD~1');
    assert.equal(version(), '1.10.0+dev.' + commit());
});

test('make installs and updates the local executable through Homebrew', t => {
    const root = fixture(t);
    const commit = existsSync(join(project, '.git')) &&
        execFileSync('git', ['rev-parse', '--short=12', 'HEAD'], { cwd: project, encoding: 'utf8' }).trim();
    for (const target of ['install', 'update']) {
        const output = make(root, target, ...(target === 'update' ? ['VERSION=local'] : []));
        assert.ok(output.includes('ruby scripts/homebrew.rb ' + target + ' local ' + join(root, 'build', 'agenta')), output);
        const binary = join(root, 'build', 'agenta');
        const version = execFileSync(binary, ['--version'], { encoding: 'utf8' }).trim();
        if (commit) {
            assert.match(version, /^\d+\.\d+\.\d+\+dev\.[a-f0-9]+$/);
            assert.ok(version.endsWith('.' + commit), version);
        } else {
            assert.equal(version, 'dev');
        }
        assert.ok(!existsSync(join(root, 'bin', 'agenta')));
    }
});

test('stable, HEAD and existing keg selection never rebuild the checkout', t => {
    const root = fixture(t);
    for (const [op, mode] of [['install', 'stable'], ['update', 'head'], ['switch', 'local'], ['switch', 'stable'], ['switch', 'head']]) {
        const output = make(root, op, 'VERSION=' + mode);
        assert.ok(output.includes('ruby scripts/homebrew.rb ' + op + ' ' + mode), output);
    }
    assert.match(make(root, 'uninstall'), /uninstall tenfyzhong\/tap\/agenta/);
    assert.ok(!existsSync(join(root, 'build', 'agenta')));
    assert.throws(() => make(root, 'switch', 'VERSION=oops'), /local, stable or head/);
});

test('local snapshots keep a stable identity for unchanged binaries and include no checkout files', t => {
    const root = fixture(t);
    const binary = join(root, 'agenta');
    const stage = () => execFileSync('ruby', ['-r', './scripts/homebrew.rb', '-e',
        'puts AgentaHomebrew.snapshot(ARGV[0], ARGV[1])', binary, root], { cwd: project, encoding: 'utf8' }).trim();
    writeFileSync(binary, 'first', { mode: 0o755 });
    const first = stage();
    assert.equal(stage(), first);
    assert.match(first, /[0-9a-f]{64}\.tar\.gz$/);
    assert.equal(execFileSync('tar', ['-tzf', first], { encoding: 'utf8' }), 'agenta\n');
    writeFileSync(binary, 'second');
    const second = stage();
    assert.notEqual(first, second);
    assert.equal(execFileSync('tar', ['-xOzf', first, 'agenta'], {encoding: 'utf8'}), 'first');
    assert.equal(execFileSync('tar', ['-xOzf', second, 'agenta'], {encoding: 'utf8'}), 'second');
    assert.ok(readFileSync(second).length > 0);
});

test('local kegs restore the installation time once for daemon rebuild detection', t => {
    const root = fixture(t);
    const code = `
        keg = Pathname(ARGV[0])
        binary = keg/"bin/agenta"
        manifest = keg/"share/agenta/agenta-local.json"
        [binary, manifest].each { |file| file.dirname.mkpath }
        binary.write("agenta")
        File.utime(0, 0, binary)
        manifest.write(JSON.generate(sha256: "digest"))
        File.utime(123, 123, manifest)
        AgentaHomebrew.verify_local(keg, "digest")
        abort unless binary.mtime.to_i == 123
        File.utime(456, 456, binary)
        AgentaHomebrew.verify_local(keg, "digest")
        abort unless binary.mtime.to_i == 456
    `;
    execFileSync('ruby', ['-r', './scripts/homebrew.rb', '-e', code, root], { cwd: project });
});

test('an unavailable local binary leaves the build timestamp unchanged', t => {
    const root = fixture(t);
    const code = `
        begin
          AgentaHomebrew.snapshot(File.join(ARGV[0], "missing"), ARGV[0])
        rescue SystemExit
          puts ENV.fetch("SOURCE_DATE_EPOCH", "unset")
        end
    `;
    const result = spawnSync('ruby', ['-r', './scripts/homebrew.rb', '-e', code, root], {
        cwd: project, encoding: 'utf8', env: { ...process.env, SOURCE_DATE_EPOCH: '12345' },
    });
    assert.equal(result.status, 0, result.stderr);
    assert.match(result.stderr, /Missing local executable/);
    assert.equal(result.stdout.trim(), '12345');
});

test('keg selection refuses a missing version before unlinking a different one', () => {
    const code = `
        Keg = Struct.new(:channel, :rank)
        def AgentaHomebrew.channel(keg)
          keg.channel
        end
        def AgentaHomebrew.order(keg, mode)
          keg.rank
        end
        candidates = [Keg.new("local", 2), Keg.new("head", 8), Keg.new("local", 4)]
        abort unless AgentaHomebrew.select_keg(candidates, "local").rank == 4
        abort unless AgentaHomebrew.select_keg(candidates, "head").rank == 8
        AgentaHomebrew.select_keg(candidates, "stable")
    `;
    const result = spawnSync('ruby', ['-r', './scripts/homebrew.rb', '-e', code], { cwd: project, encoding: 'utf8' });
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, /stable is not installed/);
});
