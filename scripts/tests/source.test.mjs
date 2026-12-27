import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../..', import.meta.url));

test('tracked paths and text files contain no Han characters', t => {
    if (!existsSync(join(root, '.git'))) return t.skip('Requires a Git checkout');
    const files = execFileSync('git', ['ls-files', '-z'], { cwd: root, encoding: 'utf8' });
    const han = /\p{Script=Han}/u;
    const matches = files.split('\0').filter(file => {
        if (!file) return false;
        if (han.test(file)) return true;
        const path = join(root, file);
        if (!lstatSync(path, { throwIfNoEntry: false })?.isFile()) return false;
        const data = readFileSync(path);
        return !data.includes(0) && han.test(data.toString('utf8'));
    });
    assert.deepEqual(matches, []);
});
