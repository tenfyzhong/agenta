import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const project = fileURLToPath(new URL('..', import.meta.url));
export const targets = ['darwin-amd64', 'darwin-arm64', 'linux-amd64', 'linux-arm64'];

export function releaseVersion(tag) {
    if (!/^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/.test(tag)) {
        throw new Error('Expected a stable release tag such as 1.2.3 or v1.2.3');
    }
    return tag.replace(/^v/, '');
}

export function resolveTag(tag, cwd = project) {
    releaseVersion(tag);
    const git = (...args) => execFileSync('git', args, { cwd, stdio: 'pipe', encoding: 'utf8' }).trim();
    const sha = git('rev-parse', '--verify', 'refs/tags/' + tag + '^{commit}');
    if (sha !== git('rev-parse', 'HEAD')) throw new Error('Release tag and checkout do not match');
    git('merge-base', '--is-ancestor', sha, 'refs/remotes/origin/main');
    return sha;
}

function buildArchive(tag, version, target, directory) {
    const [GOOS, GOARCH] = target.split('-');
    const stage = mkdtempSync(join(tmpdir(), 'agenta-archive-'));
    const name = 'agenta-' + tag + '-' + target + '.tar.gz';
    const output = join(directory, name);
    try {
        execFileSync('make', ['build', 'VERSION=' + version, 'OUTPUT=' + join(stage, 'agenta')], {
            cwd: project, stdio: 'inherit', env: { ...process.env, GOOS, GOARCH, CGO_ENABLED: '0' },
        });
        for (const file of ['LICENSE', 'README.md']) copyFileSync(join(project, file), join(stage, file));
        execFileSync('tar', ['-czf', output, '-C', stage, 'agenta', 'LICENSE', 'README.md'], {
            stdio: 'inherit', env: { ...process.env, COPYFILE_DISABLE: '1' },
        });
        const digest = createHash('sha256').update(readFileSync(output)).digest('hex');
        return digest + '  ' + name + '\n';
    } finally {
        rmSync(stage, { recursive: true, force: true });
    }
}

function packageRelease({ TAG, TARGET, DIST = 'dist' }) {
    const version = releaseVersion(TAG);
    if (TARGET && !targets.includes(TARGET)) throw new Error('Unsupported target: ' + TARGET);
    const directory = resolve(DIST);
    mkdirSync(directory, { recursive: true });
    const selected = TARGET ? [TARGET] : targets;
    const checksums = selected.map(target => buildArchive(TAG, version, target, directory));
    writeFileSync(join(directory, 'SHA256SUMS'), checksums.join(''));
}

if (import.meta.main) {
    if (process.argv[2] === 'resolve') {
        console.log(resolveTag(process.env.TAG));
    } else {
        packageRelease(process.env);
    }
}
