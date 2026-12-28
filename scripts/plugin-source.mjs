import { execFileSync } from 'node:child_process';
import { pathToFileURL } from 'node:url';

function git(dir, ...args) {
    return execFileSync('git', ['-C', dir, ...args], {
        encoding: 'utf8',
        stdio: ['ignore', 'pipe', 'pipe'],
    }).trim();
}

// Reuse the checkout selected by Make. An unpublished branch or local edits
// already provide the intended source and require no network access.
export function refreshPluginCheckout(dir) {
    if (git(dir, 'status', '--porcelain') !== '') return 'local';
    try {
        git(dir, 'rev-parse', '--verify', '--quiet', '@{upstream}');
    } catch (error) {
        if (error.status === 1 || error.status === 128) return 'local';
        throw error;
    }
    execFileSync('git', ['-C', dir, '-c', 'pull.rebase=false', 'pull', '--ff-only'], { stdio: 'inherit' });
    return 'updated';
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
    refreshPluginCheckout(process.cwd());
}
