import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
    existsSync,
    lstatSync,
    mkdirSync,
    mkdtempSync,
    readFileSync,
    readlinkSync,
    rmSync,
    symlinkSync,
    writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const project = fileURLToPath(new URL("../..", import.meta.url));

function fixture(t) {
    const directory = mkdtempSync(join(tmpdir(), "agenta make "));
    t.after(() => rmSync(directory, { recursive: true, force: true }));
    return directory;
}

function run(command, args, options = {}) {
    const result = spawnSync(command, args, { cwd: project, encoding: "utf8", ...options });
    const detail = `${command} ${args.join(" ")}\n${result.stdout}${result.stderr}`;
    assert.ifError(result.error);
    assert.equal(result.status, 0, detail);
    return result.stdout;
}

test("install and update build the selected version in a custom prefix", (t) => {
    const directory = fixture(t);
    const output = join(directory, "build dir", "agenta");
    const prefix = join(directory, "developer's tools");
    const bindir = join(prefix, "bin");
    const executable = join(bindir, "agenta");
    const data = join(directory, "XDG Data");
    const config = join(directory, "XDG Config");
    const env = { ...process.env, AGENTA_HOME: "", XDG_DATA_HOME: data, XDG_CONFIG_HOME: config };
    const flags = [`PREFIX=${prefix}`, `OUTPUT=${output}`];

    run("make", ["install", ...flags]);
    assert.equal(run(executable, ["version"]).trim(), "dev");
    assert.ok(lstatSync(executable).mode & 0o111);
    const paths = JSON.parse(run(executable, ["paths"], { env }));
    assert.equal(paths.data, join(data, "agenta"));
    assert.equal(paths.config, join(config, "agenta"));
    assert.equal(existsSync(paths.data), false);

    mkdirSync(paths.data, { recursive: true });
    const state = join(paths.data, "bus.sqlite");
    const unrelated = join(bindir, "another-tool");
    writeFileSync(state, "user data");
    writeFileSync(unrelated, "unrelated tool");

    run("make", ["update", ...flags, "VERSION=1.2.3"]);
    assert.equal(run(executable, ["version"]).trim(), "1.2.3");
    run("make", ["uninstall", ...flags]);
    run("make", ["uninstall", ...flags]);
    assert.equal(existsSync(executable), false);
    assert.equal(readFileSync(unrelated, "utf8"), "unrelated tool");
    assert.equal(readFileSync(state, "utf8"), "user data");
});

test("install supports DESTDIR staging and refuses to replace a symlink", (t) => {
    const directory = fixture(t);
    const staging = join(directory, "package root");
    const output = join(directory, "build", "agenta");
    const bindir = "/opt/agenta app/bin";
    const executable = join(staging, bindir, "agenta");
    const flags = [`DESTDIR=${staging}`, `BINDIR=${bindir}`, `OUTPUT=${output}`, "VERSION=3.2.1"];

    run("make", ["build", `OUTPUT=${output}`, "VERSION=3.2.1"]);
    assert.equal(run(output, ["version"]).trim(), "3.2.1");
    run("make", ["install", ...flags]);
    assert.equal(run(executable, ["version"]).trim(), "3.2.1");
    run("make", ["uninstall", ...flags]);
    assert.equal(existsSync(executable), false);

    const owner = join(directory, "owned by package manager");
    writeFileSync(owner, "other installation");
    symlinkSync(owner, executable);
    for (const target of ["install", "update", "uninstall"]) {
        const result = spawnSync("make", [target, ...flags], { cwd: project, encoding: "utf8" });
        assert.ifError(result.error);
        assert.notEqual(result.status, 0, result.stdout);
        assert.match(result.stderr, /symbolic link/i);
        assert.equal(readlinkSync(executable), owner);
        assert.equal(readFileSync(owner, "utf8"), "other installation");
    }
});
